package portforward

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// countableProbe swaps the real cloudflare probe for a counter so the test
// observes spawn counts without touching cloudflared or the user's config.
type countableProbe struct {
	mu    sync.Mutex
	calls int
	build func(call int) diagnosticsResponse
}

func (c *countableProbe) install(t *testing.T) {
	t.Helper()
	prevProbe, prevNow := diagnosticsProbe, diagnosticsNow
	resetDiagnosticsCache()
	diagnosticsProbe = func() diagnosticsResponse {
		c.mu.Lock()
		c.calls++
		call := c.calls
		c.mu.Unlock()
		return c.build(call)
	}
	t.Cleanup(func() {
		diagnosticsProbe, diagnosticsNow = prevProbe, prevNow
		resetDiagnosticsCache()
	})
}

func (c *countableProbe) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func fixedResponse(overall string) diagnosticsResponse {
	return diagnosticsResponse{
		Overall: overall,
		Checks:  []diagnosticCheck{{ID: "config", Label: "Configuration", Status: overall}},
	}
}

// getDiagnostics drives the real handler so the query parsing is covered too.
func getDiagnostics(t *testing.T, query string) diagnosticsResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/ports/diagnostics"+query, nil)
	rec := httptest.NewRecorder()
	handleDiagnostics(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got diagnosticsResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return got
}

// A visit to any page used to probe on every call. The probe spawns cloudflared
// three times and took 0.6-1.2s, so repeat callers paid a second of latency for
// a document that cannot have changed.
func TestDiagnosticsServesOneProbePerTTL(t *testing.T) {
	probe := &countableProbe{build: func(int) diagnosticsResponse { return fixedResponse("ok") }}
	probe.install(t)

	clock := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	diagnosticsNow = func() time.Time { return clock }

	for i := 0; i < 5; i++ {
		if got := getDiagnostics(t, ""); got.Overall != "ok" {
			t.Fatalf("call %d: overall = %q", i, got.Overall)
		}
	}
	if probe.count() != 1 {
		t.Fatalf("probe ran %d times, want 1 within the TTL", probe.count())
	}

	clock = clock.Add(diagnosticsTTL - time.Second)
	getDiagnostics(t, "")
	if probe.count() != 1 {
		t.Fatalf("probe ran %d times just inside the TTL, want 1", probe.count())
	}

	clock = clock.Add(2 * time.Second)
	getDiagnostics(t, "")
	if probe.count() != 2 {
		t.Fatalf("probe ran %d times after the TTL, want 2", probe.count())
	}
}

// The refresh button must never show a stale reading, so ?refresh=1 bypasses a
// warm cache.
func TestDiagnosticsRefreshBypassesCache(t *testing.T) {
	probe := &countableProbe{build: func(call int) diagnosticsResponse {
		if call == 1 {
			return fixedResponse("ok")
		}
		return fixedResponse("error")
	}}
	probe.install(t)

	if got := getDiagnostics(t, ""); got.Overall != "ok" {
		t.Fatalf("first call overall = %q, want ok", got.Overall)
	}
	// Cached: the second unforced call must still report the first result.
	if got := getDiagnostics(t, ""); got.Overall != "ok" {
		t.Fatalf("cached call overall = %q, want ok", got.Overall)
	}
	if probe.count() != 1 {
		t.Fatalf("probe ran %d times, want 1", probe.count())
	}
	// Forced: a fresh probe with a different answer.
	if got := getDiagnostics(t, "?refresh=1"); got.Overall != "error" {
		t.Fatalf("forced call overall = %q, want error", got.Overall)
	}
	if probe.count() != 2 {
		t.Fatalf("probe ran %d times, want 2", probe.count())
	}
	// The forced result becomes the new cache contents.
	if got := getDiagnostics(t, ""); got.Overall != "error" {
		t.Fatalf("post-refresh cached overall = %q, want error", got.Overall)
	}
	if probe.count() != 2 {
		t.Fatalf("probe ran %d times, want 2", probe.count())
	}
}

// The cache must not reshape the document: a hit has to be byte-identical to a
// fresh probe, because both paths feed the same UI.
func TestDiagnosticsCacheHitMatchesFreshProbe(t *testing.T) {
	probe := &countableProbe{build: func(int) diagnosticsResponse {
		return diagnosticsResponse{
			Overall: "warning",
			Checks: []diagnosticCheck{
				{ID: "config", Label: "Configuration", Status: "ok", Description: "base_domain: x"},
				{ID: "installed", Label: "cloudflared installed", Status: "ok", Description: "2026.1.0"},
			},
		}
	}}
	probe.install(t)

	fresh := getDiagnostics(t, "")
	hit := getDiagnostics(t, "")
	if probe.count() != 1 {
		t.Fatalf("second call was not served from cache (%d probes)", probe.count())
	}
	if len(hit.Checks) != len(fresh.Checks) {
		t.Fatalf("checks len = %d, want %d", len(hit.Checks), len(fresh.Checks))
	}
	for i := range fresh.Checks {
		if hit.Checks[i] != fresh.Checks[i] {
			t.Fatalf("check %d differs: %+v vs %+v", i, hit.Checks[i], fresh.Checks[i])
		}
	}
	if hit.Overall != fresh.Overall {
		t.Fatalf("overall = %q, want %q", hit.Overall, fresh.Overall)
	}
}

// Two terminals open at once must share one spawn, not queue a probe each.
func TestDiagnosticsConcurrentCallersShareOneProbe(t *testing.T) {
	release := make(chan struct{})
	probe := &countableProbe{build: func(int) diagnosticsResponse {
		<-release
		return fixedResponse("ok")
	}}
	probe.install(t)

	const callers = 6
	var wg sync.WaitGroup
	done := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			getDiagnostics(t, "")
		}()
	}
	// Let every caller block inside the probe, then release them together.
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	close(done)

	if probe.count() != 1 {
		t.Fatalf("probe ran %d times for %d concurrent callers, want 1", probe.count(), callers)
	}
}
