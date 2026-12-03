package bmaexecutor

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeDaemonFlaky answers the session-files manifest of one process with
// failures first (status, optional Retry-After seconds), then 200.
type fakeDaemonFlaky struct {
	failures   int32
	status     int
	retryAfter string
	hits       atomic.Int32
}

func (f *fakeDaemonFlaky) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if f.hits.Add(1) <= f.failures {
		if f.retryAfter != "" {
			w.Header().Set("Retry-After", f.retryAfter)
		}
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"overloaded_error","code":"process_anchors_unavailable","message":"process anchors are unavailable; retry"}}`))
		return
	}
	_, _ = w.Write([]byte(`{"session_id":"sesn_a","files":[]}`))
}

func shortDaemonRetry(t *testing.T, budget time.Duration) {
	t.Helper()
	oldBudget, oldBase, oldMax := daemonRetryBudget, daemonRetryBase, daemonRetryMax
	daemonRetryBudget, daemonRetryBase, daemonRetryMax = budget, 5*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { daemonRetryBudget, daemonRetryBase, daemonRetryMax = oldBudget, oldBase, oldMax })
}

func loadManifest(t *testing.T, daemon *fakeDaemonFlaky) (sessionFilesManifest, error) {
	t.Helper()
	server := httptest.NewServer(daemon)
	t.Cleanup(server.Close)
	client := newSessionContextClient(t, server, nil)
	var manifest sessionFilesManifest
	err := client.daemonJSON(testContext(t), "/processes/proc_1/session-files", maxSessionManifestBytes, &manifest)
	return manifest, err
}

func TestDaemonGETRetriesAnchorsUnavailable529(t *testing.T) {
	shortDaemonRetry(t, 5*time.Second)
	daemon := &fakeDaemonFlaky{failures: 3, status: 529}
	manifest, err := loadManifest(t, daemon)
	if err != nil || manifest.SessionID != "sesn_a" {
		t.Fatalf("manifest = %+v, err = %v", manifest, err)
	}
	if hits := daemon.hits.Load(); hits != 4 {
		t.Fatalf("daemon hits = %d, want 4", hits)
	}
}

func TestDaemonGETHonoursRetryAfterOf503(t *testing.T) {
	shortDaemonRetry(t, 5*time.Second)
	daemon := &fakeDaemonFlaky{failures: 1, status: 503, retryAfter: "1"}
	start := time.Now()
	if _, err := loadManifest(t, daemon); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < time.Second {
		t.Fatalf("retried after %s, before the Retry-After of 1s", waited)
	}
}

func TestDaemonGETDoesNotRetryOtherAnswers(t *testing.T) {
	shortDaemonRetry(t, 5*time.Second)
	for name, daemon := range map[string]*fakeDaemonFlaky{
		"503 without Retry-After": {failures: 1, status: 503},
		"500":                     {failures: 1, status: 500},
		"404":                     {failures: 1, status: 404},
	} {
		_, err := loadManifest(t, daemon)
		var status *DaemonHTTPError
		if !errors.As(err, &status) || daemon.hits.Load() != 1 {
			t.Fatalf("%s: err = %v, hits = %d, want one attempt and a *DaemonHTTPError", name, err, daemon.hits.Load())
		}
	}
}

func TestDaemonGETSpentBudgetIsAClearError(t *testing.T) {
	shortDaemonRetry(t, 100*time.Millisecond)
	daemon := &fakeDaemonFlaky{failures: 1 << 20, status: 529}
	_, err := loadManifest(t, daemon)
	var status *DaemonHTTPError
	if !errors.As(err, &status) || status.StatusCode != 529 {
		t.Fatalf("err = %v, want the wrapped 529", err)
	}
	if !strings.Contains(err.Error(), "still unavailable after") {
		t.Fatalf("err = %q does not say the retry budget ran out", err)
	}
	if hits := daemon.hits.Load(); hits < 2 || hits > 40 {
		t.Fatalf("daemon hits = %d, want a bounded number of attempts", hits)
	}
}
