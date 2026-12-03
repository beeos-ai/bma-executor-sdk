package bmaexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrMachineTokenRequired is returned by the machine-token HTTP features
// (SessionContext, SessionContextByID, SessionFiles) of a client that is not
// a machine-scoped executor: Options.EnvironmentKey must hold the machine
// daemon token and Options.EnvironmentID must be empty.
var ErrMachineTokenRequired = errors.New("bmaexecutor: a machine-scoped executor (machine daemon token in EnvironmentKey, empty EnvironmentID) is required")

// DaemonHTTPError is a non-2xx answer of a BMA daemon route.
type DaemonHTTPError struct {
	StatusCode int
	// Code and Message are BMA's error body when it sent one.
	Code    string
	Message string
	// RetryAfter is the Retry-After the platform sent (whole seconds), zero
	// when it sent none.
	RetryAfter time.Duration
}

func (e *DaemonHTTPError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("bmaexecutor: daemon API returned %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("bmaexecutor: daemon API returned %d", e.StatusCode)
}

// permanent reports a refusal that repeating the same request cannot change:
// a client error other than not found (a renewed anchor may succeed),
// timeout, conflict and rate limiting.
func (e *DaemonHTTPError) permanent() bool {
	switch e.StatusCode {
	case http.StatusNotFound, http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests:
		return false
	}
	return e.StatusCode >= 400 && e.StatusCode < 500
}

// retryable reports an answer the platform marks as transient: 529
// (overloaded_error, for example process_anchors_unavailable while a
// replica is replaced) and a 503 that names when to come back.
func (e *DaemonHTTPError) retryable() bool {
	return e.StatusCode == 529 || (e.StatusCode == http.StatusServiceUnavailable && e.RetryAfter > 0)
}

// The retry of an idempotent daemon GET (daemonJSON) on a retryable answer:
// the wait is the platform's Retry-After, else a jittered backoff from
// daemonRetryBase doubling up to daemonRetryMax, and the retries stop when
// the next wait would end after daemonRetryBudget. Variables so tests can
// shorten them.
var (
	daemonRetryBudget = 30 * time.Second
	daemonRetryBase   = 500 * time.Millisecond
	daemonRetryMax    = 5 * time.Second
)

// retryDaemonGET runs call until it succeeds, fails with something other
// than a retryable daemon answer, or the retry budget is spent (then the
// error says so and wraps the last answer).
func (c *Client) retryDaemonGET(ctx context.Context, path string, call func() error) error {
	started := time.Now()
	backoff := daemonRetryBase
	for attempt := 1; ; attempt++ {
		err := call()
		var status *DaemonHTTPError
		if err == nil || !errors.As(err, &status) || !status.retryable() {
			return err
		}
		wait := status.RetryAfter
		if wait <= 0 {
			wait = time.Duration(float64(backoff) * (0.5 + c.options.Random()*0.5))
			if backoff *= 2; backoff > daemonRetryMax {
				backoff = daemonRetryMax
			}
		}
		if elapsed := time.Since(started); elapsed+wait > daemonRetryBudget {
			return fmt.Errorf("bmaexecutor: %s is still unavailable after %d attempts over %s: %w",
				path, attempt, elapsed.Round(time.Millisecond), err)
		}
		c.log(LogWarn, fmt.Sprintf("daemon GET %s answered %d (attempt %d), retrying in %s", path, status.StatusCode, attempt, wait), err)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// maxDaemonErrorBytes bounds an error body read from the daemon API.
const maxDaemonErrorBytes = 64 * 1024

// daemonPathSegment rejects an id that is not one path segment; the caller
// still escapes it.
func daemonPathSegment(kind, id string) error {
	if id == "" || len(id) > 256 || id == "." || id == ".." || strings.ContainsAny(id, "/\\\x00") {
		return fmt.Errorf("bmaexecutor: invalid %s %q", kind, id)
	}
	return nil
}

// daemonDo sends one request to <BaseURL>/api/v1/daemon<path> with the
// machine token, as bmad does. A non-2xx answer is a *DaemonHTTPError; the
// caller closes the body of a 2xx answer.
func (c *Client) daemonDo(ctx context.Context, method, path string, body io.Reader, size int64, header http.Header) (*http.Response, error) {
	if c.options.EnvironmentID != "" || strings.TrimSpace(c.options.EnvironmentKey) == "" {
		return nil, ErrMachineTokenRequired
	}
	request, err := http.NewRequestWithContext(ctx, method, c.options.BaseURL+"/api/v1/daemon"+path, body)
	if err != nil {
		return nil, err
	}
	for key, values := range header {
		request.Header[key] = values
	}
	request.ContentLength = size
	request.Header.Set("Authorization", "Bearer "+c.options.EnvironmentKey)
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/octet-stream")
	}
	// Redirects would forward the machine token elsewhere.
	client := *c.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return response, nil
	}
	defer func() { _ = response.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, maxDaemonErrorBytes))
	status := &DaemonHTTPError{StatusCode: response.StatusCode}
	if seconds, err := strconv.Atoi(strings.TrimSpace(response.Header.Get("Retry-After"))); err == nil && seconds > 0 {
		status.RetryAfter = time.Duration(seconds) * time.Second
	}
	var apiErr struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &apiErr) == nil && apiErr.Message != "" {
		status.Code, status.Message = apiErr.Code, apiErr.Message
	} else {
		status.Message = strings.TrimSpace(string(raw))
	}
	return nil, status
}

// daemonPostJSON POSTs an empty body to path and decodes the JSON answer
// (at most 4 KiB) into out.
func (c *Client) daemonPostJSON(ctx context.Context, path string, out any) error {
	response, err := c.daemonDo(ctx, http.MethodPost, path, http.NoBody, 0, http.Header{"Accept": {"application/json"}})
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<10)).Decode(out); err != nil {
		return fmt.Errorf("bmaexecutor: decode %s: %w", path, err)
	}
	return nil
}

// daemonJSON GETs a daemon route and decodes at most limit bytes of JSON. A
// GET is idempotent, so a retryable answer is retried within
// daemonRetryBudget (see retryDaemonGET).
func (c *Client) daemonJSON(ctx context.Context, path string, limit int64, out any) error {
	return c.retryDaemonGET(ctx, path, func() error { return c.daemonJSONOnce(ctx, path, limit, out) })
}

func (c *Client) daemonJSONOnce(ctx context.Context, path string, limit int64, out any) error {
	response, err := c.daemonDo(ctx, http.MethodGet, path, nil, 0, http.Header{"Accept": {"application/json"}})
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return fmt.Errorf("bmaexecutor: read %s: %w", path, err)
	}
	if int64(len(raw)) > limit {
		return fmt.Errorf("bmaexecutor: %s response is too large", path)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("bmaexecutor: decode %s: %w", path, err)
	}
	return nil
}
