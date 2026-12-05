package listener

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
)

// TestHTTPVirtualHostBelongsToOwningListener checks that each virtual host of a shared HTTP port
// reports to the listener that owns its hostname, in whichever order the listeners are declared.
func TestHTTPVirtualHostBelongsToOwningListener(t *testing.T) {
	type httpTestListener struct {
		name, hostname string
		routeHostnames []string
	}
	listeners := []httpTestListener{
		{name: "fallback", routeHostnames: []string{"other.org"}},
		{name: "wildcard", hostname: "*.example.com", routeHostnames: []string{"b.example.com"}},
		// A single-letter label makes the hostname as long as the wildcard that covers it.
		{name: "exact", hostname: "a.example.com", routeHostnames: []string{"a.example.com"}},
		{name: "narrow-wildcard", hostname: "*.b.example.com", routeHostnames: []string{"x.b.example.com"}},
	}
	wantListener := map[string]string{
		"other.org":       "fallback",
		"b.example.com":   "wildcard",
		"a.example.com":   "exact",
		"x.b.example.com": "narrow-wildcard",
	}

	translate := func(t *testing.T, listeners []httpTestListener) ir.HttpFilterChainIR {
		t.Helper()
		reportMap := reports.NewReportMap()
		reporter := reports.NewReporter(&reportMap)
		gw := &gwv1.Gateway{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "gw"}}
		ml := &MergedListeners{}
		for _, l := range listeners {
			listener := listenerIsolationParent(l.name, nil).gatewayListener
			if l.hostname != "" {
				listener.Hostname = listenerIsolationHostname(l.hostname)
			}
			listener.Protocol = gwv1.HTTPProtocolType
			listener.Port = 80
			listener.Parent = gw
			routes := []*query.RouteInfo{listenerIsolationRouteInfo(l.routeHostnames)}
			require.NoError(t, ml.AppendListener(listener, routes, reporter.Gateway(gw).ListenerName(l.name)), "listener %s should be appended", l.name)
		}
		translated := ml.translateListeners(nil, context.Background(), nil, reporter)
		require.Len(t, translated, 1, "listeners on one port should merge")
		require.Len(t, translated[0].HttpFilterChain, 1, "HTTP listeners of a port share one filter chain")
		return translated[0].HttpFilterChain[0]
	}

	orders := map[string][]httpTestListener{
		"as declared": listeners,
		"reversed":    {listeners[3], listeners[2], listeners[1], listeners[0]},
	}
	for name, order := range orders {
		t.Run(name, func(t *testing.T) {
			got := map[string]string{}
			for _, vhost := range translate(t, order).Vhosts {
				got[vhost.Hostname] = string(vhost.ParentRef.Name)
			}
			assert.Equal(t, wantListener, got, "listener of each virtual host")
		})
	}
}
