// Package nodehttp defines the HTTP policy for polling node endpoints.
package nodehttp

import "net/http"

// Direct reuses the caller's transport and timeout without letting a node
// choose a new request destination or changing the caller's redirect policy.
// A nil base uses the standard HTTP defaults. Callers must check the
// original response status before consuming its body.
func Direct(base *http.Client) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	client := *base
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &client
}
