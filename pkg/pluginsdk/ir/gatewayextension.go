package ir

import (
	"reflect"

	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
)

// GatewayExtension represents the internal representation of a GatewayExtension.
type GatewayExtension struct {
	// ObjectSource identifies the source of this extension.
	ObjectSource

	// Obj is the GatewayExtension this IR was built from. When both sides set it, Equals
	// compares its version, which covers every field copied from its spec. An IR built
	// without it (out-of-tree producers, static fixtures) falls back to comparing those
	// fields directly.
	Obj metav1.Object

	// ExtAuth configuration for ExtAuth extension type.
	ExtAuth *kgateway.ExtAuthProvider

	// ExtProc configuration for ExtProc extension type.
	ExtProc *kgateway.ExtProcProvider

	// RateLimit configuration for RateLimit extension type.
	// This is specifically for global rate limiting that communicates with an external rate limit service.
	RateLimit *kgateway.RateLimitProvider

	// JWT configures the jwt providers
	JWT *kgateway.JWT

	// OAuth2 configuration for OAuth2 extension type.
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
	// versionEquals is true for two nil Objs, which says nothing about the specs, so an IR
	// built without Obj compares them directly. The provider types are deep API types with
	// no protos: DeepEqual can only err toward a needless recompute, while a hand-written
	// comparison would miss fields added later.
	if e.Obj == nil {
		if !reflect.DeepEqual(e.ExtAuth, other.ExtAuth) || //nolint:krtequals // see the comment above
			!reflect.DeepEqual(e.ExtProc, other.ExtProc) || //nolint:krtequals // see the comment above
			!reflect.DeepEqual(e.RateLimit, other.RateLimit) || //nolint:krtequals // see the comment above
			!reflect.DeepEqual(e.JWT, other.JWT) || //nolint:krtequals // see the comment above
			!reflect.DeepEqual(e.OAuth2, other.OAuth2) { //nolint:krtequals // see the comment above
			return false
		}
	}
	if e.PrecedenceWeight != other.PrecedenceWeight {
		return false
	}
	return true
}
