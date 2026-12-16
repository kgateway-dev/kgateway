package listener

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/annotations"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
)

// TestHTTPSListenerMisdirectedRequests runs the cases of the Gateway API conformance test
// HTTPRouteHTTPSListenerDetectMisdirectedRequests against the translated listener. The cases where a
// listener receives a request for an authority outside its own hostname get 404 rather than the 421
// the conformance test expects, which is why GatewayHTTPSListenerDetectMisdirectedRequests is exempted
// in pkg/deployer/gatewayclass.go.
func TestHTTPSListenerMisdirectedRequests(t *testing.T) {
	listener := translateSNIPort(t,
		httpsTestListener("https", "", "example.org"),
		httpsTestListener("https-with-hostname", "second-example.org", "second-example.org"),
		httpsTestListener("https-with-wildcard-hostname", "*.wildcard.org", "*.wildcard.org"),
		httpsTestListener("https-with-hostname-matching-wildcard", "fourth-example.wildcard.org", "fourth-example.wildcard.org"),
	)

	// The conformance test expects 421 for the cases marked "outside the listener hostname".
	tests := []struct {
		sni, authority string
		want           string
	}{
		{"example.org", "example.org", "https"},
		{"example.org", "second-example.org", "421"},
		{"example.org", "unknown-example.org", "404"},

		{"second-example.org", "second-example.org", "https-with-hostname"},
		{"second-example.org", "example.org", "404"},         // outside the listener hostname
		{"second-example.org", "unknown-example.org", "404"}, // outside the listener hostname

		{"third-example.wildcard.org", "third-example.wildcard.org", "https-with-wildcard-hostname"},
		{"third-example.wildcard.org", "fith-example.wildcard.org", "https-with-wildcard-hostname"},
		{"third-example.wildcard.org", "fourth-example.wildcard.org", "421"},
		{"third-example.wildcard.org", "second-example.org", "404"},  // outside the listener hostname
		{"third-example.wildcard.org", "unknown-example.org", "404"}, // outside the listener hostname

		{"fourth-example.wildcard.org", "fourth-example.wildcard.org", "https-with-hostname-matching-wildcard"},
		{"fourth-example.wildcard.org", "fith-example.wildcard.org", "404"}, // outside the listener hostname

		{"unknown-example.org", "example.org", "https"},
		{"unknown-example.org", "unknown-example.org", "404"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, envoyResponse(listener, tt.sni, tt.authority), "SNI %s, authority %s", tt.sni, tt.authority)
	}
	assertListenerIsolation(t, listener, "example.org", "second-example.org", "third-example.wildcard.org",
		"fourth-example.wildcard.org", "fith-example.wildcard.org", "unknown-example.org")
}

