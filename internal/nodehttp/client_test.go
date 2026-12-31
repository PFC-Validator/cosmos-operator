package nodehttp_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bryanlabs/cosmos-operator/internal/cosmos"
	"github.com/bryanlabs/cosmos-operator/internal/healthcheck"
	"github.com/bryanlabs/cosmos-operator/internal/nodehttp"
	"github.com/stretchr/testify/require"
)

func TestDirectWithDefaultClient(t *testing.T) {
	client := nodehttp.Direct(nil)
	require.NotSame(t, http.DefaultClient, client)
	require.ErrorIs(t, client.CheckRedirect(nil, nil), http.ErrUseLastResponse)
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestNodeClientsRequireDirectResponses(t *testing.T) {
	for _, tc := range []struct {
		name string
		poll func(context.Context, *http.Client) error
	}{
		{"status", func(ctx context.Context, c *http.Client) error {
			_, err := cosmos.NewCometClient(c).Status(ctx, "http://node.test:26657")
			return err
		}},
		{"disk", func(ctx context.Context, c *http.Client) error {
			_, err := healthcheck.NewClient(c).DiskUsage(ctx, "http://node.test", "/data")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests int
			client := &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				// A valid payload on the redirect must not count as a successful poll.
				return &http.Response{
					StatusCode: http.StatusFound,
					Status:     "302 Found",
					Header:     http.Header{"Location": {"http://other.test/"}},
					Body:       io.NopCloser(strings.NewReader(`{"all_bytes":100,"result":{"validator_info":{},"sync_info":{},"node_info":{}}}`)),
				}, nil
			})}
			err := tc.poll(t.Context(), client)
			require.ErrorContains(t, err, "302")
			require.Equal(t, 1, requests)
			require.Nil(t, client.CheckRedirect)
		})
	}
}
