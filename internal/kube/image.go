package kube

import "strings"

// ParseImageVersion parses the version (aka tag) out of imageRef.
// As an example, "busybox:stable" would return "stable".
// If no tag, defaults to "latest".
func ParseImageVersion(imageRef string) string {
	parts := strings.Split(imageRef, ":")
	if len(parts) != 2 {
		return "latest"
	}
	v := parts[1]
	if v == "" {
		v = "latest"
	}
	// The parsed version is used as app.kubernetes.io/version on every child
	// resource. OCI digests are 64 hexadecimal characters, while Kubernetes
	// label values are limited to 63 characters. Normalize the value here so
	// builders that do not otherwise rewrite ObjectMeta cannot emit an invalid
	// Service, ServiceAccount, Role, or RoleBinding.
	return trimMiddle(v, 63)
}
