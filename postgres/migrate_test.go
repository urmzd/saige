package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// freshDatabase creates an empty database on the server named by
// HUMAGEN_TEST_POSTGRES_DSN and returns a pool connected to it. The database is
// dropped on cleanup. Tests are skipped when the variable is unset.
func freshDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("HUMAGEN_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("HUMAGEN_TEST_POSTGRES_DSN not set; skipping PostgreSQL integration test")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(admin.Close)

	name := "humagen_migrate_" + strings.ToLower(rand.Text()[:12])
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s`, name)); err != nil {
		t.Fatalf("create database: %v", err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	u.Path = "/" + name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatalf("connect to %s: %v", name, err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, name))
	})
	return pool
}

func TestRunMigrationsConcurrentStartup(t *testing.T) {
	pool := freshDatabase(t)
	ctx := context.Background()

	const replicas = 4
	errs := make([]error, replicas)
	var wg sync.WaitGroup
	for i := range replicas {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = RunMigrations(ctx, pool, MigrationOptions{})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("replica %d: %v", i, err)
		}
	}
}

func TestRunMigrationsEmbeddingDimension(t *testing.T) {
	pool := freshDatabase(t)
	ctx := context.Background()
	if err := RunMigrations(ctx, pool, MigrationOptions{RAGEmbeddingDim: 768, KGEmbeddingDim: 768, MemoryEmbeddingDim: 768}); err != nil {
		t.Fatalf("initial migration: %v", err)
	}
	for _, tc := range []struct {
		name string
		opts MigrationOptions
		want error
	}{
		{"matching dimensions", MigrationOptions{RAGEmbeddingDim: 768, KGEmbeddingDim: 768}, nil},
		{"unset dimensions skip the check", MigrationOptions{}, nil},
		{"rag dimension changed", MigrationOptions{RAGEmbeddingDim: 1024}, ErrEmbeddingDimMismatch},
		{"kg dimension changed", MigrationOptions{KGEmbeddingDim: 1536}, ErrEmbeddingDimMismatch},
		{"memory dimension changed", MigrationOptions{MemoryEmbeddingDim: 1024}, ErrEmbeddingDimMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := RunMigrations(ctx, pool, tc.opts)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("RunMigrations = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestRunMigrationsStopsAtFirstFailure breaks an early statement and checks
// that the run returns its error without executing later statements.
func TestRunMigrationsStopsAtFirstFailure(t *testing.T) {
	pool := freshDatabase(t)
	ctx := context.Background()
	// A view named like a table makes CREATE TABLE IF NOT EXISTS succeed but
	// the following ALTER TABLE fail.
	if _, err := pool.Exec(ctx, `CREATE VIEW kg_entity AS SELECT 1 AS id`); err != nil {
		t.Fatal(err)
	}
	err := RunMigrations(ctx, pool, MigrationOptions{})
	if err == nil {
		t.Fatal("RunMigrations succeeded on a broken schema")
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('agent_node') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Error("later statements ran after the first failure")
	}
}

func TestCheckServerVersion(t *testing.T) {
	tests := []struct {
		name    string
		num     int
		version string
		wantErr bool
	}{
		{name: "postgres 16", num: 160004, version: "16.4", wantErr: true},
		{name: "postgres 17", num: 170006, version: "17.6", wantErr: true},
		{name: "postgres 18.0", num: 180000, version: "18.0"},
		{name: "postgres 18 minor", num: 180006, version: "18.6"},
		{name: "postgres 19", num: 190000, version: "19.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkServerVersion(tt.num, tt.version)
			if (err != nil) != tt.wantErr {
				t.Fatalf("checkServerVersion(%d) = %v, wantErr %v", tt.num, err, tt.wantErr)
			}
			if err == nil {
				return
			}
			if !errors.Is(err, ErrUnsupportedServer) {
				t.Errorf("error %v does not wrap ErrUnsupportedServer", err)
			}
			if !strings.Contains(err.Error(), "PostgreSQL 18") || !strings.Contains(err.Error(), tt.version) {
				t.Errorf("error %q should name the server version and the requirement", err)
			}
		})
	}
}

// TestRunMigrationsCreatesSearchExtensions checks that a fresh database gets
// both required extensions and the BM25 indexes over variant and memory
// text.
func TestRunMigrationsCreatesSearchExtensions(t *testing.T) {
	pool := freshDatabase(t)
	ctx := context.Background()
	if err := RunMigrations(ctx, pool, MigrationOptions{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var num int
	if err := pool.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&num); err != nil {
		t.Fatal(err)
	}
	if num < MinServerVersionNum {
		t.Fatalf("migrations succeeded on server_version_num %d", num)
	}
	for _, ext := range []string{"vector", "pg_search"} {
		var installed bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = $1)`, ext).Scan(&installed); err != nil {
			t.Fatal(err)
		}
		if !installed {
			t.Errorf("extension %s not created", ext)
		}
	}
	for _, idx := range []string{"idx_rag_variant_bm25", "idx_memory_record_bm25", "idx_memory_record_embedding"} {
		var hasIndex bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, idx).Scan(&hasIndex); err != nil {
			t.Fatal(err)
		}
		if !hasIndex {
			t.Errorf("%s not created", idx)
		}
	}
}

