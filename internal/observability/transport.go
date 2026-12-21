package observability

import (
	"net/http"
	"sync/atomic"
)

// httpStatusExportFailed is the first HTTP status that counts as a failed
// export for the bounded diagnostics counter.
const httpStatusExportFailed = 400

// countingRoundTripper wraps the HTTP transport both OTLP exporters use and
// counts every failed round trip: a transport error, or any response status
// from httpStatusExportFailed up. It never rewrites the request, the
// response or the error, so the exporters' own retry behaviour stays
// untouched; the count is bounded diagnostics, not a failure path, and both
// exporters share one transport so a single counter covers both signals.
type countingRoundTripper struct {
	base     http.RoundTripper
	failures atomic.Uint64
}

// RoundTrip delegates to the wrapped transport, counts the attempt when it
// returned an error or an error-class status, and returns the result
// unchanged. A zero transport delegates to http.DefaultTransport, so the
// type is safe without special construction.
func (rt *countingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	base := rt.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil || (resp != nil && resp.StatusCode >= httpStatusExportFailed) {
		rt.failures.Add(1)
	}
	return resp, err
}
