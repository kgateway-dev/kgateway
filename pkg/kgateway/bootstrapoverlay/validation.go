package bootstrapoverlay

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	// ValidationKey is the key in a Gateway's generated bootstrap ConfigMap that holds
	// the inputs the translator uses to validate the Gateway's xDS. These are the
	// runtime layers of the current bootstrap and the ports that bootstrap listens on,
	// encoded as ValidationInputs. Envoy does not read this key.
	ValidationKey = "xds_validation.json"
	// NodeValidationKey is the node.metadata field of a merged bootstrap that holds a
	// summary of its validation inputs:
	//   - runtime_layers_sha256: the result of RuntimeLayersDigest for its runtime
	//     layers
	//   - reserved_ports: the ports it listens on
	//
	// Envoy sends its node metadata to the controller when it connects.
	NodeValidationKey = "xds_validation"
	// ChecksumAnnotation is the pod-template annotation that holds the hex SHA-256 of
	// the bootstrap that was current when the pod template was written. A bootstrap
	// change changes the annotation, which rolls out new pods. It does not say which
	// bootstrap a pod's Envoy runs. The node metadata summary does (see
	// NodeValidationKey).
	ChecksumAnnotation = "kgateway.dev/checksum-config"
	// MaxRuntimeLayersSize is the largest size, in bytes, of the encoded runtime layers
	// that the deployer writes. The translator adds the runtime layers to each
	// bootstrap it validates configuration with.
	MaxRuntimeLayersSize = 64 * 1024
	// EmptyRuntimeLayers is the encoding of a bootstrap's runtime layers when it has no
	// static layers. Validating with it is the same as validating with Envoy's defaults.
	EmptyRuntimeLayers = "{}"
)

// ValidationInputs is the content of the ValidationKey.
type ValidationInputs struct {
	// RuntimeLayers are the runtime layers, as EncodeRuntimeLayers writes them.
	RuntimeLayers json.RawMessage `json:"runtimeLayers"`
	// ReservedPorts are the ports the bootstrap listens on, sorted. They are reserved
	// for the Gateway in addition to the static reserved ports.
	ReservedPorts []uint32 `json:"reservedPorts"`
}

// RuntimeLayers returns the static runtime layers of bs. They set limits, such as
// re2.max_program_size.error_level, that change which xDS configuration Envoy
// accepts, and Envoy can load them in the controller. Overlays can add only static
// layers.
//
// It leaves out:
//   - The admin layer. It starts empty and holds only values set on a running proxy
//     with /runtime_modify.
//   - default_regex_engine. Its only engine, GoogleRE2, has no settings, so it
//     accepts what Envoy's default engine accepts. TestGoogleRE2HasNoFields fails
//     when GoogleRE2 gains a field.
//
// Add a field here only with a test that shows it changes what Envoy accepts.
// TestGatewayValidatorWithEnvoy in pkg/kgateway/translator/irtranslator does this
// for runtime layers.
func RuntimeLayers(bs *envoybootstrapv3.Bootstrap) *envoybootstrapv3.Bootstrap {
	// Keep each static layer, in order, since a later layer overrides an earlier one.
	out := &envoybootstrapv3.Bootstrap{}
	for _, l := range bs.GetLayeredRuntime().GetLayers() {
		if l.GetStaticLayer() == nil {
			continue
		}
		if out.LayeredRuntime == nil {
			out.LayeredRuntime = &envoybootstrapv3.LayeredRuntime{}
		}
		out.LayeredRuntime.Layers = append(out.LayeredRuntime.Layers, l)
	}
	return out
}

// EncodeRuntimeLayers encodes layers, as RuntimeLayers returns them, as compact
// proto JSON with snake_case field names and sorted keys. Equal runtime layers
// always encode to the same string, so the translator can compare them as strings.
func EncodeRuntimeLayers(layers *envoybootstrapv3.Bootstrap) (string, error) {
	// protojson varies its whitespace between builds on purpose. So decode its output
	// and encode it again with encoding/json, which sorts keys and writes no
	// whitespace. UseNumber keeps each number as protojson wrote it.
	jsn, err := outputMarshaler.Marshal(layers)
	if err != nil {
		return "", err
	}
	dec := json.NewDecoder(bytes.NewReader(jsn))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	out, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// ParseRuntimeLayers parses runtime layers that EncodeRuntimeLayers wrote.
func ParseRuntimeLayers(s string) (*envoybootstrapv3.Bootstrap, error) {
	bs := &envoybootstrapv3.Bootstrap{}
	if err := protojson.Unmarshal([]byte(s), bs); err != nil {
		return nil, err
	}
	return bs, nil
}

// EncodeValidationInputs encodes the content of the ValidationKey. runtimeLayers is
// an encoding that EncodeRuntimeLayers wrote. The reserved ports are sorted, and
// duplicates are removed.
func EncodeValidationInputs(runtimeLayers string, reservedPorts []uint32) (string, error) {
	out, err := json.Marshal(ValidationInputs{
		RuntimeLayers: json.RawMessage(runtimeLayers),
		ReservedPorts: sortedPorts(reservedPorts),
	})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// DecodeValidationInputs decodes the content of the ValidationKey.
func DecodeValidationInputs(s string) (ValidationInputs, error) {
	var out ValidationInputs
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return ValidationInputs{}, fmt.Errorf("the bootstrap validation inputs do not decode: %w", err)
	}
	return out, nil
}

// NormalizeRuntimeLayers returns "" for encoded runtime layers that set nothing. It
// returns any other encoding unchanged.
func NormalizeRuntimeLayers(layers string) string {
	if layers == EmptyRuntimeLayers {
		return ""
	}
	return layers
}

// RuntimeLayersDigest returns the hex SHA-256 of encoded runtime layers. It returns
// "" for runtime layers that set nothing, so Envoy's defaults have an empty digest.
func RuntimeLayersDigest(layers string) string {
	layers = NormalizeRuntimeLayers(layers)
	if layers == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(layers))
	return hex.EncodeToString(sum[:])
}