func TestHTTPSListenerIsolation(t *testing.T) {
	invalidTLS := &gwv1.ListenerTLSConfig{
		Mode:    new(gwv1.TLSModeTerminate),
		Options: map[gwv1.AnnotationKey]gwv1.AnnotationValue{annotations.MinTLSVersion: "invalid"},
	}
	broken := httpsTestListener("broken", "broken.example.com", "broken.example.com")
	broken.tls = invalidTLS

	listener := translateSNIPort(t,
		httpsTestListener("wildcard", "*.example.com",
			"*.example.com", "site.example.com", "admin.example.com", "abc.foo.example.com", "broken.example.com",
			"tls.example.com", "*.partial.example.com", "web.partial.example.com", "tcp.partial.example.com"),
		httpsTestListener("admin", "admin.example.com", "admin.example.com"),
		httpsTestListener("foo", "*.foo.example.com"),
		broken,
		tlsTestListener("tls", "tls.example.com"),
		tlsTestListener("partial", "*.partial.example.com", "tcp.partial.example.com", "*.ingress.partial.example.com"),
		httpsTestListener("other", "other.com", "other.com"),
	)
	const partialRoute = "tls:listener~443-default.partial-rule-0"

	tests := []struct {
		name           string
		sni, authority string
		want           string
	}{
		{"wildcard listener serves its routes", "site.example.com", "site.example.com", "wildcard"},
		{"wildcard listener serves its wildcard route", "x.example.com", "x.example.com", "wildcard"},
		{"exact listener serves its hostname", "admin.example.com", "admin.example.com", "admin"},
		{"exact listener hostname on a wildcard connection", "site.example.com", "admin.example.com", "421"},
		{"wildcard hostname on an exact listener connection", "admin.example.com", "site.example.com", "404"},
		{"more specific wildcard listener without routes", "abc.foo.example.com", "abc.foo.example.com", "404"},
		{"more specific wildcard listener hostname on a wildcard connection", "site.example.com", "abc.foo.example.com", "421"},
		{"wildcard hostname on a more specific wildcard listener connection", "abc.foo.example.com", "site.example.com", "404"},
		{"unprogrammed HTTPS listener", "broken.example.com", "broken.example.com", "closed"},
		{"unprogrammed HTTPS listener hostname on a wildcard connection", "site.example.com", "broken.example.com", "421"},
		{"TLS listener without routes", "tls.example.com", "tls.example.com", "closed"},
		{"TLS listener without routes hostname on a wildcard connection", "site.example.com", "tls.example.com", "421"},
		{"TLSRoute hostname", "tcp.partial.example.com", "tcp.partial.example.com", partialRoute},
		{"TLSRoute wildcard hostname", "a.ingress.partial.example.com", "a.ingress.partial.example.com", partialRoute},
		{"TLSRoute hostname on a wildcard connection", "site.example.com", "tcp.partial.example.com", "421"},
		{"TLS listener hostname that its TLSRoutes leave out", "web.partial.example.com", "web.partial.example.com", "closed"},
		{"TLS listener hostname that its TLSRoutes leave out on a wildcard connection", "site.example.com", "web.partial.example.com", "421"},
		{"disjoint listener", "other.com", "other.com", "other"},
		{"disjoint listener hostname on a wildcard connection", "site.example.com", "other.com", "404"},
		{"no listener", "unknown.net", "unknown.net", "closed"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, envoyResponse(listener, tt.sni, tt.authority), tt.name)
	}

	rejected := map[string]string{}
	for _, fc := range listener.TcpFilterChain {
		if isRejectFilterChain(fc) {
			rejected[fc.FilterChainName] = strings.Join(fc.Matcher.SniDomains, ",")
		}
	}
	assert.Equal(t, map[string]string{
		"broken":  "broken.example.com",
		"tls":     "tls.example.com",
		"partial": "*.partial.example.com",
	}, rejected, "the hostnames of listeners without a filter chain of their own should be refused")

	assertListenerIsolation(t, listener, "site.example.com", "x.example.com", "admin.example.com", "abc.foo.example.com",
		"broken.example.com", "tls.example.com", "tcp.partial.example.com", "a.ingress.partial.example.com",
		"web.partial.example.com", "other.com", "unknown.net")
}

// TestTLSRouteUnderHTTPSListeners checks that a TLSRoute of a less specific TLS listener does not take
// the SNI domain of an HTTPS listener of the port: Envoy rejects the whole listener when two filter
// chains share one.
func TestTLSRouteUnderHTTPSListeners(t *testing.T) {
	listener := translateSNIPort(t,
		httpsTestListener("admin", "admin.example.com", "admin.example.com"),
		tlsTestListener("wildcard", "*.example.com", "admin.example.com", "db.example.com"),
		httpsTestListener("other", "*.other.com", "*.other.com"),
		tlsTestListener("any", "", "a.other.com", "*.other.com", "c.net"),
	)
	tests := []struct {
		name           string
		sni, authority string
		want           string
	}{
		{"HTTPS listener keeps its hostname", "admin.example.com", "admin.example.com", "admin"},
		{"TLSRoute keeps the domains no other listener owns", "db.example.com", "db.example.com", "tls:listener~443-default.wildcard-rule-0"},
		{"TLS listener hostname that its TLSRoute leaves out", "x.example.com", "x.example.com", "closed"},
		{"HTTPS wildcard listener keeps its hostname", "a.other.com", "a.other.com", "other"},
		{"TLSRoute of a listener without hostname keeps the other domains", "c.net", "c.net", "tls:listener~443-default.any-rule-0"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, envoyResponse(listener, tt.sni, tt.authority), tt.name)
	}
	assertListenerIsolation(t, listener, "admin.example.com", "db.example.com", "x.example.com", "a.other.com", "c.net")
}

