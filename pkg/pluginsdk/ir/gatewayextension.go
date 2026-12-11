package ir

import (
	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
)

// GatewayExtension represents the internal representation of a GatewayExtension.
type GatewayExtension struct {
	// ObjectSource identifies the source of this extension.
	ObjectSource

	// Obj is the GatewayExtension this IR was built from. Equals compares its version, which
	// covers every field copied from its spec.
	Obj metav1.Object

	// ExtAuth configuration for ExtAuth extension type.
	// +noKrtEquals copied from Obj's spec, which versionEquals(Obj) covers
	ExtAuth *kgateway.ExtAuthProvider

	// ExtProc configuration for ExtProc extension type.
	// +noKrtEquals copied from Obj's spec, which versionEquals(Obj) covers
	ExtProc *kgateway.ExtProcProvider

	// RateLimit configuration for RateLimit extension type.
	// This is specifically for global rate limiting that communicates with an external rate limit service.
	// +noKrtEquals copied from Obj's spec, which versionEquals(Obj) covers
	RateLimit *kgateway.RateLimitProvider

	// JWT configures the jwt providers
	// +noKrtEquals copied from Obj's spec, which versionEquals(Obj) covers
	JWT *kgateway.JWT

	// OAuth2 configuration for OAuth2 extension type.
	// +noKrtEquals copied from Obj's spec, which versionEquals(Obj) covers
	OAuth2 *kgateway.OAuth2Provider

	// PrecedenceWeight specifies the precedence weight associated with the provider.
	// A higher weight implies higher priority.
	// It is used to order provider filters by their weight.
	PrecedenceWeight int32
}

var (
	_ krt.ResourceNamer             = GatewayExtension{}
	_ krt.Equaler[GatewayExtension] = GatewayExtension{}
)

// ResourceName returns the unique name for this extension.
func (e GatewayExtension) ResourceName() string {
	return e.ObjectSource.ResourceName()
}

func (e GatewayExtension) Equals(other GatewayExtension) bool {
	if e.ObjectSource != other.ObjectSource {
		return false
	}
	if !versionEquals(e.Obj, other.Obj) {
		return false
	}
	if e.PrecedenceWeight != other.PrecedenceWeight {
		return false
	}
	return true
}
