// Package wirecodes gives the orchestration packages' sentinel errors their wire
// codes, so errors.Is holds for them after an error crosses a process
// boundary (see types.RegisterWireSentinel).
//
// The orchestration packages do not register themselves, so the leaves stay free of
// humagen's types. Import this package for its side effect wherever orchestration
// errors reach an agent's errors or a client:
//
//	import _ "github.com/urmzd/humagen-sdk/orchestration/wirecodes"
//
// Codes are part of the wire contract: a change is a breaking change for
// every process that exchanges errors.
package wirecodes

import (
	agenttypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/address"
	"github.com/urmzd/humagen-sdk/orchestration/attachment"
	attachmentintake "github.com/urmzd/humagen-sdk/orchestration/attachment/intake"
	attachmentresolve "github.com/urmzd/humagen-sdk/orchestration/attachment/resolve"
	"github.com/urmzd/humagen-sdk/orchestration/blob"
	"github.com/urmzd/humagen-sdk/orchestration/bus"
	"github.com/urmzd/humagen-sdk/orchestration/connector"
	"github.com/urmzd/humagen-sdk/orchestration/connectors/cron"
	"github.com/urmzd/humagen-sdk/orchestration/connectors/github"
	"github.com/urmzd/humagen-sdk/orchestration/credential"
	"github.com/urmzd/humagen-sdk/orchestration/definition"
	"github.com/urmzd/humagen-sdk/orchestration/egress"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	eventlegacy "github.com/urmzd/humagen-sdk/orchestration/event/legacy"
	"github.com/urmzd/humagen-sdk/orchestration/isolation"
	"github.com/urmzd/humagen-sdk/orchestration/membership"
	"github.com/urmzd/humagen-sdk/orchestration/runtime"
	"github.com/urmzd/humagen-sdk/orchestration/session"
	"github.com/urmzd/humagen-sdk/orchestration/signature"
	"github.com/urmzd/humagen-sdk/orchestration/thread"
	"github.com/urmzd/humagen-sdk/orchestration/turn"
	turnnative "github.com/urmzd/humagen-sdk/orchestration/turn/native"
	turnsandbox "github.com/urmzd/humagen-sdk/orchestration/turn/sandbox"
)

