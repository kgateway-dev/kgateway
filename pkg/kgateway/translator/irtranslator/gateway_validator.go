package irtranslator

import (
	"context"
	"slices"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
)

// gatewayValidator validates configuration for one Gateway with the validation
// runtime of the Gateway's current bootstrap. New proxy pods start with that
// bootstrap.
type gatewayValidator struct {
	inner   validator.Validator
	runtime *envoybootstrapv3.Bootstrap
}

var _ validator.Validator = &gatewayValidator{}

// validatorForGateway returns v for a Gateway whose bootstrap uses Envoy's defaults.
// Otherwise it returns a validator that validates with the Gateway's validation
// runtime.
func validatorForGateway(v validator.Validator, gw *ir.Gateway) validator.Validator {
	if v == nil || gw == nil {
		return v
	}
	runtime := gw.ValidationInputs.GetRuntime()
	if runtime.Encoded == "" {
		return v
	}
	return &gatewayValidator{inner: v, runtime: runtime.Bootstrap}
}

// Validate validates bs with the Gateway's validation runtime.
func (g *gatewayValidator) Validate(ctx context.Context, bs *envoybootstrapv3.Bootstrap) error {
	return g.inner.Validate(ctx, withValidationRuntime(bs, g.runtime))
}

// withValidationRuntime returns bs with the runtime layers of runtime added after the
// layers of bs. It does not modify bs. If runtime has no layers, it returns bs.
func withValidationRuntime(bs, runtime *envoybootstrapv3.Bootstrap) *envoybootstrapv3.Bootstrap {
	layers := runtime.GetLayeredRuntime().GetLayers()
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
