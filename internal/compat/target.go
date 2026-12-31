// Package compat confines the maintenance branch opt-in to explicitly named normal fullnodes.
package compat

import (
	"os"
	"regexp"
	"slices"
	"strings"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
)

const Canary = "cosmos.strange.love/split-helper-canary"

var pinned = regexp.MustCompile(`^[^@[:space:]]+@sha256:[0-9a-f]{64}$`)

func Target(namespace, name string) bool {
	return cosmosv1.ManagedFullNodeKind() == cosmosv1.CosmosFullNodeController &&
		namespace != "" && name != "" && slices.Contains(strings.Split(os.Getenv("SPLIT_HELPER_TARGET"), ","), namespace+"/"+name) &&
		pinned.MatchString(os.Getenv("SPLIT_HELPER_IMAGE"))
}

// Split requires an explicit compatible image on this CR. Never infer the CLI from a version tag.
func Split(crd *cosmosv1.CosmosFullNode) bool {
	images := crd.Spec.InjectedImages
	return Target(crd.Namespace, crd.Name) && images != nil && images.Operator != nil &&
		*images.Operator == os.Getenv("SPLIT_HELPER_IMAGE")
}

// ForPod lets named replicas trial the configured image before changing the fleet pin.
// Derive a copy for Pod construction only. Other replicas retain the original template.
func ForPod(crd *cosmosv1.CosmosFullNode, name string) *cosmosv1.CosmosFullNode {
	if name == "" || !slices.Contains(strings.Split(crd.Annotations[Canary], ","), name) || !Target(crd.Namespace, crd.Name) ||
		crd.Spec.InjectedImages == nil || crd.Spec.InjectedImages.Operator == nil || Split(crd) {
		return crd
	}
	copy := crd.DeepCopy()
	image := os.Getenv("SPLIT_HELPER_IMAGE")
	copy.Spec.InjectedImages.Operator = &image
	return copy
}
