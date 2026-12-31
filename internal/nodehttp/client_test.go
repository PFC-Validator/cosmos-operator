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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
			t.Setenv("SPLIT_HELPER_TARGET", "test/node")
			t.Setenv("SPLIT_HELPER_IMAGE", "example.org/helper@sha256:"+strings.Repeat("a", 64))
			t.Setenv("OPERATOR_KIND", "")
			controller := true
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "test", OwnerReferences: []metav1.OwnerReference{{Kind: "CosmosFullNode", Name: "node", Controller: &controller}}}}
			err := tc.poll(nodehttp.ForPod(t.Context(), pod), client)
			require.ErrorContains(t, err, "302")
			require.Equal(t, 1, requests)
			require.Nil(t, client.CheckRedirect)
			pod.Namespace = "other"
			require.Equal(t, t.Context(), nodehttp.ForPod(t.Context(), pod))
		})
	}
}
