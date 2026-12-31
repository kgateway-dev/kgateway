package listener

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8scert "k8s.io/client-go/util/cert"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
)

// oneSecretQueries resolves the Secret named like its Secret, and no other.
type oneSecretQueries struct {
	query.GatewayQueries
	secret ir.Secret
}

func (q oneSecretQueries) GetSecretForRef(_ krt.HandlerContext, _ context.Context, _ schema.GroupKind, _ string, ref gwv1.SecretObjectReference) (*ir.Secret, error) {
	if string(ref.Name) != q.secret.Name {
		return nil, errors.New("secret not found")
	}
	secret := q.secret
	return &secret, nil
}

// TestUnprogrammedListenerKeepsItsHostname checks that a listener without a filter chain does not hand
// its hostname to a less specific listener of the same port.
func TestUnprogrammedListenerKeepsItsHostname(t *testing.T) {
	certPEM, keyPEM, err := k8scert.GenerateSelfSignedCertKey("example.com", nil, nil)
	require.NoError(t, err)
	queries := oneSecretQueries{secret: ir.Secret{
		ObjectSource: ir.ObjectSource{Kind: "Secret", Namespace: "default", Name: "tls"},
		Data:         map[string][]byte{corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM},
	}}
	terminate := func(secret gwv1.ObjectName) *gwv1.ListenerTLSConfig {
		return &gwv1.ListenerTLSConfig{
			Mode:            new(gwv1.TLSModeTerminate),
			CertificateRefs: []gwv1.SecretObjectReference{{Name: secret}},
		}
	}
	https := func(name gwv1.SectionName, hostname string, secret gwv1.ObjectName) gwv1.Listener {
		l := gwv1.Listener{Name: name, Port: 443, Protocol: gwv1.HTTPSProtocolType, TLS: terminate(secret)}
		if hostname != "" {
			l.Hostname = new(gwv1.Hostname(hostname))
		}
		return l
	}
	// A TLS listener without routes gets no filter chain.
	tlsWithoutRoutes := func(name gwv1.SectionName, hostname string) gwv1.Listener {
		return gwv1.Listener{
			Name: name, Port: 443, Protocol: gwv1.TLSProtocolType, Hostname: new(gwv1.Hostname(hostname)),
			TLS: &gwv1.ListenerTLSConfig{Mode: new(gwv1.TLSModePassthrough)},
		}
	}

	tests := []struct {
		name      string
		listeners []gwv1.Listener
		// wantServed are the SNI matches of the HTTPS filter chains; "" matches any SNI.
		wantServed []string
		// wantRejected maps the SNI domains of the rejecting filter chains to their names.
		wantRejected map[string]string
	}{
		{
			name: "broken listener under a wildcard listener",
			listeners: []gwv1.Listener{
				https("tenants", "*.example.com", "tls"),
				https("admin", "admin.example.com", "missing"),
			},
			wantServed:   []string{"*.example.com"},
			wantRejected: map[string]string{"admin.example.com": "admin"},
		},
		{
			name: "broken wildcard listener under wider listeners",
			listeners: []gwv1.Listener{
				https("any", "", "tls"),
				https("com", "*.com", "tls"),
				https("example", "*.example.com", "missing"),
			},
			wantServed:   []string{"", "*.com"},
			wantRejected: map[string]string{"*.example.com": "example"},
		},
		{
			name: "TLS listener without routes under a wildcard listener",
			listeners: []gwv1.Listener{
				https("tenants", "*.example.com", "tls"),
				tlsWithoutRoutes("admin", "admin.example.com"),
			},
			wantServed:   []string{"*.example.com"},
			wantRejected: map[string]string{"admin.example.com": "admin"},
		},
		{
			name: "broken listener that no other listener would serve",
			listeners: []gwv1.Listener{
				https("other", "other.example.com", "tls"),
				https("sub", "*.sub.example.com", "tls"),
				https("admin", "admin.example.com", "missing"),
			},
			wantServed: []string{"other.example.com", "*.sub.example.com"},
		},
		{
			name: "broken listener without a hostname",
			listeners: []gwv1.Listener{
				https("tenants", "*.example.com", "tls"),
				https("any", "", "missing"),
			},
			wantServed: []string{"*.example.com"},
		},
		{
			name:      "broken listener alone on its port",
			listeners: []gwv1.Listener{https("admin", "admin.example.com", "missing")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "gw"},
				Spec:       gwv1.GatewaySpec{Listeners: tt.listeners},
			}
			rm := reports.NewReportMap()
			translated, _ := TranslateListeners(krt.TestingDummyContext{}, context.Background(), queries, gwToIr(gw, nil, nil),
				query.NewRoutesForGwResult(), reports.NewReporter(&rm), ListenerTranslatorConfig{})
			require.Len(t, translated, 1, "listeners on one port should merge")

			var served []string
			for _, fc := range translated[0].HttpFilterChain {
				if len(fc.Matcher.SniDomains) == 0 {
					served = append(served, "")
				}
				served = append(served, fc.Matcher.SniDomains...)
			}
			assert.ElementsMatch(t, tt.wantServed, served, "the HTTPS filter chains should match these SNI domains")

			rejected := map[string]string{}
			for _, fc := range translated[0].TcpFilterChain {
				require.Len(t, fc.Matcher.SniDomains, 1, "a rejecting filter chain should match one SNI domain")
				rejected[fc.Matcher.SniDomains[0]] = fc.FilterChainName
				assert.Nil(t, fc.TLS, "a rejecting filter chain should not terminate TLS")
				assert.Equal(t, []ir.BackendRefIR{{ClusterName: wellknown.BlackholeClusterName}}, fc.BackendRefs,
					"a rejecting filter chain should close the connection")
			}
			if tt.wantRejected == nil {
				tt.wantRejected = map[string]string{}
			}
			assert.Equal(t, tt.wantRejected, rejected, "these SNI domains should be refused")
		})
	}
}

