package bootstrapoverlay

import (
	"strings"
	"testing"

	regexenginesv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/regex_engines/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// runtimeSource is a bootstrap with every kind of runtime layer.
const runtimeSource = `
layered_runtime:
  layers:
  - {name: admin_layer, admin_layer: {}}
  - name: limits
    static_layer: {re2.max_program_size.error_level: 1000, b: "x<y"}
  - {name: rtds, rtds_layer: {name: rtds, rtds_config: {ads: {}}}}
  - {name: disk, disk_layer: {symlink_root: /srv/runtime}}
  - name: overrides
    static_layer: {a: 1}
static_resources:
  listeners:
  - name: extra
    address: {socket_address: {address: 0.0.0.0, port_value: 9000}}
`

func TestValidationRuntime(t *testing.T) {
	// Take the validation runtime of a bootstrap with every kind of runtime layer.
	runtime := ValidationRuntime(parseYAMLBootstrap(t, runtimeSource))

	// Only the static layers remain, in order.
	var layers []string
	for _, l := range runtime.GetLayeredRuntime().GetLayers() {
		layers = append(layers, l.GetName())
	}
	assert.Equal(t, []string{"limits", "overrides"}, layers, "only static layers belong in the validation runtime")
	assert.Nil(t, runtime.GetStaticResources(), "listeners do not belong in the validation runtime")

	// A bootstrap without a static layer has an empty validation runtime.
	empty, err := EncodeValidationRuntime(ValidationRuntime(parseYAMLBootstrap(t, `{layered_runtime: {layers: [{name: admin_layer, admin_layer: {}}]}}`)))
	require.NoError(t, err)
	assert.Equal(t, EmptyValidationRuntime, empty)
}

// TestGoogleRE2HasNoFields checks that ValidationRuntime can leave out
// default_regex_engine. GoogleRE2 is the only regex engine the proxy's Envoy can
// load. With no fields, it accepts what Envoy's default engine accepts. If
// go-control-plane adds a field to it, an overlay can change which regexes Envoy
// accepts. Then default_regex_engine must be in the validation runtime.
func TestGoogleRE2HasNoFields(t *testing.T) {
	// Read GoogleRE2's fields from its descriptor.
	fields := (&regexenginesv3.GoogleRE2{}).ProtoReflect().Descriptor().Fields()

	// It has none.
	assert.Zero(t, fields.Len(), "GoogleRE2 gained a field; add default_regex_engine to ValidationRuntime with a test that shows the field changes what Envoy accepts")
}

func TestEncodeValidationRuntime(t *testing.T) {
	// Encode the validation runtime.
	runtime := ValidationRuntime(parseYAMLBootstrap(t, runtimeSource))
	encoded, err := EncodeValidationRuntime(runtime)
	require.NoError(t, err)

	// Keys are sorted and snake_case, with no whitespace.
	assert.JSONEq(t, `{
		"layered_runtime": {"layers": [
			{"name": "limits", "static_layer": {"b": "x<y", "re2.max_program_size.error_level": 1000}},
			{"name": "overrides", "static_layer": {"a": 1}}
		]}
	}`, encoded)
	assert.NotContains(t, encoded, " ", "the encoding should have no whitespace")
	assert.Less(t, strings.Index(encoded, `"b"`), strings.Index(encoded, `"re2.`), "keys should be sorted")

	// The same validation runtime, built separately, encodes to the same string.
	again, err := EncodeValidationRuntime(ValidationRuntime(parseYAMLBootstrap(t, runtimeSource)))
	require.NoError(t, err)
	assert.Equal(t, encoded, again)

	// The encoding parses back to the validation runtime.
	parsed, err := ParseValidationRuntime(encoded)
	require.NoError(t, err)
	assert.True(t, proto.Equal(runtime, parsed), "the validation runtime should round-trip")
}

func TestValidationInputs(t *testing.T) {
	// Encode a validation runtime with ports out of order and repeated.
	runtime, err := EncodeValidationRuntime(ValidationRuntime(parseYAMLBootstrap(t, runtimeSource)))
	require.NoError(t, err)
	encoded, err := EncodeValidationInputs(runtime, []uint32{19000, 9000, 8082, 9000})
	require.NoError(t, err)

	// Decoding returns the validation runtime byte for byte, so the controller can
	// compare the one in the ConfigMap key with the one in a pod annotation. It
	// returns the ports sorted and without duplicates.
	inputs, err := DecodeValidationInputs(encoded)
	require.NoError(t, err)
	assert.Equal(t, runtime, string(inputs.Runtime))
	assert.Equal(t, []uint32{8082, 9000, 19000}, inputs.ReservedPorts)

	// Data that is not JSON fails to decode.
	_, err = DecodeValidationInputs("not json")
	require.ErrorContains(t, err, "the bootstrap validation inputs do not decode")
}