// NodeValidation is the summary of a bootstrap's validation inputs that the
// bootstrap's NodeValidationKey holds.
type NodeValidation struct {
	// RuntimeLayersDigest is the result of RuntimeLayersDigest for the runtime
	// layers. It is empty for Envoy's defaults.
	RuntimeLayersDigest string
	// ReservedPorts are the ports the bootstrap listens on, sorted.
	ReservedPorts []uint32
}

const (
	nodeRuntimeLayersDigestField = "runtime_layers_sha256"
	nodeReservedPortsField       = "reserved_ports"
)

// SetNodeValidation sets the NodeValidationKey field of bs's node metadata to a
// summary of runtimeLayers and reservedPorts. runtimeLayers is an encoding that
// EncodeRuntimeLayers wrote. It replaces any value an overlay set for that key. The
// reserved ports are sorted, and duplicates are removed.
func SetNodeValidation(bs *envoybootstrapv3.Bootstrap, runtimeLayers string, reservedPorts []uint32) {
	// Build the summary.
	ports := sortedPorts(reservedPorts)
	portValues := make([]*structpb.Value, 0, len(ports))
	for _, p := range ports {
		portValues = append(portValues, structpb.NewNumberValue(float64(p)))
	}
	summary := structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{
		nodeRuntimeLayersDigestField: structpb.NewStringValue(RuntimeLayersDigest(runtimeLayers)),
		nodeReservedPortsField:       structpb.NewListValue(&structpb.ListValue{Values: portValues}),
	}})

	// Set it in the node metadata.
	if bs.Node == nil {
		bs.Node = &envoycorev3.Node{}
	}
	if bs.Node.Metadata == nil {
		bs.Node.Metadata = &structpb.Struct{}
	}
	if bs.Node.Metadata.Fields == nil {
		bs.Node.Metadata.Fields = map[string]*structpb.Value{}
	}
	bs.Node.Metadata.Fields[NodeValidationKey] = summary
}

// GetNodeValidation reads the NodeValidationKey of node's metadata. It returns false
// when the key is not set. It returns an error when the key does not hold a summary
// that SetNodeValidation wrote.
func GetNodeValidation(node *envoycorev3.Node) (NodeValidation, bool, error) {
	// Find the summary.
	v, ok := node.GetMetadata().GetFields()[NodeValidationKey]
	if !ok {
		return NodeValidation{}, false, nil
	}
	fields := v.GetStructValue().GetFields()
	if fields == nil {
		return NodeValidation{}, true, fmt.Errorf("node metadata %s is not a struct", NodeValidationKey)
	}

	// Read the runtime layers digest.
	digest, ok := fields[nodeRuntimeLayersDigestField].GetKind().(*structpb.Value_StringValue)
	if !ok {
		return NodeValidation{}, true, fmt.Errorf("node metadata %s.%s is not a string", NodeValidationKey, nodeRuntimeLayersDigestField)
	}

	// Read the reserved ports.
	portsList, ok := fields[nodeReservedPortsField].GetKind().(*structpb.Value_ListValue)
	if !ok {
		return NodeValidation{}, true, fmt.Errorf("node metadata %s.%s is not a list", NodeValidationKey, nodeReservedPortsField)
	}
	var ports []uint32
	for _, pv := range portsList.ListValue.GetValues() {
		n, ok := pv.GetKind().(*structpb.Value_NumberValue)
		if !ok || n.NumberValue < 0 || n.NumberValue > math.MaxUint16 || n.NumberValue != math.Trunc(n.NumberValue) {
			return NodeValidation{}, true, fmt.Errorf("node metadata %s.%s holds %v, which is not a port", NodeValidationKey, nodeReservedPortsField, pv.AsInterface())
		}
		ports = append(ports, uint32(n.NumberValue))
	}
	return NodeValidation{RuntimeLayersDigest: digest.StringValue, ReservedPorts: sortedPorts(ports)}, true, nil
}

// sortedPorts returns a sorted copy of ports without duplicates.
func sortedPorts(ports []uint32) []uint32 {
	return slices.Compact(slices.Sorted(slices.Values(ports)))
}
