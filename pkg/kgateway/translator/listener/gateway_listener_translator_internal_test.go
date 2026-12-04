package listener

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/routeutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
)

func TestFilterHTTPListenerIsolationHostnames(t *testing.T) {
	tests := []struct {
		name             string
		currentHostname  *gwv1.Hostname
		siblingHostnames []*gwv1.Hostname
		inputHostnames   []string
		wantHostnames    []string
	}{
		{
			name:            "fallback listener keeps hostnames not covered by more specific listeners",
			currentHostname: nil,
			siblingHostnames: []*gwv1.Hostname{
				listenerIsolationHostname("*.example.com"),
				listenerIsolationHostname("*.foo.example.com"),
				listenerIsolationHostname("abc.foo.example.com"),
			},
			inputHostnames: []string{
				"bar.com",
				"*.example.com",
				"*.foo.example.com",
				"abc.foo.example.com",
			},
			wantHostnames: []string{"bar.com"},
		},
		{
			name:            "wildcard listener keeps its own wildcard and removes more specific hostnames",
			currentHostname: listenerIsolationHostname("*.example.com"),
			siblingHostnames: []*gwv1.Hostname{
				nil,
				listenerIsolationHostname("*.foo.example.com"),
				listenerIsolationHostname("abc.foo.example.com"),
			},
			inputHostnames: []string{
				"*.example.com",
				"*.foo.example.com",
				"abc.foo.example.com",
			},
			wantHostnames: []string{"*.example.com"},
		},
		{
			name:            "more specific wildcard keeps wildcard when exact listener covers only a subspace",
			currentHostname: listenerIsolationHostname("*.foo.example.com"),
			siblingHostnames: []*gwv1.Hostname{
				listenerIsolationHostname("abc.foo.example.com"),
			},
			inputHostnames: []string{
				"*.foo.example.com",
				"abc.foo.example.com",
			},
			wantHostnames: []string{"*.foo.example.com"},
		},
		{
			name:            "exact listener beats wildcard listener",
			currentHostname: listenerIsolationHostname("abc.foo.example.com"),
			siblingHostnames: []*gwv1.Hostname{
				listenerIsolationHostname("*.foo.example.com"),
			},
			inputHostnames: []string{"abc.foo.example.com"},
			wantHostnames:  []string{"abc.foo.example.com"},
		},
		{
			name:            "catch all route on fallback listener remains catch all",
			currentHostname: nil,
			siblingHostnames: []*gwv1.Hostname{
				listenerIsolationHostname("*.example.com"),
			},
			inputHostnames: []string{"*"},
			wantHostnames:  []string{"*"},
		},
		{
			name:            "less specific wildcard is not removed by listener that covers only a subspace",
			currentHostname: listenerIsolationHostname("*.example.com"),
			siblingHostnames: []*gwv1.Hostname{
				listenerIsolationHostname("*.foo.example.com"),
			},
			inputHostnames: []string{"*.example.com"},
			wantHostnames:  []string{"*.example.com"},
		},
		{
			name:            "exact route hostname is removed for a more specific wildcard listener",
			currentHostname: listenerIsolationHostname("*.example.com"),
			siblingHostnames: []*gwv1.Hostname{
				listenerIsolationHostname("*.foo.example.com"),
			},
			inputHostnames: []string{"abc.foo.example.com"},
			wantHostnames:  []string{},
		},
		{
			name:            "fallback wildcard route is not removed by listener that covers only a subspace",
			currentHostname: nil,
			siblingHostnames: []*gwv1.Hostname{
				listenerIsolationHostname("*.foo.example.com"),
			},
			inputHostnames: []string{"*.example.com"},
			wantHostnames:  []string{"*.example.com"},
		},
		{
			name:            "filtering can leave no hostnames",
			currentHostname: nil,
			siblingHostnames: []*gwv1.Hostname{
				listenerIsolationHostname("*.example.com"),
			},
			inputHostnames: []string{"*.example.com"},
			wantHostnames:  []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			current := listenerIsolationParent("current", tt.currentHostname)
			parents := []httpFilterChainParent{current}
			for i, hostname := range tt.siblingHostnames {
				parents = append(parents, listenerIsolationParent(fmt.Sprintf("sibling-%d", i), hostname))
			}

			got := filterHTTPListenerIsolationHostnames(current, parents, tt.inputHostnames)
			if diff := cmp.Diff(tt.wantHostnames, got); diff != "" {
				t.Fatalf("filterHTTPListenerIsolationHostnames() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestBuildRoutesPerHostWithHostnamesFilter(t *testing.T) {
	t.Run("defaults routes without hostnames to catch all", func(t *testing.T) {
		reportMap := reports.NewReportMap()
		reporter := reports.NewReporter(&reportMap)
		routesByHost := map[string]routeutils.SortableRoutes{}

		buildRoutesPerHost(
			context.Background(),
			routesByHost,
			[]*query.RouteInfo{listenerIsolationRouteInfo(nil)},
			reporter,
		)

		if _, ok := routesByHost["*"]; !ok {
			t.Fatalf("expected route without hostnames to be added to catch-all host")
		}
	})

	t.Run("does not fallback after filter removes all hostnames", func(t *testing.T) {
		reportMap := reports.NewReportMap()
		reporter := reports.NewReporter(&reportMap)
		routesByHost := map[string]routeutils.SortableRoutes{}
		var observedHostnames []string

		buildRoutesPerHostWithHostnamesFilter(
			context.Background(),
			routesByHost,
			[]*query.RouteInfo{listenerIsolationRouteInfo(nil)},
			reporter,
			func(hostnames []string) []string {
				observedHostnames = append([]string{}, hostnames...)
				return []string{}
			},
		)

		if diff := cmp.Diff([]string{"*"}, observedHostnames); diff != "" {
			t.Fatalf("hostnames passed to filter mismatch (-want +got):\n%s", diff)
		}
		if len(routesByHost) != 0 {
			t.Fatalf("expected no routes after filter removed all hostnames, got %v", routesByHost)
		}
	})
}

func listenerIsolationParent(name string, hostname *gwv1.Hostname) httpFilterChainParent {
	return httpFilterChainParent{
		gatewayListenerName: name,
		gatewayListener: ir.Listener{
			Listener: gwv1.Listener{
				Name:     gwv1.SectionName(name),
				Protocol: gwv1.HTTPProtocolType,
				Port:     80,
				Hostname: hostname,
			},
		},
	}
}

func listenerIsolationHostname(hostname string) *gwv1.Hostname {
	h := gwv1.Hostname(hostname)
	return &h
}

func listenerIsolationRouteInfo(hostnames []string) *query.RouteInfo {
	source := &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "route",
			Namespace: "default",
		},
	}
	return &query.RouteInfo{
		Object: &ir.HttpRouteIR{
			ObjectSource: ir.ObjectSource{
				Group:     gwv1.GroupVersion.Group,
				Kind:      "HTTPRoute",
				Namespace: "default",
				Name:      "route",
			},
			SourceObject: source,
			Hostnames:    hostnames,
			ParentRefs: []gwv1.ParentReference{
				{Name: "gw"},
			},
			Rules: []ir.HttpRouteRuleIR{{}},
		},
		ParentRef: gwv1.ParentReference{Name: "gw"},
	}
}

func TestBuildStatPrefix(t *testing.T) {
	gw := &gwv1.Gateway{ObjectMeta: metav1.ObjectMeta{Namespace: "infra", Name: "gw"}}
	ls := &gwv1.ListenerSet{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "shop.v2"}}
	listener := func(parent client.Object) ir.Listener {
		return ir.Listener{Listener: gwv1.Listener{Name: "web", Port: 443}, Parent: parent}
	}

	tests := []struct {
		name string
		got  string
		want string
	}{
		{"plain http", buildStatPrefix("http", 80), "http_80"},
		{"https gateway listener", buildStatPrefix("https", 443, listenerStatSegments(listener(gw))...), "https_443_web"},
		{"https listenerset listener", buildStatPrefix("https", 443, listenerStatSegments(listener(ls))...), "https_443_team-a_shop.v2_web"},
		{"https without parent", buildStatPrefix("https", 443, listenerStatSegments(listener(nil))...), "https_443_web"},
		{"tcp route", buildStatPrefix("tcp", 9000, "default", "example"), "tcp_9000_default_example"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

type tlsRouteInfoOpts struct {
	namespace string
	created   time.Time
	// hostnames are the route's own hostnames.
	hostnames []string
	// sni are the route hostnames intersected with the listener hostname.
	sni []string
	// invalid routes have no backends, so they produce no filter chain.
	invalid bool
}

func tlsRouteInfo(name string, o tlsRouteInfoOpts) *query.RouteInfo {
	ns := o.namespace
	if ns == "" {
		ns = "default"
	}
	r := &ir.TlsRouteIR{
		ObjectSource: ir.ObjectSource{
			Group:     gwv1.GroupVersion.Group,
			Kind:      "TLSRoute",
			Namespace: ns,
			Name:      name,
		},
		SourceObject: &gwv1a2.TLSRoute{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				Namespace:         ns,
				CreationTimestamp: metav1.NewTime(o.created),
			},
			Spec: gwv1a2.TLSRouteSpec{Rules: []gwv1a2.TLSRouteRule{{}}},
		},
		Hostnames: o.hostnames,
	}
	if !o.invalid {
		r.Backends = []ir.BackendRefIR{{}}
	}
	return &query.RouteInfo{
		Object:            r,
		ParentRef:         gwv1.ParentReference{Name: "gw"},
		HostnameOverrides: o.sni,
	}
}

func tcpRouteInfo(name string, created time.Time) *query.RouteInfo {
	return &query.RouteInfo{
		Object: &ir.TcpRouteIR{
			ObjectSource: ir.ObjectSource{
				Group:     gwv1.GroupVersion.Group,
				Kind:      "TCPRoute",
				Namespace: "default",
				Name:      name,
			},
			SourceObject: &gwv1a2.TCPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:              name,
					Namespace:         "default",
					CreationTimestamp: metav1.NewTime(created),
				},
				Spec: gwv1a2.TCPRouteSpec{Rules: []gwv1a2.TCPRouteRule{{}}},
			},
			Backends: []ir.BackendRefIR{{}},
		},
		ParentRef: gwv1.ParentReference{Name: "gw"},
	}
}

// byParentRefPort returns a copy of the route info attached through a parentRef by port.
func byParentRefPort(ri *query.RouteInfo) *query.RouteInfo {
	byPort := *ri
	byPort.ParentRef = gwv1.ParentReference{Name: "gw", Port: new(gwv1.PortNumber(8443))}
	return &byPort
}

// tlsListenerRoutes is a TLS listener on port 8443 and the routes attached to it.
type tlsListenerRoutes struct {
	hostname   *gwv1.Hostname
	routeInfos []*query.RouteInfo
}

type sniConflict struct {
	route   string
	message string
	partial bool
}

func TestResolvePortSNIDomains(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	tls := func(hostname *gwv1.Hostname, routeInfos ...*query.RouteInfo) tlsListenerRoutes {
		return tlsListenerRoutes{hostname: hostname, routeInfos: routeInfos}
	}
	exactListener := listenerIsolationHostname("a.example.com")
	wildcardListener := listenerIsolationHostname("*.example.com")

	tests := []struct {
		name      string
		listeners []tlsListenerRoutes
		// wantChains are the kept filter chains, as "namespace/name [SNI domains] xN"
		// where N is the number of parentRefs of the route on the chain.
		wantChains    []string
		wantConflicts []sniConflict
		// unservable are the names of the listeners whose TLS config cannot be translated.
		unservable []string
	}{
		{
			name: "partial overlap keeps the domains a route won",
			listeners: []tlsListenerRoutes{tls(nil,
				tlsRouteInfo("newer", tlsRouteInfoOpts{created: t1, hostnames: []string{"a.example.com", "b.example.com"}, sni: []string{"a.example.com", "b.example.com"}}),
				tlsRouteInfo("older", tlsRouteInfoOpts{created: t0, hostnames: []string{"b.example.com"}, sni: []string{"b.example.com"}}),
			)},
			wantChains: []string{"default/newer [a.example.com] x1", "default/older [b.example.com] x1"},
			wantConflicts: []sniConflict{{
				route:   "default/newer",
				message: "Programmed for SNI domains [a.example.com]; not programmed for SNI domains owned by other routes: b.example.com (owned by TLSRoute default/older)",
				partial: true,
			}},
		},
		{
			name: "distinct intersected domains do not conflict",
			listeners: []tlsListenerRoutes{tls(wildcardListener,
				tlsRouteInfo("wildcard", tlsRouteInfoOpts{created: t0, hostnames: []string{"*.example.com"}, sni: []string{"*.example.com"}}),
				tlsRouteInfo("exact", tlsRouteInfoOpts{created: t1, hostnames: []string{"abc.example.com"}, sni: []string{"abc.example.com"}}),
			)},
			wantChains: []string{"default/wildcard [*.example.com] x1", "default/exact [abc.example.com] x1"},
		},
		{
			name: "more specific route hostname wins over an older one",
			listeners: []tlsListenerRoutes{tls(listenerIsolationHostname("abc.example.com"),
				tlsRouteInfo("wildcard-older", tlsRouteInfoOpts{created: t0, hostnames: []string{"*.example.com"}, sni: []string{"abc.example.com"}}),
				tlsRouteInfo("exact-newer", tlsRouteInfoOpts{created: t1, hostnames: []string{"abc.example.com"}, sni: []string{"abc.example.com"}}),
			)},
			wantChains: []string{"default/exact-newer [abc.example.com] x1"},
			wantConflicts: []sniConflict{{
				route:   "default/wildcard-older",
				message: "Not programmed, all SNI domains are owned by other routes: abc.example.com (owned by TLSRoute default/exact-newer)",
			}},
		},
		{
			name: "route without hostnames loses to a newer route with hostnames",
			listeners: []tlsListenerRoutes{tls(listenerIsolationHostname("abc.example.com"),
				tlsRouteInfo("no-hostnames-older", tlsRouteInfoOpts{created: t0, sni: []string{"abc.example.com"}}),
				tlsRouteInfo("wildcard-newer", tlsRouteInfoOpts{created: t1, hostnames: []string{"*.com"}, sni: []string{"abc.example.com"}}),
			)},
			wantChains: []string{"default/wildcard-newer [abc.example.com] x1"},
			wantConflicts: []sniConflict{{
				route:   "default/no-hostnames-older",
				message: "Not programmed, all SNI domains are owned by other routes: abc.example.com (owned by TLSRoute default/wildcard-newer)",
			}},
		},
		{
			name: "catch-all routes conflict only with each other",
			listeners: []tlsListenerRoutes{tls(nil,
				tlsRouteInfo("catch-all-newer", tlsRouteInfoOpts{created: t1}),
				tlsRouteInfo("catch-all-older", tlsRouteInfoOpts{created: t0}),
				tlsRouteInfo("exact", tlsRouteInfoOpts{created: t1, hostnames: []string{"abc.example.com"}, sni: []string{"abc.example.com"}}),
			)},
			wantChains: []string{"default/catch-all-older [] x1", "default/exact [abc.example.com] x1"},
			wantConflicts: []sniConflict{{
				route:   "default/catch-all-newer",
				message: "Not programmed, all SNI domains are owned by other routes: any SNI (owned by TLSRoute default/catch-all-older)",
			}},
		},
		{
			name: "invalid route does not take domains from a valid route",
			listeners: []tlsListenerRoutes{tls(listenerIsolationHostname("abc.example.com"),
				tlsRouteInfo("invalid-exact-older", tlsRouteInfoOpts{created: t0, hostnames: []string{"abc.example.com"}, sni: []string{"abc.example.com"}, invalid: true}),
				tlsRouteInfo("valid-wildcard-newer", tlsRouteInfoOpts{created: t1, hostnames: []string{"*.example.com"}, sni: []string{"abc.example.com"}}),
			)},
			wantChains: []string{"default/invalid-exact-older [abc.example.com] x1", "default/valid-wildcard-newer [abc.example.com] x1"},
		},
		{
			name: "equal hostnames fall back to the oldest route",
			listeners: []tlsListenerRoutes{tls(nil,
				tlsRouteInfo("a-newer", tlsRouteInfoOpts{created: t1, hostnames: []string{"abc.example.com"}, sni: []string{"abc.example.com"}}),
				tlsRouteInfo("z-older", tlsRouteInfoOpts{created: t0, hostnames: []string{"abc.example.com"}, sni: []string{"abc.example.com"}}),
			)},
			wantChains: []string{"default/z-older [abc.example.com] x1"},
			wantConflicts: []sniConflict{{
				route:   "default/a-newer",
				message: "Not programmed, all SNI domains are owned by other routes: abc.example.com (owned by TLSRoute default/z-older)",
			}},
		},
		{
			name: "equal hostnames and timestamps fall back to namespace/name",
			listeners: []tlsListenerRoutes{tls(nil,
				tlsRouteInfo("route", tlsRouteInfoOpts{namespace: "b", created: t0, hostnames: []string{"abc.example.com"}, sni: []string{"abc.example.com"}}),
				tlsRouteInfo("route", tlsRouteInfoOpts{namespace: "a", created: t0, hostnames: []string{"abc.example.com"}, sni: []string{"abc.example.com"}}),
			)},
			wantChains: []string{"a/route [abc.example.com] x1"},
			wantConflicts: []sniConflict{{
				route:   "b/route",
				message: "Not programmed, all SNI domains are owned by other routes: abc.example.com (owned by TLSRoute a/route)",
			}},
		},
		{
			name: "same route through two parentRefs shares one filter chain",
			listeners: func() []tlsListenerRoutes {
				route := tlsRouteInfo("route", tlsRouteInfoOpts{created: t1, hostnames: []string{"abc.example.com"}, sni: []string{"abc.example.com"}})
				return []tlsListenerRoutes{tls(listenerIsolationHostname("abc.example.com"),
					route,
					byParentRefPort(route),
					tlsRouteInfo("other-older", tlsRouteInfoOpts{created: t0, hostnames: []string{"*.example.com"}, sni: []string{"abc.example.com"}}),
				)}
			}(),
			wantChains: []string{"default/route [abc.example.com] x2"},
			wantConflicts: []sniConflict{{
				route:   "default/other-older",
				message: "Not programmed, all SNI domains are owned by other routes: abc.example.com (owned by TLSRoute default/route)",
			}},
		},
		{
			name: "a losing route through two parentRefs loses on both",
			listeners: func() []tlsListenerRoutes {
				route := tlsRouteInfo("wildcard-older", tlsRouteInfoOpts{created: t0, hostnames: []string{"*.example.com"}, sni: []string{"abc.example.com"}})
				return []tlsListenerRoutes{tls(listenerIsolationHostname("abc.example.com"),
					route,
					byParentRefPort(route),
					tlsRouteInfo("exact-newer", tlsRouteInfoOpts{created: t1, hostnames: []string{"abc.example.com"}, sni: []string{"abc.example.com"}}),
				)}
			}(),
			wantChains: []string{"default/exact-newer [abc.example.com] x1"},
			wantConflicts: []sniConflict{
				{route: "default/wildcard-older", message: "Not programmed, all SNI domains are owned by other routes: abc.example.com (owned by TLSRoute default/exact-newer)"},
				{route: "default/wildcard-older", message: "Not programmed, all SNI domains are owned by other routes: abc.example.com (owned by TLSRoute default/exact-newer)"},
			},
		},
		{
			name: "more specific listener wins a domain shared across listeners",
			listeners: []tlsListenerRoutes{
				tls(wildcardListener, tlsRouteInfo("tls-route", tlsRouteInfoOpts{created: t0, hostnames: []string{"a.example.com", "b.example.com"}, sni: []string{"a.example.com", "b.example.com"}})),
				tls(exactListener, tcpRouteInfo("tcp-route", t1)),
			},
			wantChains: []string{"default/tls-route [b.example.com] x1", "default/tcp-route [a.example.com] x1"},
			wantConflicts: []sniConflict{{
				route:   "default/tls-route",
				message: "Programmed for SNI domains [b.example.com]; not programmed for SNI domains owned by other routes: a.example.com (owned by TCPRoute default/tcp-route)",
				partial: true,
			}},
		},
		{
			name: "a route that loses all its domains to a more specific listener is dropped, even if older",
			listeners: []tlsListenerRoutes{
				tls(wildcardListener, tlsRouteInfo("older", tlsRouteInfoOpts{created: t0, hostnames: []string{"a.example.com"}, sni: []string{"a.example.com"}})),
				tls(exactListener, tlsRouteInfo("newer", tlsRouteInfoOpts{created: t1, sni: []string{"a.example.com"}})),
			},
			wantChains: []string{"default/newer [a.example.com] x1"},
			wantConflicts: []sniConflict{{
				route:   "default/older",
				message: "Not programmed, all SNI domains are owned by other routes: a.example.com (owned by TLSRoute default/newer)",
			}},
		},
		{
			name: "same route on two listeners is served by the more specific one without a conflict",
			listeners: func() []tlsListenerRoutes {
				route := tlsRouteInfo("route", tlsRouteInfoOpts{created: t0, hostnames: []string{"a.example.com"}, sni: []string{"a.example.com"}})
				return []tlsListenerRoutes{tls(wildcardListener, route), tls(exactListener, byParentRefPort(route))}
			}(),
			wantChains: []string{"default/route [a.example.com] x2"},
		},
		{
			name: "a parentRef by port that loses a domain but serves another through another listener is partially conflicted",
			listeners: []tlsListenerRoutes{
				tls(wildcardListener, byParentRefPort(tlsRouteInfo("tls-route", tlsRouteInfoOpts{created: t0, hostnames: []string{"a.example.com", "d.example.com"}, sni: []string{"a.example.com", "d.example.com"}}))),
				tls(exactListener, byParentRefPort(tcpRouteInfo("tcp-route", t1))),
				tls(listenerIsolationHostname("d.example.com"), byParentRefPort(tlsRouteInfo("tls-route", tlsRouteInfoOpts{created: t0, hostnames: []string{"a.example.com", "d.example.com"}, sni: []string{"d.example.com"}}))),
			},
			wantChains: []string{"default/tcp-route [a.example.com] x1", "default/tls-route [d.example.com] x2"},
			wantConflicts: []sniConflict{{
				route:   "default/tls-route",
				message: "Programmed for SNI domains [d.example.com]; not programmed for SNI domains owned by other routes: a.example.com (owned by TCPRoute default/tcp-route)",
				partial: true,
			}},
		},
		{
			name: "a parentRef by port that loses domains on several listeners reports them all",
			listeners: []tlsListenerRoutes{
				tls(wildcardListener, byParentRefPort(tlsRouteInfo("tls-route", tlsRouteInfoOpts{created: t0, hostnames: []string{"a.example.com", "e.other.com"}, sni: []string{"a.example.com"}}))),
				tls(nil, byParentRefPort(tlsRouteInfo("tls-route", tlsRouteInfoOpts{created: t0, hostnames: []string{"a.example.com", "e.other.com"}, sni: []string{"a.example.com", "e.other.com"}}))),
				tls(exactListener, byParentRefPort(tcpRouteInfo("tcp-a", t1))),
				tls(listenerIsolationHostname("e.other.com"), byParentRefPort(tcpRouteInfo("tcp-e", t1))),
			},
			wantChains: []string{"default/tcp-a [a.example.com] x1", "default/tcp-e [e.other.com] x1"},
			wantConflicts: []sniConflict{{
				route:   "default/tls-route",
				message: "Not programmed, all SNI domains are owned by other routes: a.example.com (owned by TCPRoute default/tcp-a), e.other.com (owned by TCPRoute default/tcp-e)",
			}},
		},
		{
			name: "a listener whose TLS config cannot be translated takes no domains",
			listeners: []tlsListenerRoutes{
				tls(wildcardListener, tlsRouteInfo("tls-route", tlsRouteInfoOpts{created: t1, hostnames: []string{"a.example.com", "b.example.com"}, sni: []string{"a.example.com", "b.example.com"}})),
				tls(exactListener, tcpRouteInfo("tcp-route", t0)),
			},
			unservable: []string{"tls-1"},
			wantChains: []string{"default/tls-route [a.example.com b.example.com] x1", "default/tcp-route [a.example.com] x1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ml := &MergedListeners{}
			for i, l := range tt.listeners {
				listener := ir.Listener{Listener: gwv1.Listener{
					Name: gwv1.SectionName(fmt.Sprintf("tls-%d", i)), Protocol: gwv1.TLSProtocolType, Port: 8443, Hostname: l.hostname,
				}}
				ml.AppendTlsListener(listener, l.routeInfos, nil)
			}
			require.Len(t, ml.Listeners, 1)

			canServe := func(c tcpFilterChain) bool { return !slices.Contains(tt.unservable, string(c.parents.listener.Name)) }
			kept, conflicts := resolvePortSNIDomains(ml.Listeners[0].TcpFilterChains, canServe)
			var gotChains []string
			for _, c := range kept {
				r := c.parents.programmedRoute().Object
				gotChains = append(gotChains, fmt.Sprintf("%s/%s %v x%d", r.GetNamespace(), r.GetName(), c.sniDomains, len(c.parents.routesWithHosts)))
			}
			var gotConflicts []sniConflict
			for _, c := range conflicts {
				r := c.routeInfo.Object
				gotConflicts = append(gotConflicts, sniConflict{route: r.GetNamespace() + "/" + r.GetName(), message: c.message, partial: c.partial})
			}
			assert.Equal(t, tt.wantChains, gotChains)
			assert.Equal(t, tt.wantConflicts, gotConflicts)
		})
	}
}
