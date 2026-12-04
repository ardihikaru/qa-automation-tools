package gaossync

import (
	"context"
	"net/http"
	"time"
)

// Probe checks a candidate GAOS API URL and token with one read-only GET /products
// (CONFIGURATION_AND_SECRETS.md 6.2). Nothing is stored or logged; the note never holds the token,
// the URL or the answer body.
func Probe(ctx context.Context, apiURL, token string, timeout time.Duration) (ok bool, note string) {
	base, err := ValidateConfig(apiURL, token)
	if err != nil {
		return false, err.Error()
	}
	if base == "" {
		return false, "GAOS_API_URL and GAOS_API_TOKEN are not set"
	}
	cl := &client{base: base, token: token, hc: newHTTPClient(), timeout: timeout, sleep: sleepCtx}
	cl.hc.Transport = noProxyTransport()
	status, _, f := cl.get(ctx, "/products")
	if f != nil {
		return false, f.Note
	}
	switch status {
	case http.StatusOK:
		return true, "GAOS accepted the token"
	case http.StatusUnauthorized, http.StatusForbidden:
		return false, "GAOS answered HTTP " + http.StatusText(status) + ": " + hints[status]
	default:
		return false, "GAOS answered an unexpected status"
	}
}
