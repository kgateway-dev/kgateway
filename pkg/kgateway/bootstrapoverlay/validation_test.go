package bootstrapoverlay

import (
	"strings"
	"testing"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	regexenginesv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/regex_engines/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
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

func TestRuntimeLayers(t *testing.T) {
	// Take the runtime layers of a bootstrap with every kind of runtime layer.
	runtime := RuntimeLayers(parseYAMLBootstrap(t, runtimeSource))

	// Only the static layers remain, in order.
	var layers []string
	for _, l := range runtime.GetLayeredRuntime().GetLayers() {
		layers = append(layers, l.GetName())
	}
	assert.Equal(t, []string{"limits", "overrides"}, layers, "only static layers should be kept")
	assert.Nil(t, runtime.GetStaticResources(), "listeners should be left out")

	// A bootstrap without a static layer has empty runtime layers.
	empty, err := EncodeRuntimeLayers(RuntimeLayers(parseYAMLBootstrap(t, `{layered_runtime: {layers: [{name: admin_layer, admin_layer: {}}]}}`)))
	require.NoError(t, err)
	assert.Equal(t, EmptyRuntimeLayers, empty)
}

// TestGoogleRE2HasNoFields checks that RuntimeLayers can leave out
// default_regex_engine. GoogleRE2 is the only regex engine the proxy's Envoy can
// load. With no fields, it accepts what Envoy's default engine accepts. If
// envoyproxy/go-control-plane adds a field to it, an overlay can change which regexes
// Envoy accepts. Then RuntimeLayers must also return default_regex_engine.
func TestGoogleRE2HasNoFields(t *testing.T) {
	// Read GoogleRE2's fields from its descriptor.
	fields := (&regexenginesv3.GoogleRE2{}).ProtoReflect().Descriptor().Fields()

	// It has none.
	assert.Zero(t, fields.Len(), "GoogleRE2 gained a field; add default_regex_engine to RuntimeLayers with a test that shows the field changes what Envoy accepts")
}

func TestEncodeRuntimeLayers(t *testing.T) {
	// Encode the runtime layers.
	runtime := RuntimeLayers(parseYAMLBootstrap(t, runtimeSource))
	encoded, err := EncodeRuntimeLayers(runtime)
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

	// The same runtime layers, built separately, encode to the same string.
	again, err := EncodeRuntimeLayers(RuntimeLayers(parseYAMLBootstrap(t, runtimeSource)))
	require.NoError(t, err)
	assert.Equal(t, encoded, again)

	// The encoding parses back to the runtime layers.
	parsed, err := ParseRuntimeLayers(encoded)
	require.NoError(t, err)
	assert.True(t, proto.Equal(runtime, parsed), "the runtime layers should round-trip")
}

func TestValidationInputs(t *testing.T) {
	// Encode runtime layers with ports out of order and repeated.
	runtime, err := EncodeRuntimeLayers(RuntimeLayers(parseYAMLBootstrap(t, runtimeSource)))
	require.NoError(t, err)
	encoded, err := EncodeValidationInputs(runtime, []uint32{19000, 9000, 8082, 9000})
	require.NoError(t, err)

	// Decoding returns the runtime layers byte for byte, so their digest matches the
	// one in the proxy's node metadata. It returns the ports sorted and without
	// duplicates.
	inputs, err := DecodeValidationInputs(encoded)
	require.NoError(t, err)
	assert.Equal(t, runtime, string(inputs.RuntimeLayers))
	assert.Equal(t, []uint32{8082, 9000, 19000}, inputs.ReservedPorts)

	// Data that is not JSON fails to decode.
	_, err = DecodeValidationInputs("not json")
	require.ErrorContains(t, err, "the bootstrap validation inputs do not decode")
}

func TestRuntimeLayersDigest(t *testing.T) {
	runtime, err := EncodeRuntimeLayers(RuntimeLayers(parseYAMLBootstrap(t, runtimeSource)))
	require.NoError(t, err)

	assert.Len(t, RuntimeLayersDigest(runtime), 64, "runtime layers have a hex SHA-256 digest")
	assert.Equal(t, RuntimeLayersDigest(runtime), RuntimeLayersDigest(runtime), "the digest is stable")
	assert.Empty(t, RuntimeLayersDigest(""), "Envoy's defaults have an empty digest")
	assert.Empty(t, RuntimeLayersDigest(EmptyRuntimeLayers), "runtime layers that set nothing are Envoy's defaults")
}

func TestNodeValidation(t *testing.T) {
	runtime, err := EncodeRuntimeLayers(RuntimeLayers(parseYAMLBootstrap(t, runtimeSource)))
	require.NoError(t, err)

	t.Run("round trip", func(t *testing.T) {
		// Set the summary on a bootstrap with no node.
		bs := &envoybootstrapv3.Bootstrap{}
		SetNodeValidation(bs, runtime, []uint32{19000, 8082, 19000})

		// Reading it returns the digest and the sorted ports.
		got, ok, err := GetNodeValidation(bs.GetNode())
		require.NoError(t, err)
		require.True(t, ok, "the summary should be set")
		assert.Equal(t, NodeValidation{RuntimeLayersDigest: RuntimeLayersDigest(runtime), ReservedPorts: []uint32{8082, 19000}}, got)
	})

	t.Run("replaces an overlay's value and keeps other metadata", func(t *testing.T) {
		// Start from a node whose metadata an overlay set, including the key.
		bs := &envoybootstrapv3.Bootstrap{Node: &envoycorev3.Node{Metadata: &structpb.Struct{Fields: map[string]*structpb.Value{
			"team":            structpb.NewStringValue("a"),
			NodeValidationKey: structpb.NewStringValue("from an overlay"),
		}}}}
		SetNodeValidation(bs, "", []uint32{8082})

		// The key holds the summary, and the other field is kept.
		got, ok, err := GetNodeValidation(bs.GetNode())
		require.NoError(t, err)
		require.True(t, ok, "the summary should be set")
		assert.Equal(t, NodeValidation{ReservedPorts: []uint32{8082}}, got)
		assert.Equal(t, "a", bs.GetNode().GetMetadata().GetFields()["team"].GetStringValue())
	})

	t.Run("absent", func(t *testing.T) {
		for _, node := range []*envoycorev3.Node{nil, {}, {Metadata: &structpb.Struct{}}} {
			_, ok, err := GetNodeValidation(node)
			require.NoError(t, err)
			assert.False(t, ok, "a node without the key has no summary")
		}
	})

	malformed := map[string]struct {
		value   *structpb.Value
		wantErr string
	}{
		"not a struct": {
			value:   structpb.NewStringValue("x"),
			wantErr: "node metadata xds_validation is not a struct",
		},
		"digest is not a string": {
			value:   structValue(t, map[string]any{"runtime_layers_sha256": 1.0, "reserved_ports": []any{}}),
			wantErr: "node metadata xds_validation.runtime_layers_sha256 is not a string",
		},
		"ports are missing": {
			value:   structValue(t, map[string]any{"runtime_layers_sha256": ""}),
			wantErr: "node metadata xds_validation.reserved_ports is not a list",
		},
		"a port is a string": {
			value:   structValue(t, map[string]any{"runtime_layers_sha256": "", "reserved_ports": []any{"8082"}}),
			wantErr: "node metadata xds_validation.reserved_ports holds 8082, which is not a port",
		},
		"a port is out of range": {
			value:   structValue(t, map[string]any{"runtime_layers_sha256": "", "reserved_ports": []any{70000.0}}),
			wantErr: "node metadata xds_validation.reserved_ports holds 70000, which is not a port",
		},
		"a port is not a whole number": {
			value:   structValue(t, map[string]any{"runtime_layers_sha256": "", "reserved_ports": []any{80.5}}),
			wantErr: "node metadata xds_validation.reserved_ports holds 80.5, which is not a port",
		},
	}
	for name, tc := range malformed {
		t.Run(name, func(t *testing.T) {
			node := &envoycorev3.Node{Metadata: &structpb.Struct{Fields: map[string]*structpb.Value{NodeValidationKey: tc.value}}}
			_, ok, err := GetNodeValidation(node)
			assert.True(t, ok, "the key is set")
			require.EqualError(t, err, tc.wantErr)
		})
	}
}

// structValue returns m as a structpb Struct value.
func structValue(t *testing.T, m map[string]any) *structpb.Value {
	t.Helper()
	s, err := structpb.NewStruct(m)
	require.NoError(t, err)
	return structpb.NewStructValue(s)
}
