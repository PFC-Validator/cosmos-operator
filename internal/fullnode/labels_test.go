package fullnode

import (
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDefaultLabelsDoNotPropagateFluxInventory(t *testing.T) {
	crd := &cosmosv1.CosmosFullNode{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{
			kube.FluxKustomizationNameLabel:      "tenant-nodes",
			kube.FluxKustomizationNamespaceLabel: "flux-system",
			"tenant.example/ordinary":            "preserved",
		}},
		Spec: cosmosv1.FullNodeSpec{ChainSpec: cosmosv1.ChainSpec{Network: "test"}},
	}

	labels := defaultLabels(crd)
	require.NotContains(t, labels, kube.FluxKustomizationNameLabel)
	require.NotContains(t, labels, kube.FluxKustomizationNamespaceLabel)
	require.Equal(t, "preserved", labels["tenant.example/ordinary"])
}