// TestRunMigrationsUpgradesKeywordIndex starts from the earlier schema, a
// BM25 index over variant text alone, and checks that migrating copies each
// variant's section heading and document title onto it and rebuilds the
// index over them, once.
func TestRunMigrationsUpgradesKeywordIndex(t *testing.T) {
	pool := freshDatabase(t)
	ctx := context.Background()
	if err := RunMigrations(ctx, pool, MigrationOptions{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, stmt := range []string{
		`DROP INDEX idx_rag_variant_bm25`,
		`CREATE INDEX idx_rag_variant_bm25 ON rag_variant USING bm25 (id, text)`,
		`INSERT INTO rag_document (uuid, title) VALUES ('d', 'Okapi field guide')`,
		`INSERT INTO rag_section (uuid, document_id, idx, heading) SELECT 's', id, 0, 'Grazing' FROM rag_document`,
		`INSERT INTO rag_variant (uuid, section_id, content_type, text) SELECT 'v', id, 'text', 'they eat leaves' FROM rag_section`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := RunMigrations(ctx, pool, MigrationOptions{}); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	var heading, title string
	if err := pool.QueryRow(ctx, `SELECT section_heading, document_title FROM rag_variant WHERE uuid = 'v'`).Scan(&heading, &title); err != nil {
		t.Fatal(err)
	}
	if heading != "Grazing" || title != "Okapi field guide" {
		t.Errorf("backfill = %q, %q; want the section heading and document title", heading, title)
	}
	indexDef := func() string {
		t.Helper()
		var def string
		if err := pool.QueryRow(ctx, `SELECT pg_get_indexdef('idx_rag_variant_bm25'::regclass)`).Scan(&def); err != nil {
			t.Fatal(err)
		}
		return def
	}
	def := indexDef()
	for _, col := range []string{"section_heading", "document_title"} {
		if !strings.Contains(def, col) {
			t.Errorf("index %q does not cover %s", def, col)
		}
	}
	var oid1, oid2 uint32
	if err := pool.QueryRow(ctx, `SELECT 'idx_rag_variant_bm25'::regclass::oid`).Scan(&oid1); err != nil {
		t.Fatal(err)
	}
	if err := RunMigrations(ctx, pool, MigrationOptions{}); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT 'idx_rag_variant_bm25'::regclass::oid`).Scan(&oid2); err != nil {
		t.Fatal(err)
	}
	if oid1 != oid2 {
		t.Error("a second run rebuilt the upgraded index")
	}
	var found bool
	err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM rag_variant WHERE id @@@ paradedb.match('document_title', 'okapi'))`).Scan(&found)
	if err != nil || !found {
		t.Errorf("title search after upgrade = %v, %v; want a match", found, err)
	}
}
