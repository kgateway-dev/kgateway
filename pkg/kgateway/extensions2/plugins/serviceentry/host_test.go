package serviceentry

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	networkingclient "istio.io/client-go/pkg/apis/networking/v1"
	"istio.io/istio/pkg/kube/krt"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

func hostnameAlias(name, namespace string) ir.ObjectSource {
	return ir.ObjectSource{
		Group:     wellknown.HostnameGVK.Group,
		Kind:      wellknown.HostnameGVK.Kind,
		Name:      name,
		Namespace: namespace,
	}
}

// A downstream Aliaser may add Hostname aliases in other namespaces and aliases of other
// kinds. A backend keeps every alias for its own host and every non-Hostname alias.
func TestSEHostAliases(t *testing.T) {
	se := newTestServiceEntry("multi", "aaa.example.com", nil)
	se.Spec.Hosts = append(se.Spec.Hosts, "zzz.example.com")
	seAlias := ir.ObjectSource{
		Group:     wellknown.ServiceEntryGVK.Group,
		Kind:      wellknown.ServiceEntryGVK.Kind,
		Name:      "multi",
		Namespace: "peer",
	}
	aliaser := func(se *networkingclient.ServiceEntry) []ir.ObjectSource {
		out := HostnameAliaser(se)
		for _, h := range se.Spec.GetHosts() {
			out = append(out, hostnameAlias(h, "peer"))
		}
		return append(out, seAlias)
	}

	tests := []struct {
		host    string
		aliaser Aliaser
		want    []ir.ObjectSource
	}{
		{
			host:    "aaa.example.com",
			aliaser: HostnameAliaser,
			want:    []ir.ObjectSource{hostnameAlias("aaa.example.com", "")},
		},
		{
			host:    "zzz.example.com",
			aliaser: HostnameAliaser,
			want:    []ir.ObjectSource{hostnameAlias("zzz.example.com", "")},
		},
		{
			host:    "zzz.example.com",
			aliaser: aliaser,
			want: []ir.ObjectSource{
				hostnameAlias("zzz.example.com", ""),
				hostnameAlias("zzz.example.com", "peer"),
				seAlias,
			},
		},
		{
			host:    "zzz.example.com",
			aliaser: nil,
			want:    nil,
		},
	}
	for _, tt := range tests {
		got := seHost{se: se, host: tt.host}.aliases(tt.aliaser)
		assert.Equal(t, tt.want, got, "aliases for %s", tt.host)
	}
}

// A host listed twice is one service: one backend per port, with one host endpoint.
func TestBackendsCollectionDuplicateHost(t *testing.T) {
	se := newTestServiceEntry("dup", "aaa.example.com", nil)
	se.Spec.Hosts = []string{"aaa.example.com", "zzz.example.com", "aaa.example.com"}
	serviceEntries := krt.NewStaticCollection[*networkingclient.ServiceEntry](nil, []*networkingclient.ServiceEntry{se})
	backends := backendsCollections(slog.Default(), serviceEntries, nil, nil, nil, krtutil.KrtOptions{}, HostnameAliaser)
	backends.WaitUntilSynced(context.Background().Done())

	got := backends.List()
	require.Len(t, got, 2, "one backend per distinct host")

	plugin := &serviceEntryPlugin{logger: slog.Default()}
	for _, be := range got {
		assert.Equal(t, []string{be.CanonicalHostname}, endpointAddresses(plugin.buildInlineEndpoints(be, se)),
			"backend %s resolves only its own host", be.CanonicalHostname)
	}
}

// endpointAddresses lists the endpoint addresses in eps, sorted.
func endpointAddresses(eps *ir.EndpointsForBackend) []string {
	if eps == nil {
		return nil
	}
	var addrs []string
	for _, lbeps := range eps.LbEps {
		for _, ep := range lbeps {
			addrs = append(addrs, ep.GetEndpoint().GetAddress().GetSocketAddress().GetAddress())
		}
	}
	slices.Sort(addrs)
	return addrs
}
