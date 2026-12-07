package kube

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseImageVersion(t *testing.T) {
	for _, tt := range []struct {
		ImageRef string
		Want     string
	}{
		{"", "latest"},
		{"busybox", "latest"},
		{"busybox:stable", "stable"},
		{"ghcr.io/strangelove-ventures/heighliner/osmosis:v9.0.0", "v9.0.0"},
		{
			"ghcr.io/pfc-developer/heighliner/terra@sha256:4534cae0135fac905c9bec01af316a4c823f53d3fa463eb4de6913af8aca6b63",
			"4534cae0135fac905c9bec01af316a4823f53d3fa463eb4de6913af8aca6b63",
		},
		{"busybox:", "latest"},
	} {
		got := ParseImageVersion(tt.ImageRef)

		require.Equal(t, tt.Want, got, tt)
		require.LessOrEqual(t, len(got), 63, tt)
	}
}
