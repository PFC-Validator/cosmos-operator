package manifest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const pinnedImage = "ghcr.io/pfc-validator/heighliner/gaia:v30.1.0@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

const header = `apiVersion: cosmos.strange.love/v1
kind: CosmosFullNode
metadata:
  name: cosmoshub
spec:
  chain:
    chainID: cosmoshub-4
    versions:
`
const history = `      - height: 0
        image: old:v1
      # Existing proposal
      - height: 20
#        image: alt:v2
        image: old:v2

        setHaltHeight: false
        containers:
          companion: "image:v2" # preserve me`

func TestAppend(t *testing.T) {
	t.Parallel()
	before := "---\nkind: ConfigMap\n---\n" + header + history
	after := "\n  # untouched\n  podTemplate: {}\n---\n" + strings.Replace(header, "cosmoshub-4", "cosmoshub-test", 1) + history + "\n"
	for _, eol := range []string{"\n", "\r\n"} {
		for _, suffix := range []string{"", after} {
			format := func(s string) []byte { return []byte(strings.ReplaceAll(s, "\n", eol)) }
			data := format(before + suffix)
			got, err := Append(data, "cosmoshub", "cosmoshub-4", 30, pinnedImage, 45)
			require.NoError(t, err)
			require.Equal(t, format(before+"\n      - height: 30\n        image: "+pinnedImage+"\n        upgradeDelaySeconds: 45"+suffix), got)
			require.Equal(t, format(before+suffix), data)
			again, err := Append(got, "cosmoshub", "cosmoshub-4", 30, pinnedImage, 45)
			require.NoError(t, err)
			require.Equal(t, got, again)
		}
	}
}

func TestAppendZeroDelay(t *testing.T) {
	t.Parallel()
	data := []byte(header + history + "\n")
	got, err := Append(data, "cosmoshub", "cosmoshub-4", 30, pinnedImage, 0)
	require.NoError(t, err)
	require.NotContains(t, string(got), "upgradeDelaySeconds")
	again, err := Append(got, "cosmoshub", "cosmoshub-4", 30, pinnedImage, 0)
	require.NoError(t, err)
	require.Equal(t, got, again)
	_, err = Append(got, "cosmoshub", "cosmoshub-4", 30, pinnedImage, 1)
	require.Error(t, err)
}

func TestInvalidManifest(t *testing.T) {
	t.Parallel()
	base := header + history
	for name, data := range map[string]string{
		"shared chain":          strings.Replace(base, "chain:", "chain: &shared", 1) + "\n  another: *shared",
		"missing":               strings.Replace(base, "cosmoshub-4", "other", 1),
		"wrong node":            strings.Replace(base, "name: cosmoshub", "name: other", 1),
		"tenant":                strings.Replace(base, "CosmosFullNode", "TenantCosmosFullNode", 1),
		"ambiguous":             base + "\n---\n" + base,
		"bad trailing document": base + "\n---\nbroken: [",
		"duplicate keys":        strings.Replace(base, "height: 0", "height: 0\n        height: 1", 1),
		"duplicate heights":     strings.Replace(base, "height: 20", "height: 0", 1),
		"missing image":         strings.Replace(base, "image: old:v1", "", 1),
		"wrong type":            strings.Replace(base, "height: 20", "height: '20'", 1),
		"conflict":              strings.Replace(base, "height: 20", "height: 30", 1),
		"out of order":          strings.Replace(base, "height: 0", "height: 25", 1),
		"outdated":              strings.Replace(base, "height: 20", "height: 40", 1),
		"empty":                 header,
		"inline":                header + "      [{height: 0, image: old}]",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Append([]byte(data), "cosmoshub", "cosmoshub-4", 30, pinnedImage, 0)
			require.Error(t, err)
			require.Nil(t, got)
		})
	}
}

func TestInvalidImage(t *testing.T) {
	t.Parallel()
	for _, image := range []string{"", "gaia:latest", pinnedImage + "\nextra: x", pinnedImage[:len(pinnedImage)-1]} {
		_, err := Append([]byte(header+history), "cosmoshub", "cosmoshub-4", 30, image, 0)
		require.Error(t, err)
	}
}
