package ir

import (
	"encoding/binary"
	"hash/fnv"
	"slices"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
)

// GatewayValidationInputs holds the parts of a Gateway's current proxy bootstrap that
// change which xDS configuration Envoy accepts. The current bootstrap is the one new
// pods start with. A nil *GatewayValidationInputs means the proxy runs with Envoy's
// defaults and listens only on the static reserved ports.
type GatewayValidationInputs struct {
	// RuntimeLayers are the runtime layers of the current bootstrap.
	RuntimeLayers RuntimeLayers
	// ReservedPorts are the ports the current bootstrap listens on. They are reserved
	// in addition to the static reserved ports.
	ReservedPorts []uint32
}

// RuntimeLayers holds the static runtime layers of one bootstrap. The translator
// adds them to each bootstrap it uses for xDS validation.
type RuntimeLayers struct {
	// Encoded is the encoding of the runtime layers. It is empty when the bootstrap
	// sets no runtime values, so Envoy's defaults apply.
	Encoded string
	// Bootstrap is the parsed form of Encoded.
	// +noKrtEquals derived from Encoded
	Bootstrap *envoybootstrapv3.Bootstrap `json:"-"`
}

// PodValidationInputs holds the validation inputs that a proxy reports in its node
// metadata when it connects. They describe the parts of the bootstrap the proxy
// started with that decide which xDS configuration it accepts.
type PodValidationInputs struct {
	// RuntimeLayersDigest is the hex SHA-256 of the encoded runtime layers, in the form
	// bootstrapoverlay.RuntimeLayersDigest returns. It is empty when the bootstrap
	// sets no runtime values, so Envoy's defaults apply.
	RuntimeLayersDigest string
	// Ports are the ports the bootstrap listens on.
	Ports []uint32
}

// Equals compares the runtime layers digest and the ports.
func (b *PodValidationInputs) Equals(in *PodValidationInputs) bool {
	if b == nil || in == nil {
		return b == in
	}
	return b.RuntimeLayersDigest == in.RuntimeLayersDigest && slices.Equal(b.Ports, in.Ports)
}

// Hash returns a hash of the runtime layers digest and the ports, in order. It
// returns 0 when b is nil.
func (b *PodValidationInputs) Hash() uint64 {
	if b == nil {
		return 0
	}
	h := fnv.New64a()
	h.Write([]byte(b.RuntimeLayersDigest))
	h.Write([]byte{0})
	for _, p := range b.Ports {
		h.Write(binary.BigEndian.AppendUint32(nil, p))
	}
	return h.Sum64()
}

// GetReservedPorts returns ReservedPorts, or nil when g is nil.
func (g *GatewayValidationInputs) GetReservedPorts() []uint32 {
	if g == nil {
		return nil
	}
	return g.ReservedPorts
}

// GetRuntimeLayers returns RuntimeLayers. When g is nil, it returns the zero value,
// which means Envoy's defaults.
func (g *GatewayValidationInputs) GetRuntimeLayers() RuntimeLayers {
	if g == nil {
		return RuntimeLayers{}
	}
	return g.RuntimeLayers
}

// Equals compares the encoded runtime layers and the reserved ports.
func (g *GatewayValidationInputs) Equals(in *GatewayValidationInputs) bool {
	if g == nil || in == nil {
		return g == in
	}
	return g.RuntimeLayers.Encoded == in.RuntimeLayers.Encoded && slices.Equal(g.ReservedPorts, in.ReservedPorts)
}
