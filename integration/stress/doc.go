// Package stress holds load and concurrency tests for the SDK. The tests sit
// behind the stress build tag, so plain `go test ./...` never runs them:
//
//	go test -tags stress -race -count=1 -v ./integration/stress/
//
// The in-process tests need nothing else. The PostgreSQL tests run when
// HUMAGEN_TEST_POSTGRES_DSN names a server with pgvector and pg_search, such as
// the paradedb/paradedb image. The live burst runs only with HUMAGEN_LIVE=1 and
// provider keys. Tunables:
//
//	HUMAGEN_STRESS_AGENTS  concurrent agents in TestConcurrentAgents (default 200)
//	HUMAGEN_STRESS_BURST   parallel calls per model in TestLiveBurst (default 20)
//
// See docs/guides/load-testing.md.
package stress