// TestTLSRouteWithRepeatedHostname checks the filter chain of a TLSRoute that lists a hostname twice,
// on a listener without a hostname. translateSNIPort fails if a filter chain matches an SNI domain
// twice, which makes Envoy reject the listener.
func TestTLSRouteWithRepeatedHostname(t *testing.T) {
	listener := translateSNIPort(t, tlsTestListener("any", "", "pay.example.com", "pay.example.com", "other.example.com"))
	require.Len(t, listener.TcpFilterChain, 1, "the route has one filter chain")
	assert.Equal(t, []string{"pay.example.com", "other.example.com"}, listener.TcpFilterChain[0].Matcher.SniDomains)
}

func TestHTTPSListenerIsolationWithoutOtherListeners(t *testing.T) {
	listener := translateSNIPort(t, httpsTestListener("only", "only.example.com", "only.example.com"))
	require.Len(t, listener.HttpFilterChain, 1, "the HTTPS listener should have one filter chain")
	vhosts := listener.HttpFilterChain[0].Vhosts
	require.Len(t, vhosts, 1, "a listener alone on its port should only get the virtual hosts of its routes")
	assert.False(t, vhosts[0].MisdirectedRequest, "the virtual host of a route should not be misdirected")
	assert.Empty(t, listener.TcpFilterChain, "a listener alone on its port should not refuse any hostname")
}

// sniTestListener is a Gateway listener on port 443 for translateSNIPort.
type sniTestListener struct {
	name     string
	protocol gwv1.ProtocolType
	hostname string
	tls      *gwv1.ListenerTLSConfig
	routes   []*query.RouteInfo
}

// httpsTestListener returns an HTTPS listener with one HTTPRoute for the route hostnames, if any. The
// listener has no certificate, so its filter chain has no TLS config.
func httpsTestListener(name, hostname string, routeHostnames ...string) sniTestListener {
	l := sniTestListener{name: name, protocol: gwv1.HTTPSProtocolType, hostname: hostname}
	if len(routeHostnames) > 0 {
		l.routes = []*query.RouteInfo{listenerIsolationRouteInfo(routeHostnames)}
	}
	return l
}

// tlsTestListener returns a TLS listener with one TLSRoute for the SNI domains, if any.
func tlsTestListener(name, hostname string, routeSNIDomains ...string) sniTestListener {
	l := sniTestListener{name: name, protocol: gwv1.TLSProtocolType, hostname: hostname}
	if len(routeSNIDomains) > 0 {
		l.routes = []*query.RouteInfo{tlsRouteInfo(name, tlsRouteInfoOpts{hostnames: routeSNIDomains, sni: routeSNIDomains})}
	}
	return l
}

// translateSNIPort merges the listeners into one Envoy listener and translates it.
func translateSNIPort(t *testing.T, listeners ...sniTestListener) ir.ListenerIR {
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
		listener.Protocol = l.protocol
		listener.Port = 443
		listener.Parent = gw
		listener.TLS = l.tls
		require.NoError(t, ml.AppendListener(listener, l.routes, reporter.Gateway(gw).ListenerName(l.name)), "listener %s should be appended", l.name)
	}
	translated := ml.translateListeners(nil, context.Background(), nil, reporter)
	require.Len(t, translated, 1, "listeners on one port should merge")
	assertUniqueSNIDomains(t, translated[0])
	return translated[0]
}

