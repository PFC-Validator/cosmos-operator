package compat

import (
	"strings"
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/stretchr/testify/require"
)

func TestTargetList(t *testing.T) {
	t.Setenv("SPLIT_HELPER_IMAGE", "example.org/helper@sha256:"+strings.Repeat("1", 64))
	t.Setenv("OPERATOR_KIND", "")
	t.Setenv("SPLIT_HELPER_TARGET", "a/hub")
	require.True(t, Target("a", "hub"))
	require.False(t, Target("b", "orai"))
	t.Setenv("SPLIT_HELPER_TARGET", "a/hub,b/orai")
	require.True(t, Target("a", "hub"))
	require.True(t, Target("b", "orai"))
	require.False(t, Target("a", "orai"))
	require.False(t, Target("b", "hub"))
	require.False(t, Target("b", "orai-2"))
	require.False(t, Target("b", "ora"))
	t.Setenv("SPLIT_HELPER_TARGET", "a/hub,b/*")
	require.False(t, Target("b", "orai"))
	t.Setenv("OPERATOR_KIND", cosmosv1.TenantCosmosFullNodeKind)
	require.False(t, Target("a", "hub"))
}
