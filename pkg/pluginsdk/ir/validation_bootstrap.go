package ir

import (
	"slices"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
)

// GatewayValidationInputs holds the parts of a Gateway's current proxy bootstrap that
// change which xDS configuration Envoy accepts. The current bootstrap is the one new
// pods start with. A nil *GatewayValidationInputs means the proxy runs with Envoy's
// defaults and listens only on the static reserved ports.
type GatewayValidationInputs struct {
	// Runtime is the validation runtime of the current bootstrap.
	Runtime ValidationRuntime
	// ReservedPorts are the ports the current bootstrap listens on. They are reserved
	// in addition to the static reserved ports.
	ReservedPorts []uint32
}

// ValidationRuntime holds the static runtime layers of one bootstrap. The translator
// adds them to each bootstrap it uses for xDS validation.
type ValidationRuntime struct {
	// Encoded is the encoded validation runtime. It is empty when the bootstrap sets no
	// runtime values, so Envoy's defaults apply.
	Encoded string
	// Bootstrap is the parsed form of Encoded.
	// +noKrtEquals derived from Encoded
	Bootstrap *envoybootstrapv3.Bootstrap `json:"-"`
}

// PodValidationInputs holds the values of a proxy pod's validation annotation. They
// describe the parts of the pod's starting bootstrap that decide which xDS
// configuration the pod accepts.
type PodValidationInputs struct {
	// Runtime is the encoded validation runtime, in the same form as
	// ValidationRuntime.Encoded. It is empty when the bootstrap sets no runtime values,
	// so Envoy's defaults apply.
	Runtime string
	// Ports are the ports the bootstrap listens on.
	Ports []uint32
}

// Equals compares the validation runtime and the ports.
func (b *PodValidationInputs) Equals(in *PodValidationInputs) bool {
	if b == nil || in == nil {
		return b == in
	}
	return b.Runtime == in.Runtime && slices.Equal(b.Ports, in.Ports)
}

// GetReservedPorts returns ReservedPorts, or nil when g is nil.
func (g *GatewayValidationInputs) GetReservedPorts() []uint32 {
	if g == nil {
		return nil
	}
	return g.ReservedPorts
}

// GetRuntime returns Runtime. When g is nil, it returns the zero value, which means
// Envoy's defaults.
func (g *GatewayValidationInputs) GetRuntime() ValidationRuntime {
	if g == nil {
		return ValidationRuntime{}
	}
	return g.Runtime
}

// Equals compares the encoded validation runtime and the reserved ports.
func (g *GatewayValidationInputs) Equals(in *GatewayValidationInputs) bool {
	if g == nil || in == nil {
		return g == in
	}
	return g.Runtime.Encoded == in.Runtime.Encoded && slices.Equal(g.ReservedPorts, in.ReservedPorts)
}
