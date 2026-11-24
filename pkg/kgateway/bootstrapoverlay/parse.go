package bootstrapoverlay

import (
	"fmt"
	"slices"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"sigs.k8s.io/yaml"

	// protojson looks up each `@type` in Go's global type registry. So every type that
	// a bootstrap or an overlay uses must be linked into the binary that parses it.
	// This import links every envoyproxy/go-control-plane type and the cncf/xds
	// TypedStruct wrappers. A type that the proxy's Envoy is not built with, such as a
	// contrib extension, still parses here. Envoy's validation rejects it.
	// TestGeneratedBootstrapParses in pkg/kgateway/deployer checks that these types
	// are linked.
	_ "github.com/kgateway-dev/kgateway/v2/pkg/utils/filter_types"
)

// outputMarshaler writes snake_case field names, matching the generated bootstrap and
// Envoy's documentation, so users can copy entries from the ConfigMap into an overlay.
var outputMarshaler = protojson.MarshalOptions{UseProtoNames: true}

// ParseBootstrap parses a complete bootstrap written as YAML or JSON.
func ParseBootstrap(data []byte) (*envoybootstrapv3.Bootstrap, error) {
	// Convert to JSON, then let protojson resolve field names and `@type`s.
	jsn, err := yaml.YAMLToJSON(data)
	if err != nil {
		return nil, err
	}
	bs := &envoybootstrapv3.Bootstrap{}
	if err := protojson.Unmarshal(jsn, bs); err != nil {
		return nil, err
	}
	return bs, nil
}

// parseOverlay parses a partial bootstrap in the JSON form that GatewayParameters
// stores. It rejects unknown fields and `@type`s that are not linked into the
// controller. So a misspelled field fails here and is not silently dropped.
func parseOverlay(raw []byte) (*envoybootstrapv3.Bootstrap, error) {
	ov := &envoybootstrapv3.Bootstrap{}
	if err := protojson.Unmarshal(raw, ov); err != nil {
		return nil, fmt.Errorf("does not parse as an Envoy Bootstrap: %w", err)
	}
	return ov, nil
}

// Marshal renders a bootstrap as YAML with sorted keys and snake_case field names.
// protojson varies its whitespace between builds on purpose. Converting to YAML
// removes that variation. So the same bootstrap gives the same bytes, and the same
// pod-template checksum, across controller versions.
func Marshal(bs *envoybootstrapv3.Bootstrap) ([]byte, error) {
	jsn, err := outputMarshaler.Marshal(bs)
	if err != nil {
		return nil, err
	}
	return yaml.JSONToYAML(jsn)
}

// ListenerPorts returns the TCP ports the bootstrap listens on, sorted and without
// duplicates. It reads the ports of:
//   - the admin address
//   - each static listener's address and additional addresses
//
// It skips these addresses:
//   - A pipe or internal address. It has no port.
//   - A UDP address. Gateway listeners and the Service's ports are TCP, and Envoy
//     can bind a TCP and a UDP socket on the same port number.
//
// It includes a listener with bind_to_port set to false, even though that listener
// opens no socket. Envoy rejects a second listener on the address of a listener that
// does not bind.
func ListenerPorts(bs *envoybootstrapv3.Bootstrap) []uint32 {
	// Collect the addresses.
	addrs := []*envoycorev3.Address{bs.GetAdmin().GetAddress()}
	for _, l := range bs.GetStaticResources().GetListeners() {
		addrs = append(addrs, l.GetAddress())
		for _, a := range l.GetAdditionalAddresses() {
			addrs = append(addrs, a.GetAddress())
		}
	}

	// Keep each TCP socket address's port.
	var ports []uint32
	for _, a := range addrs {
		sa := a.GetSocketAddress()
		if sa.GetProtocol() == envoycorev3.SocketAddress_UDP {
			continue
		}
		if port := sa.GetPortValue(); port != 0 {
			ports = append(ports, port)
		}
	}
	slices.Sort(ports)
	return slices.Compact(ports)
}
