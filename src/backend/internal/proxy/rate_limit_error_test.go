package proxy

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpstreamRateLimitReason(t *testing.T) {
	for _, tc := range []struct {
		name, body, encoding, want string
	}{
		{"anthropic error", `{"type":"error","error":{"type":"rate_limit_error","message":"Fable 5.2 usage limit reached.\n Try later."}}`, "", "Fable 5.2 usage limit reached. Try later."},
		{"no reason", `{"type":"error","error":{"type":"rate_limit_error"}}`, "", "rate limit exceeded (upstream gave no reason)"},
		{"malformed body", `not json`, "", "rate limit exceeded (upstream gave no reason)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{Body: io.NopCloser(strings.NewReader(tc.body)), Header: http.Header{}}
			resp.Header.Set("Content-Encoding", tc.encoding)
			if got := upstreamRateLimitReason(resp); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUpstreamRateLimitReasonGzip(t *testing.T) {
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(string(gz(t, `{"error":{"message":"Fable 5.2 usage limit reached"}}`)))), Header: http.Header{}}
	resp.Header.Set("Content-Encoding", "gzip")
	if got := upstreamRateLimitReason(resp); got != "Fable 5.2 usage limit reached" {
		t.Fatalf("gzip reason = %q", got)
	}
}

func TestWriteProxyFailureForModelRateLimit(t *testing.T) {
	w := httptest.NewRecorder()
	writeProxyFailure(w, "claude-fable-5-2", errors.New("rate limited"), 3, 3, "Fable 5.2 usage limit reached")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", w.Code)
	}
	for _, want := range []string{"claude-fable-5-2", "3 attempted Claude accounts", "Fable 5.2 usage limit reached"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("response %q does not contain %q", w.Body.String(), want)
		}
	}
}

func TestWriteProxyFailureForMixedUpstreamErrors(t *testing.T) {
	w := httptest.NewRecorder()
	writeProxyFailure(w, "claude-fable-5-2", errors.New("account credentials rejected"), 1, 2, "usage limit reached")
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", w.Code)
	}
}
