package irtranslator

import (
	"context"
	"errors"
	"testing"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	envoy_type_matcher_v3 "github.com/envoyproxy/go-control-plane/envoy/type/matcher/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/bootstrapoverlay"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
)

// raisedRE2Runtime raises the RE2 program size limit from its default of 100.
const raisedRE2Runtime = `{"layered_runtime":{"layers":[{"name":"limits","static_layer":{"re2.max_program_size.error_level":10000}}]}}`

// parsedRuntime returns the parsed form of an encoded validation runtime. An empty
// string gives an empty runtime.
func parsedRuntime(t *testing.T, runtime string) ir.ValidationRuntime {
	t.Helper()
	if runtime == "" {
		return ir.ValidationRuntime{}
	}
	bs, err := bootstrapoverlay.ParseValidationRuntime(runtime)
	require.NoError(t, err)
	return ir.ValidationRuntime{Encoded: runtime, Bootstrap: bs}
}

// gatewayWithRuntime returns a Gateway whose current bootstrap has the given
// validation runtime.
func gatewayWithRuntime(runtime ir.ValidationRuntime) *ir.Gateway {
	return &ir.Gateway{ValidationInputs: &ir.GatewayValidationInputs{Runtime: runtime}}
}

// runtimeLayerNames returns the names of bs's runtime layers.
func runtimeLayerNames(bs *envoybootstrapv3.Bootstrap) []string {
	var out []string
	for _, l := range bs.GetLayeredRuntime().GetLayers() {
		out = append(out, l.GetName())
	}
	return out
}

func TestValidatorForGatewayPassesThrough(t *testing.T) {
	inner := &routeMockValidator{}

	// A Gateway whose bootstrap uses Envoy's defaults validates with the inner validator.
	for name, gw := range map[string]*ir.Gateway{
		"no gateway":           nil,
		"no validation inputs": {},
		"only reserved ports":  {ValidationInputs: &ir.GatewayValidationInputs{ReservedPorts: []uint32{9000}}},
	} {
		assert.Same(t, inner, validatorForGateway(inner, gw), name)
	}

	// Without an inner validator there is nothing to wrap.
	assert.Nil(t, validatorForGateway(nil, gatewayWithRuntime(parsedRuntime(t, raisedRE2Runtime))))
}

func TestGatewayValidatorAddsRuntime(t *testing.T) {
	// Record the runtime layers of each bootstrap that the inner validator sees. The
	// inner validator returns its own error.
	var seen [][]string
	rejected := errors.New("rejected")
	inner := &routeMockValidator{validateFunc: func(_ context.Context, bs *envoybootstrapv3.Bootstrap) error {
		seen = append(seen, runtimeLayerNames(bs))
		return rejected
	}}
	v := validatorForGateway(inner, gatewayWithRuntime(parsedRuntime(t, raisedRE2Runtime)))

	// Validate a bootstrap that has a layer of its own.
	bs := &envoybootstrapv3.Bootstrap{LayeredRuntime: &envoybootstrapv3.LayeredRuntime{
		Layers: []*envoybootstrapv3.RuntimeLayer{{Name: "base"}},
	}}
	before := proto.CloneOf(bs)
	err := v.Validate(t.Context(), bs)

	// The inner validator ran once. The validation runtime's layers follow the
	// bootstrap's own layers. The inner validator's error is returned unchanged.
	assert.Equal(t, [][]string{{"base", "limits"}}, seen)
	assert.Same(t, rejected, err)
	assert.True(t, proto.Equal(before, bs), "adding a validation runtime must not modify the bootstrap under validation")
}

// A static runtime layer in the bootstrap changes which routes Envoy accepts, so
// validation must run with the validation runtime of the Gateway's current bootstrap.
func TestGatewayValidatorWithEnvoy(t *testing.T) {
	// A route whose regex compiles to more than RE2's default program size limit.
	route := newRouteWithPrefix("/")
	route.Match = &envoyroutev3.RouteMatch{PathSpecifier: &envoyroutev3.RouteMatch_SafeRegex{
		SafeRegex: &envoy_type_matcher_v3.RegexMatcher{Regex: "/(abcdefgh){20}"},
	}}
	envoy := validator.NewDocker()
	validate := func(gw *ir.Gateway) error {
		return validateFullRoutes(t.Context(), []*envoyroutev3.Route{route}, validatorForGateway(envoy, gw))
	}

	// Envoy's defaults reject the route.
	err := validate(nil)
	require.ErrorIs(t, err, validator.ErrInvalidXDS)
	assert.Contains(t, err.Error(), "program size")

	// A Gateway whose bootstrap raises the limit accepts it.
	require.NoError(t, validate(gatewayWithRuntime(parsedRuntime(t, raisedRE2Runtime))))

	// A lowered limit rejects a short regex that Envoy's defaults accept.
	short := newRouteWithPrefix("/")
	short.Match = &envoyroutev3.RouteMatch{PathSpecifier: &envoyroutev3.RouteMatch_SafeRegex{
		SafeRegex: &envoy_type_matcher_v3.RegexMatcher{Regex: "/abcdefghijklmnop"},
	}}
	require.NoError(t, validateFullRoutes(t.Context(), []*envoyroutev3.Route{short}, envoy))
	err = validateFullRoutes(t.Context(), []*envoyroutev3.Route{short}, validatorForGateway(envoy, gatewayWithRuntime(
		parsedRuntime(t, `{"layered_runtime":{"layers":[{"name":"limits","static_layer":{"re2.max_program_size.error_level":10}}]}}`),
	)))
	require.ErrorIs(t, err, validator.ErrInvalidXDS)
}
