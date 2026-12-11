package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// pgLagQuery reads what Accepts needs of the events after a group's cursor,
// narrowed as far as SQL can, as pgQuery is, and without their bodies.
const pgLagQuery = `SELECT tseq, type, channel, run, seq, at FROM orchestration_events
WHERE tseq > $1 AND tenant = $2
AND (seq = 0 OR seq > $3)
AND ($4 = '' OR run = $4)
AND EXISTS (SELECT 1 FROM unnest($5::text[]) AS p(prefix) WHERE starts_with(channel, p.prefix))
ORDER BY tseq LIMIT $6`

// Lag implements Groups.
func (p *Postgres) Lag(ctx context.Context, group string, sub Subscription) (Lag, error) {
	if err := validateGroup(group, sub); err != nil {
		return Lag{}, err
	}
	if sub.From > maxPos {
		return Lag{}, fmt.Errorf("%w: cursor %d does not fit in a bigint", ErrInvalid, sub.From)
	}
	out := Lag{Group: group, Tenant: sub.Tenant}
	var cursor, top int64
	err := p.pool.QueryRow(ctx, `SELECT
	COALESCE((SELECT cursor FROM orchestration_consumers WHERE "group" = $1 AND tenant = $2), 0),
	COALESCE((SELECT top FROM orchestration_event_tenants WHERE tenant = $2), 0),
	(SELECT count(*) FROM orchestration_dead_events WHERE "group" = $1 AND tenant = $2)`,
		group, sub.Tenant).Scan(&cursor, &top, &out.Dead)
	if err != nil {
		return Lag{}, fmt.Errorf("bus: lag of %s for %s: %w", group, sub.Tenant, err)
	}
	out.Cursor, out.Top = uint64(cursor), uint64(top) //nolint:gosec // bus positions are never negative
	if sub.matchesNothing() {
		return out, nil
	}
	rows, err := p.pool.Query(ctx, pgLagQuery, cursor, sub.Tenant, int64(sub.From), sub.Run, sub.Channels, MaxLagScan) //nolint:gosec // checked above
	if err != nil {
		return Lag{}, fmt.Errorf("bus: lag of %s for %s: %w", group, sub.Tenant, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			pos               int64
			typ, channel, run string
			seq               int64
			at                time.Time
		)
		if err := rows.Scan(&pos, &typ, &channel, &run, &seq, &at); err != nil {
			return Lag{}, fmt.Errorf("bus: lag of %s for %s: %w", group, sub.Tenant, err)
		}
		if !sub.Accepts(header(sub.Tenant, typ, channel, run, uint64(seq))) { //nolint:gosec // sequences are never negative
			continue
		}
		if out.Pending == 0 {
			out.Oldest = at.UTC()
		}
		out.Pending++
	}
	if err := rows.Err(); err != nil {
		return Lag{}, fmt.Errorf("bus: lag of %s for %s: %w", group, sub.Tenant, err)
	}
	return out, nil
}

// Bury implements Groups.
func (p *Postgres) Bury(ctx context.Context, d Dead) error {
	if err := checkDead(d); err != nil {
		return err
	}
	body, err := json.Marshal(d.Event)
	if err != nil {
		return fmt.Errorf("bus: encode dead %s %q: %w", d.Event.Type, d.Event.ID, err)
	}
	at := d.At
	if at.IsZero() {
		at = p.opts.now()
	}
	err = pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO orchestration_dead_events ("group", tenant, pos, body, error, tries, at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT ("group", tenant, pos) DO UPDATE SET body = EXCLUDED.body, error = EXCLUDED.error, tries = EXCLUDED.tries, at = EXCLUDED.at`,
			d.Group, d.Tenant, int64(d.Pos), string(body), d.Err, d.Tries, at.UTC()); err != nil { //nolint:gosec // checked by checkDead
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM orchestration_dead_events
WHERE "group" = $1 AND tenant = $2 AND pos < (SELECT x.pos FROM orchestration_dead_events x
	WHERE x."group" = $1 AND x.tenant = $2 ORDER BY x.pos DESC OFFSET $3 LIMIT 1)`, d.Group, d.Tenant, MaxDead-1)
		return err
	})
	if err != nil {
		return fmt.Errorf("bus: bury %s at %d for %s: %w", d.Group, d.Pos, d.Tenant, err)
	}
	return nil
}

// DeadEvents implements Groups.
func (p *Postgres) DeadEvents(ctx context.Context, group, tenant string, before uint64, limit int) ([]Dead, error) {
	bound := int64(maxPos)
	if before > 0 && before <= maxPos {
		bound = int64(before) //nolint:gosec // checked above
	}
	rows, err := p.pool.Query(ctx, `SELECT pos, body, error, tries, at FROM orchestration_dead_events
WHERE "group" = $1 AND tenant = $2 AND pos < $3 ORDER BY pos DESC LIMIT $4`, group, tenant, bound, deadPage(limit))
	if err != nil {
		return nil, fmt.Errorf("bus: dead events of %s for %s: %w", group, tenant, err)
	}
	defer rows.Close()
	var out []Dead
	for rows.Next() {
		d, err := scanDead(rows, group, tenant)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bus: dead events of %s for %s: %w", group, tenant, err)
	}
	return out, nil
}

// Unbury implements Groups.
func (p *Postgres) Unbury(ctx context.Context, group, tenant string, pos uint64) (Dead, error) {
	if pos == 0 || pos > maxPos {
		return Dead{}, ErrNotDead
	}
	d, err := scanDead(p.pool.QueryRow(ctx, `DELETE FROM orchestration_dead_events
WHERE "group" = $1 AND tenant = $2 AND pos = $3 RETURNING pos, body, error, tries, at`, group, tenant, int64(pos)), group, tenant) //nolint:gosec // checked above
	if errors.Is(err, pgx.ErrNoRows) {
		return Dead{}, ErrNotDead
	}
	return d, err
}

// scanDead reads one dead event's row.
func scanDead(row pgx.Row, group, tenant string) (Dead, error) {
	var (
		pos  int64
		body string
		d    = Dead{Group: group, Tenant: tenant}
	)
	if err := row.Scan(&pos, &body, &d.Err, &d.Tries, &d.At); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Dead{}, err
		}
		return Dead{}, fmt.Errorf("bus: dead event of %s for %s: %w", group, tenant, err)
	}
	if err := json.Unmarshal([]byte(body), &d.Event); err != nil {
		return Dead{}, fmt.Errorf("bus: decode dead event %d of %s: %w", pos, group, err)
	}
	d.Pos, d.At = uint64(pos), d.At.UTC() //nolint:gosec // positions are never negative
	return d, nil
}
