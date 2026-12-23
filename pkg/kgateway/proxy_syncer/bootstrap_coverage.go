package proxy_syncer

import (
	"slices"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/validate"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// bootstrapCoverage records the validation inputs that one Gateway translation was
// validated with. A proxy accepts the translation's configuration when its
// bootstrap:
//   - listens only on reserved ports, and
//   - under strict validation, has the same validation runtime.
type bootstrapCoverage struct {
	// runtime is the Gateway's encoded validation runtime. Empty means Envoy's
	// defaults. It is empty when anyRuntime is set.
	runtime string
	// anyRuntime is set when the translation did not run configuration through Envoy,
	// as under standard validation. The Gateway's validation runtime then has no
	// effect on the configuration, so a bootstrap with any validation runtime is
	// covered.
	anyRuntime bool
	// ports are the reserved ports, sorted. No Gateway listener may use them,
	// because a bootstrap listens on them. nil means the default reserved ports.
	ports []uint32
}

// newBootstrapCoverage returns the coverage of a translation that used the
// Gateway's validation inputs vb under the given validation mode. A nil vb means
// Envoy's defaults and the default reserved ports. Every Gateway without bootstrap
// overlays has a nil vb.
func newBootstrapCoverage(vb *ir.GatewayValidationInputs, mode apisettings.ValidationMode) bootstrapCoverage {
	// Only strict validation runs routes through Envoy with the Gateway's validation
	// runtime.
	out := bootstrapCoverage{anyRuntime: mode != apisettings.ValidationStrict}
	if vb == nil {
		return out
	}

	// Record the validation runtime that routes were validated with. Record the
	// ports that validate.ListenerPortForBootstrap rejects.
	if !out.anyRuntime {
		out.runtime = vb.Runtime.Encoded
	}
	out.ports = validate.ReservedPorts(vb)
	return out
}

// covers reports whether the translation was validated with b, the validation inputs
// of a pod's bootstrap. A client without a pod has a nil b, and covers returns true
// for it.
func (c bootstrapCoverage) covers(b *ir.PodValidationInputs) bool {
	// A client without a pod is not checked.
	if b == nil {
		return true
	}

	// Under strict validation, the bootstrap's validation runtime must be the one
	// the translation was validated with.
	if !c.anyRuntime && b.Runtime != c.runtime {
		return false
	}

	// Every port the bootstrap listens on must be reserved.
	reserved := c.ports
	if reserved == nil {
		reserved = validate.DefaultReservedPorts()
	}
	for _, p := range b.Ports {
		if !slices.Contains(reserved, p) {
			return false
		}
	}
	return true
}

// Equals compares the validation runtime, whether any validation runtime is
// covered, and the ports.
func (c bootstrapCoverage) Equals(in bootstrapCoverage) bool {
	return c.runtime == in.runtime && c.anyRuntime == in.anyRuntime && slices.Equal(c.ports, in.ports)
}
