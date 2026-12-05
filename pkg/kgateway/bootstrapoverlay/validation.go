package bootstrapoverlay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	"google.golang.org/protobuf/encoding/protojson"
)

const (
	// ValidationKey is the key in a Gateway's generated bootstrap ConfigMap that holds
	// the inputs the translator uses to validate the Gateway's xDS. These are the
	// validation runtime of the current bootstrap and the ports that bootstrap listens
	// on, encoded as ValidationInputs. Envoy does not read this key.
	ValidationKey = "xds_validation.json"
	// ValidationAnnotation is the pod-template annotation that holds the validation
	// runtime and listener ports of the bootstrap the pod starts with, encoded as
	// ValidationInputs. When the proxy connects, the controller holds its first xDS
	// snapshot until the Gateway's configuration has been validated with those ports
	// reserved. Under strict validation, it must also have been validated with that
	// validation runtime.
	ValidationAnnotation = "kgateway.dev/xds-validation-bootstrap"
	// ChecksumAnnotation is the pod-template annotation that holds the hex SHA-256 of
	// the bootstrap the pod starts with. A bootstrap change changes the annotation,
	// which rolls out new pods. A pod that reads the generated ConfigMap reads the key
	// envoy-<checksum>.yaml.
	ChecksumAnnotation = "kgateway.dev/checksum-config"
	// MaxValidationRuntimeSize is the largest encoded validation runtime the deployer
	// writes. It keeps the pod annotation well under the 256 KiB limit on the total
	// size of a pod's annotations.
	MaxValidationRuntimeSize = 64 * 1024
	// EmptyValidationRuntime is the encoded validation runtime of a bootstrap without
	// static runtime layers. Validating with it is the same as validating with Envoy's defaults.
	EmptyValidationRuntime = "{}"
)

// ValidationInputs is the content of the ValidationKey and of the ValidationAnnotation.
type ValidationInputs struct {
	// Runtime is the validation runtime, as EncodeValidationRuntime writes it.
	Runtime json.RawMessage `json:"runtime"`
	// ReservedPorts are the ports the bootstrap listens on, sorted. They are reserved
	// for the Gateway in addition to the static reserved ports.
	ReservedPorts []uint32 `json:"reservedPorts"`
}

// ValidationRuntime returns the fields of bs that change which xDS configuration Envoy
// accepts and that Envoy can load in the controller. These are the static runtime
// layers, which set limits such as re2.max_program_size.error_level. Overlays can add
// only static layers.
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
func ValidationRuntime(bs *envoybootstrapv3.Bootstrap) *envoybootstrapv3.Bootstrap {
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

// EncodeValidationRuntime encodes runtime, as ValidationRuntime returns it, as compact
// proto JSON with snake_case field names and sorted keys. Equal validation runtimes
// always encode to the same string, so the translator can compare them as strings.
func EncodeValidationRuntime(runtime *envoybootstrapv3.Bootstrap) (string, error) {
	// protojson varies its whitespace between builds on purpose. So decode its output
	// and encode it again with encoding/json, which sorts keys and writes no
	// whitespace. UseNumber keeps each number as protojson wrote it.
	jsn, err := outputMarshaler.Marshal(runtime)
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

// ParseValidationRuntime parses a validation runtime that EncodeValidationRuntime wrote.
func ParseValidationRuntime(s string) (*envoybootstrapv3.Bootstrap, error) {
	bs := &envoybootstrapv3.Bootstrap{}
	if err := protojson.Unmarshal([]byte(s), bs); err != nil {
		return nil, err
	}
	return bs, nil
}

// EncodeValidationInputs encodes the content of the ValidationKey and of the
// ValidationAnnotation. runtime is a validation runtime that EncodeValidationRuntime
// wrote. The reserved ports are sorted, and duplicates are removed.
func EncodeValidationInputs(runtime string, reservedPorts []uint32) (string, error) {
	ports := slices.Sorted(slices.Values(reservedPorts))
	out, err := json.Marshal(ValidationInputs{
		Runtime:       json.RawMessage(runtime),
		ReservedPorts: slices.Compact(ports),
	})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// DecodeValidationInputs decodes the content of the ValidationKey or the
// ValidationAnnotation.
func DecodeValidationInputs(s string) (ValidationInputs, error) {
	var out ValidationInputs
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return ValidationInputs{}, fmt.Errorf("the bootstrap validation inputs do not decode: %w", err)
	}
	return out, nil
}
