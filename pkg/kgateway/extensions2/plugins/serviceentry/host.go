package serviceentry

import (
	"fmt"
	"slices"

	networking "istio.io/api/networking/v1alpha3"
	networkingclient "istio.io/client-go/pkg/apis/networking/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// seHost is one host of a ServiceEntry. kgateway builds one backend per host and port, and
// like Istio, which converts each host into its own service, every value derived for a
// backend is computed from the backend's own host, never from all of the ServiceEntry's hosts.
type seHost struct {
	se   *networkingclient.ServiceEntry
	host string
}

// aliases returns the aliases of this host's backends. The Aliaser works on the whole
// ServiceEntry, so it returns a Hostname alias for every host. Keep the Hostname aliases
// for this host, in any namespace, and every alias of another kind. Dropping the other
// hosts keeps a Hostname backendRef or policy for one host off the other hosts' backends.
func (h seHost) aliases(aliaser Aliaser) []ir.ObjectSource {
	if aliaser == nil {
		return nil
	}
	all := aliaser(h.se)
	out := make([]ir.ObjectSource, 0, len(all))
	for _, alias := range all {
		if isHostnameAlias(alias) && alias.Name != h.host {
			continue
		}
		out = append(out, alias)
	}
	return out
}

func isHostnameAlias(alias ir.ObjectSource) bool {
	return alias.Group == wellknown.HostnameGVK.Group && alias.Kind == wellknown.HostnameGVK.Kind
}

// hostWorkload is the endpoint of a DNS ServiceEntry that has no other endpoints: the
// backend's own host, resolved by Envoy.
func (h seHost) hostWorkload() selectedWorkload {
	return selectedWorkloadFromEntry(
		fmt.Sprintf("%s-hosts-%d", h.se.Name, slices.Index(h.se.Spec.GetHosts(), h.host)), // synthetic name
		h.se.Namespace, // inherit se namespace
		nil,            // no metadata labels to inherit
		nil,            // no metadata annotations to promote
		nil,            // no annotation keys to promote
		&networking.WorkloadEntry{Address: h.host},
		nil, // not in krt, don't need selectedBy
		"",  // like Istio, endpoints made from hosts get no network
	)
}
