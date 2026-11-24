package irtranslator

import (
	"context"
	"slices"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
)

// gatewayValidator validates configuration for one Gateway with the runtime layers
// of the Gateway's current bootstrap. New proxy pods start with that bootstrap.
type gatewayValidator struct {
	inner         validator.Validator
	runtimeLayers *envoybootstrapv3.Bootstrap
}

var _ validator.Validator = &gatewayValidator{}

// validatorForGateway returns v for a Gateway whose bootstrap uses Envoy's defaults.
// Otherwise it returns a validator that validates with the Gateway's runtime layers.
func validatorForGateway(v validator.Validator, gw *ir.Gateway) validator.Validator {
	if v == nil || gw == nil {
		return v
	}
	runtimeLayers := gw.ValidationInputs.GetRuntimeLayers()
	if runtimeLayers.Encoded == "" {
		return v
	}
	return &gatewayValidator{inner: v, runtimeLayers: runtimeLayers.Bootstrap}
}

// Validate validates bs with the Gateway's runtime layers.
func (g *gatewayValidator) Validate(ctx context.Context, bs *envoybootstrapv3.Bootstrap) error {
	return g.inner.Validate(ctx, withRuntimeLayers(bs, g.runtimeLayers))
}

// withRuntimeLayers returns bs with the layers of runtimeLayers added after the
// layers of bs. It does not modify bs. If runtimeLayers has no layers, it returns bs.
func withRuntimeLayers(bs, runtimeLayers *envoybootstrapv3.Bootstrap) *envoybootstrapv3.Bootstrap {
	layers := runtimeLayers.GetLayeredRuntime().GetLayers()
	if len(layers) == 0 {
		return bs
	}

	// Share bs's other fields rather than copying the configuration under validation.
	out := cloneWithoutField(bs, "layered_runtime")
	out.LayeredRuntime = &envoybootstrapv3.LayeredRuntime{
		Layers: slices.Concat(bs.GetLayeredRuntime().GetLayers(), layers),
	}
	return out
}
