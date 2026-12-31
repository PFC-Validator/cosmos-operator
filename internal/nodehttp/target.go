package nodehttp

import (
	"context"
	"fmt"
	"net/http"

	"github.com/bryanlabs/cosmos-operator/internal/compat"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type directKey struct{}

// ForPod scopes the direct-only policy to the configured controller's Pods.
func ForPod(ctx context.Context, pod *corev1.Pod) context.Context {
	if owner := metav1.GetControllerOf(pod); owner != nil && owner.Kind == "CosmosFullNode" && compat.Target(pod.Namespace, owner.Name) {
		return context.WithValue(ctx, directKey{}, true)
	}
	return ctx
}

type Client struct {
	base, direct *http.Client
}

func Scoped(base *http.Client) *Client {
	if base == nil {
		base = http.DefaultClient
	}
	return &Client{base: base, direct: Direct(base)}
}

func (c *Client) Do(req *http.Request) (*http.Response, error) {
	if req.Context().Value(directKey{}) == true {
		resp, err := c.direct.Do(req)
		if err == nil && resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("node returned HTTP %d", resp.StatusCode)
		}
		return resp, err
	}
	return c.base.Do(req)
}