// assertUniqueSNIDomains checks that no two filter chains of the listener match the same SNI domain, or
// both match any SNI, which makes Envoy reject the listener.
func assertUniqueSNIDomains(t *testing.T, listener ir.ListenerIR) {
	t.Helper()
	seen := map[string]string{}
	check := func(name string, m ir.FilterChainMatch) {
		domains := m.SniDomains
		if len(domains) == 0 {
			domains = []string{""}
		}
		for _, d := range domains {
			if other, ok := seen[d]; ok {
				t.Errorf("filter chains %s and %s both match SNI %q", other, name, d)
			}
			seen[d] = name
		}
	}
	for _, fc := range listener.HttpFilterChain {
		check(fc.FilterChainName, fc.Matcher)
	}
	for _, fc := range listener.TcpFilterChain {
		check(fc.FilterChainName, fc.Matcher)
	}
}

// envoyResponse models how Envoy handles a request on the translated listener: SNI matching selects the
// filter chain, then the request authority selects the virtual host. It returns "closed" when no filter
// chain takes the connection or the chain refuses it, "tls:" and the filter chain name when a TLS listener
// takes it, "421" or "404" when no route serves the request, and otherwise the name of the filter chain
// whose routes serve it.
func envoyResponse(listener ir.ListenerIR, sni, authority string) string {
	for _, serverName := range envoyNameCandidates(sni) {
		for _, fc := range listener.TcpFilterChain {
			if !filterChainMatchesServerName(fc.Matcher, serverName) {
				continue
			}
			if isRejectFilterChain(fc) {
				return "closed"
			}
			return "tls:" + fc.FilterChainName
		}
		for _, fc := range listener.HttpFilterChain {
			if filterChainMatchesServerName(fc.Matcher, serverName) {
				return virtualHostResponse(fc, authority)
			}
		}
	}
	return "closed"
}

func virtualHostResponse(fc ir.HttpFilterChainIR, authority string) string {
	for _, domain := range envoyNameCandidates(authority) {
		if domain == "" {
			domain = "*"
		}
		for _, vhost := range fc.Vhosts {
			if vhost.Hostname != domain {
				continue
			}
			switch {
			case vhost.MisdirectedRequest:
				return "421"
			case len(vhost.Rules) == 0:
				return "404"
			default:
				return fc.FilterChainName
			}
		}
	}
	return "404"
}

// envoyNameCandidates returns the names that Envoy tries, in order, to match a server name to filter chains
// or an authority to virtual hosts: the name itself, the wildcards of its parent domains from the most
// specific one, and "" for the match without a name.
func envoyNameCandidates(name string) []string {
	candidates := []string{name}
	labels := strings.Split(name, ".")
	for i := 1; i < len(labels); i++ {
		candidates = append(candidates, "*."+strings.Join(labels[i:], "."))
	}
	return append(candidates, "")
}

func filterChainMatchesServerName(m ir.FilterChainMatch, serverName string) bool {
	if serverName == "" {
		return len(m.SniDomains) == 0
	}
	return slices.Contains(m.SniDomains, serverName)
}

func isRejectFilterChain(fc ir.TcpIR) bool {
	return len(fc.BackendRefs) == 1 && fc.BackendRefs[0].ClusterName == wellknown.BlackholeClusterName
}

// assertListenerIsolation checks, for every pair of the names as SNI and as request authority, that a
// request is only served by the filter chain that a new connection for its authority would select, and
// that a client retrying a misdirected request on a new connection is not misdirected again.
func assertListenerIsolation(t *testing.T, listener ir.ListenerIR, names ...string) {
	t.Helper()
	for _, sni := range names {
		for _, authority := range names {
			got := envoyResponse(listener, sni, authority)
			direct := envoyResponse(listener, authority, authority)
			switch {
			case got == "421":
				assert.NotEqual(t, "421", direct, "a request for %s misdirected on a connection for %s should not be misdirected again", authority, sni)
			case got == "404", got == "closed", strings.HasPrefix(got, "tls:"):
				// A TLS listener's connection carries no HTTP authority that Envoy routes on.
			default:
				assert.Equal(t, direct, got, "a request for %s on a connection for %s should be served by the filter chain that SNI matching selects for %s", authority, sni, authority)
			}
		}
	}
}
