package ir

import (
	"reflect"

	"istio.io/istio/pkg/kube/krt"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
)

// GatewayExtension represents the internal representation of a GatewayExtension.
type GatewayExtension struct {
	// ObjectSource identifies the source of this extension.
	ObjectSource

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
	if !reflect.DeepEqual(e.ExtAuth, other.ExtAuth) { //nolint:krtequals // deep API type with no protos: DeepEqual can only err toward a needless recompute, a hand-written comparison would miss new fields
		return false
	}
	if !reflect.DeepEqual(e.ExtProc, other.ExtProc) { //nolint:krtequals // deep API type with no protos: DeepEqual can only err toward a needless recompute, a hand-written comparison would miss new fields
		return false
	}
	if !reflect.DeepEqual(e.RateLimit, other.RateLimit) { //nolint:krtequals // deep API type with no protos: DeepEqual can only err toward a needless recompute, a hand-written comparison would miss new fields
		return false
	}
	if !reflect.DeepEqual(e.JWT, other.JWT) { //nolint:krtequals // deep API type with no protos: DeepEqual can only err toward a needless recompute, a hand-written comparison would miss new fields
		return false
	}
	if !reflect.DeepEqual(e.OAuth2, other.OAuth2) { //nolint:krtequals // deep API type with no protos: DeepEqual can only err toward a needless recompute, a hand-written comparison would miss new fields
		return false
	}
	if e.PrecedenceWeight != other.PrecedenceWeight {
		return false
	}
	return true
}