func init() {
	for code, err := range map[string]error{
		"orchestration.address.invalid":                      address.ErrInvalid,
		"orchestration.attachment.invalid":                   attachment.ErrInvalid,
		"orchestration.attachment.intake.blocked_address":    attachmentintake.ErrBlockedAddress,
		"orchestration.attachment.intake.not_allowed":        attachmentintake.ErrNotAllowed,
		"orchestration.attachment.intake.refused":            attachmentintake.ErrRefused,
		"orchestration.attachment.intake.status":             attachmentintake.ErrStatus,
		"orchestration.attachment.intake.too_many_redirects": attachmentintake.ErrTooManyRedirects,
		"orchestration.attachment.resolve.not_applicable":    attachmentresolve.ErrNotApplicable,
		"orchestration.attachment.resolve.unavailable":       attachmentresolve.ErrUnavailable,
		"orchestration.blob.corrupt":                         blob.ErrCorrupt,
		"orchestration.blob.digest_mismatch":                 blob.ErrDigestMismatch,
		"orchestration.blob.invalid":                         blob.ErrInvalid,
		"orchestration.blob.not_found":                       blob.ErrNotFound,
		"orchestration.blob.too_large":                       blob.ErrTooLarge,
		"orchestration.bus.closed":                           bus.ErrClosed,
		"orchestration.bus.invalid":                          bus.ErrInvalid,
		"orchestration.bus.lease_lost":                       bus.ErrLeaseLost,
		"orchestration.bus.not_dead":                         bus.ErrNotDead,
		"orchestration.bus.slow_consumer":                    bus.ErrSlowConsumer,
		"orchestration.connector.not_found":                  connector.ErrNotFound,
		"orchestration.connector.undeliverable":              connector.ErrUndeliverable,
		"orchestration.connector.unsupported":                connector.ErrUnsupported,
		"orchestration.definition.conflict":                  definition.ErrConflict,
		"orchestration.definition.exists":                    definition.ErrExists,
		"orchestration.definition.invalid":                   definition.ErrInvalid,
		"orchestration.definition.not_found":                 definition.ErrNotFound,
		"orchestration.definition.pin":                       definition.ErrPin,
		"orchestration.definition.retired":                   definition.ErrRetired,
		"orchestration.event.invalid":                        event.ErrInvalid,
		"orchestration.event.legacy.dropped":                 eventlegacy.ErrDropped,
		"orchestration.event.legacy.unknown":                 eventlegacy.ErrUnknown,
		"orchestration.isolation.no_connectors":              isolation.ErrNoConnectors,
		"orchestration.isolation.released":                   isolation.ErrReleased,
		"orchestration.isolation.unisolated":                 isolation.ErrUnisolated,
		"orchestration.runtime.answer_unavailable":           runtime.ErrAnswerUnavailable,
		"orchestration.runtime.compact_unavailable":          runtime.ErrCompactUnavailable,
		"orchestration.runtime.hold_unavailable":             runtime.ErrHoldUnavailable,
		"orchestration.runtime.invalid":                      runtime.ErrInvalid,
		"orchestration.runtime.no_question":                  runtime.ErrNoQuestion,
		"orchestration.runtime.not_a_child":                  runtime.ErrNotAChild,
		"orchestration.runtime.not_allowed":                  runtime.ErrNotAllowed,
		"orchestration.runtime.not_held":                     runtime.ErrNotHeld,
		"orchestration.runtime.question_closed":              runtime.ErrQuestionClosed,
		"orchestration.runtime.seq_exhausted":                runtime.ErrSeqExhausted,
		"orchestration.runtime.stop_unavailable":             runtime.ErrStopUnavailable,
		"orchestration.runtime.stopped":                      runtime.ErrStopped,
		"orchestration.session.budget":                       session.ErrBudget,
		"orchestration.session.denied":                       session.ErrDenied,
		"orchestration.session.invalid":                      session.ErrInvalid,
		"orchestration.session.limit":                        session.ErrLimit,
		"orchestration.session.not_found":                    session.ErrNotFound,
		"orchestration.thread.gap":                           thread.ErrGap,
		"orchestration.thread.invalid":                       thread.ErrInvalid,
		"orchestration.turn.invalid":                         turn.ErrInvalid,
		"orchestration.turn.native.invalid":                  turnnative.ErrInvalid,
		"orchestration.turn.native.no_such_tool":             turnnative.ErrNoSuchTool,
		"orchestration.turn.native.no_such_tool_group":       turnnative.ErrNoSuchToolGroup,
		"orchestration.turn.sandbox.invalid":                 turnsandbox.ErrInvalid,
		"orchestration.signature.malformed":                  signature.ErrMalformed,
		"orchestration.signature.no_secret":                  signature.ErrNoSecret,
		"orchestration.signature.signature_mismatch":         signature.ErrSignatureMismatch,
		"orchestration.signature.timestamp_skew":             signature.ErrTimestampSkew,
		"orchestration.connectors.cron.expression":           cron.ErrExpression,
		"orchestration.connectors.cron.schedule":             cron.ErrSchedule,
		"orchestration.connectors.github.checkout_archive":   github.ErrCheckoutArchive,
		"orchestration.connectors.github.checkout_not_found": github.ErrCheckoutNotFound,
		"orchestration.connectors.github.checkout_ref":       github.ErrCheckoutRef,
		"orchestration.connectors.github.checkout_too_large": github.ErrCheckoutTooLarge,
		"orchestration.connectors.github.comments_changed":   github.ErrCommentsChanged,
		"orchestration.connectors.github.head_moved":         github.ErrHeadMoved,
		"orchestration.connectors.github.no_approval":        github.ErrNoApproval,
		"orchestration.connectors.github.no_reviews":         github.ErrNoReviews,
		"orchestration.connectors.github.not_own_review":     github.ErrNotOwnReview,
		"orchestration.connectors.github.read_redirected":    github.ErrReadRedirected,
		"orchestration.connectors.github.tree_truncated":     github.ErrTreeTruncated,
		"orchestration.credential.no_credential":             credential.ErrNoCredential,
		"orchestration.egress.invalid":                       egress.ErrInvalid,
		"orchestration.egress.panic":                         egress.ErrPanic,
		"orchestration.egress.running":                       egress.ErrRunning,
		"orchestration.membership.invalid":                   membership.ErrInvalid,
		"orchestration.membership.not_found":                 membership.ErrNotFound,
	} {
		agenttypes.RegisterWireSentinel(code, err)
	}
}
