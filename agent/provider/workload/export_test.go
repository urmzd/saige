package workload

import "time"

// SetClock replaces the clock a GCP source reads, for tests.
func SetClock(g *GCP, now func() time.Time) { g.now = now }

// SetFetchTimeout replaces a GCP source's FetchTimeout, for tests.
func SetFetchTimeout(g *GCP, d time.Duration) { g.timeout = d }