func TestSNIServedByLessSpecificFilterChain(t *testing.T) {
	// filterChains returns the SNI domains of filter chains, "" for one that matches any SNI.
	filterChains := func(sniDomains ...[]string) map[string]struct{} {
		domains := map[string]struct{}{}
		for _, d := range sniDomains {
			if len(d) == 0 {
				domains[""] = struct{}{}
			}
			for _, domain := range d {
				domains[domain] = struct{}{}
			}
		}
		return domains
	}
	tests := []struct {
		name         string
		sniDomain    string
		filterChains map[string]struct{}
		want         bool
	}{
		{name: "no filter chains", sniDomain: "a.example.com"},
		{name: "any SNI", sniDomain: "a.example.com", filterChains: filterChains(nil), want: true},
		{name: "wildcard", sniDomain: "a.example.com", filterChains: filterChains([]string{"*.example.com"}), want: true},
		{name: "wildcard of a parent domain", sniDomain: "a.b.example.com", filterChains: filterChains([]string{"*.example.com"}), want: true},
		{name: "wider wildcard", sniDomain: "*.example.com", filterChains: filterChains([]string{"*.com"}), want: true},
		{name: "narrower wildcard", sniDomain: "*.example.com", filterChains: filterChains([]string{"*.a.example.com"})},
		{name: "wildcard does not match its apex", sniDomain: "example.com", filterChains: filterChains([]string{"*.example.com"})},
		{name: "wildcard of a domain with the same ending", sniDomain: "a.myexample.com", filterChains: filterChains([]string{"*.example.com"})},
		{name: "other domain", sniDomain: "a.example.com", filterChains: filterChains([]string{"b.example.com"})},
		{name: "same domain", sniDomain: "a.example.com", filterChains: filterChains(nil, []string{"*.example.com"}, []string{"a.example.com"})},
		{name: "same wildcard", sniDomain: "*.example.com", filterChains: filterChains(nil, []string{"*.example.com"})},
		{name: "same domain among others of a filter chain", sniDomain: "a.example.com", filterChains: filterChains([]string{"b.example.com", "a.example.com"}, nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, sniServedByLessSpecificFilterChain(tt.sniDomain, tt.filterChains))
		})
	}
}
