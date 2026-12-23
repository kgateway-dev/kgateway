package ir

import (
	"errors"
	"slices"
	"testing"

	envoyendpointv3 "github.com/envoyproxy/go-control-plane/envoy/config/endpoint/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/test/testutils/equalstest"
)

// TestEndpointsForBackendEqualsCoversEndpoints pins why LbEps is +noKrtEquals:
// every change to the endpoint set must move epsEqualityHash or endpointCount.
func TestEndpointsForBackendEqualsCoversEndpoints(t *testing.T) {
	zoneA := PodLocality{Region: "r", Zone: "a"}
	build := func(l PodLocality, emd EndpointWithMd) EndpointsForBackend {
		e := NewEndpointsForBackend(epsBackend("svc"))
		e.Add(l, emd)
		return *e
	}
	base := build(zoneA, testEndpointWithMd(1))

	// Each case changes exactly one input to the endpoint hash, so dropping any one of them from
	// hashEndpoints fails this test.
	otherAddress := testEndpointWithMd(1)
	otherAddress.LbEndpoint = testEndpointWithMd(2).LbEndpoint
	otherLabels := testEndpointWithMd(1)
	otherLabels.EndpointMd.Labels = map[string]string{"i": "other"}
	twoEndpoints := build(zoneA, testEndpointWithMd(1))
	twoEndpoints.Add(zoneA, testEndpointWithMd(2))

	cases := map[string]EndpointsForBackend{
		"different address":         build(zoneA, otherAddress),
		"different locality":        build(PodLocality{Region: "r", Zone: "b"}, testEndpointWithMd(1)),
		"different endpoint labels": build(zoneA, otherLabels),
		"extra endpoint":            twoEndpoints,
		"no endpoints":              *NewEndpointsForBackend(epsBackend("svc")),
	}
	if !base.Equals(build(zoneA, testEndpointWithMd(1))) {
		t.Fatal("identical endpoint sets compared unequal")
	}
	for name, other := range cases {
		if base.Equals(other) {
			t.Errorf("%s: Equals returned true; LbEps changes must be observed through the equality hash", name)
		}
	}
}

func basePolicyWrapper() PolicyWrapper {
	return PolicyWrapper{
		ObjectSource: ObjectSource{Group: "example.com", Kind: "MyPolicy", Namespace: "default", Name: "p"},
		Policy:       &metav1.ObjectMeta{Name: "p", Namespace: "default", UID: "uid-1", Generation: 1},
		Errors:       []error{errors.New("base error")},
		PolicyIR:     &harnessTestPolicyIR{val: "base"},
		TargetRefs: []PolicyRef{{
			Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Name: "r", SectionName: "s",
			MatchLabels: map[string]string{"app": "a"},
		}},
		PrecedenceWeight: 1,
	}
}

func TestHarnessPolicyWrapperEquals(t *testing.T) {
	cases := []equalstest.Case[PolicyWrapper]{
		{Field: "ObjectSource", Mutate: func(p *PolicyWrapper) { p.ObjectSource = ObjectSource{Kind: "Other", Name: "other"} }},
		{Field: "Group", Mutate: func(p *PolicyWrapper) { p.Group = "other.io" }},
		{Field: "Kind", Mutate: func(p *PolicyWrapper) { p.Kind = "Other" }},
		{Field: "Namespace", Mutate: func(p *PolicyWrapper) { p.Namespace = "other" }},
		{Field: "Name", Mutate: func(p *PolicyWrapper) { p.Name = "other" }},
		{Field: "Policy", Mutate: func(p *PolicyWrapper) {
			p.Policy = &metav1.ObjectMeta{Name: "p", Namespace: "default", UID: "uid-1", Generation: 2}
		}},
		{Field: "Errors", Mutate: func(p *PolicyWrapper) { p.Errors = []error{errors.New("other error")} }},
		{Field: "PolicyIR", Mutate: func(p *PolicyWrapper) { p.PolicyIR = &harnessTestPolicyIR{val: "other"} }},
		{Field: "TargetRefs", Mutate: func(p *PolicyWrapper) { p.TargetRefs[0].MatchLabels = map[string]string{"app": "b"} }},
		{Field: "PrecedenceWeight", Mutate: func(p *PolicyWrapper) { p.PrecedenceWeight = 2 }},
	}
	equalstest.Run(t, basePolicyWrapper, func(a, b PolicyWrapper) bool { return a.Equals(b) }, cases, nil)
}

func TestPolicyRefEquals(t *testing.T) {
	base := func() PolicyRef {
		return PolicyRef{Group: "g", Kind: "k", Name: "n", SectionName: "s", MatchLabels: map[string]string{"a": "1"}}
	}
	cases := []equalstest.Case[PolicyRef]{
		{Field: "Group", Mutate: func(r *PolicyRef) { r.Group = "x" }},
		{Field: "Kind", Mutate: func(r *PolicyRef) { r.Kind = "x" }},
		{Field: "Name", Mutate: func(r *PolicyRef) { r.Name = "x" }},
		{Field: "SectionName", Mutate: func(r *PolicyRef) { r.SectionName = "x" }},
		{Field: "MatchLabels", Mutate: func(r *PolicyRef) { r.MatchLabels = map[string]string{"a": "2"} }},
	}
	equalstest.Run(t, base, PolicyRef.Equals, cases, nil)
}

func TestParentRefEquals(t *testing.T) {
	base := func() gwv1.ParentReference {
		return gwv1.ParentReference{
			Group:       new(gwv1.Group("g")),
			Kind:        new(gwv1.Kind("k")),
			Namespace:   new(gwv1.Namespace("ns")),
			Name:        "n",
			SectionName: new(gwv1.SectionName("s")),
			Port:        new(gwv1.PortNumber(80)),
		}
	}
	cases := []equalstest.Case[gwv1.ParentReference]{
		{Field: "Group", Mutate: func(r *gwv1.ParentReference) { r.Group = new(gwv1.Group("x")) }},
		{Field: "Kind", Mutate: func(r *gwv1.ParentReference) { r.Kind = nil }},
		{Field: "Namespace", Mutate: func(r *gwv1.ParentReference) { r.Namespace = new(gwv1.Namespace("x")) }},
		{Field: "Name", Mutate: func(r *gwv1.ParentReference) { r.Name = "x" }},
		{Field: "SectionName", Mutate: func(r *gwv1.ParentReference) { r.SectionName = nil }},
		{Field: "Port", Mutate: func(r *gwv1.ParentReference) { r.Port = new(gwv1.PortNumber(81)) }},
	}
	equalstest.Run(t, base, parentRefEquals, cases, nil)
}

// TestSecretEqualsObservesRotationUnderFixedGeneration covers a Secret created with
// metadata.generation set: the API server keeps that generation across updates, so
// versionEquals never reads resourceVersion and a key rotation shows only in Data.
func TestSecretEqualsObservesRotationUnderFixedGeneration(t *testing.T) {
	secret := func(resourceVersion, key string) Secret {
		obj := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: "tls", Namespace: "default", UID: "uid-1", Generation: 1, ResourceVersion: resourceVersion,
			},
			Data: map[string][]byte{corev1.TLSPrivateKeyKey: []byte(key)},
		}
		return Secret{ObjectSource: ObjectSource{Kind: "Secret", Namespace: "default", Name: "tls"}, Obj: obj, Data: obj.Data}
	}
	if secret("1", "original").Equals(secret("2", "rotated")) {
		t.Error("Equals returned true for a rotated Secret whose generation did not change")
	}
	if !secret("1", "same").Equals(secret("1", "same")) {
		t.Error("Equals returned false for identical Secrets")
	}
}

// errTestRuleResolution stands in for an error recorded during IR construction.
var errTestRuleResolution = errors.New("backend resolution failed")

// embeddedObjectSourceFields are the ObjectSource fields the harness flattens;
// each test covers the embedding as a whole via an "ObjectSource" case.
var embeddedObjectSourceFields = []string{"Group", "Kind", "Namespace", "Name"}

func baseHarnessHTTPRouteObj() *gwv1.HTTPRoute {
	return &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "my-route",
			Namespace:  "default",
			UID:        "route-uid-1",
			Generation: 1,
		},
		Spec: gwv1.HTTPRouteSpec{
			Hostnames: []gwv1.Hostname{"example.com"},
		},
	}
}

func baseHarnessHttpRouteIR() HttpRouteIR {
	return HttpRouteIR{
		ObjectSource: ObjectSource{
			Group:     gwv1.GroupVersion.Group,
			Kind:      "HTTPRoute",
			Namespace: "default",
			Name:      "my-route",
		},
		SourceObject: baseHarnessHTTPRouteObj(),
		ParentRefs:   []gwv1.ParentReference{{Name: "my-gateway"}},
		Hostnames:    []string{"example.com"},
		AttachedPolicies: AttachedPolicies{
			Policies: map[schema.GroupKind][]PolicyAtt{},
		},
		Rules: []HttpRouteRuleIR{{
			Name:             "rule-0",
			ExtensionRefs:    AttachedPolicies{Policies: map[schema.GroupKind][]PolicyAtt{}},
			AttachedPolicies: AttachedPolicies{Policies: map[schema.GroupKind][]PolicyAtt{}},
			Backends: []HttpBackendOrDelegate{{
				AttachedPolicies: AttachedPolicies{Policies: map[schema.GroupKind][]PolicyAtt{}},
				Backend:          new(baseHarnessBackendRefIR()),
			}},
		}},
		PrecedenceWeight:               0,
		DelegationInheritParentMatcher: false,
	}
}

func TestHarnessHttpRouteIREquals(t *testing.T) {
	gk := schema.GroupKind{Group: "example.com", Kind: "MyPolicy"}

	cases := []equalstest.Case[HttpRouteIR]{
		{
			Field:  "ObjectSource",
			Mutate: func(r *HttpRouteIR) { r.ObjectSource.Name = "other-route" },
		},
		{
			// SourceObject: a spec edit bumps generation, which versionEquals compares.
			Field: "SourceObject",
			Mutate: func(r *HttpRouteIR) {
				obj := baseHarnessHTTPRouteObj()
				obj.Generation = 2
				r.SourceObject = obj
			},
		},
		{
			// ParentRefs: compared field by field, not left to the source object's generation.
			Field:  "ParentRefs",
			Mutate: func(r *HttpRouteIR) { r.ParentRefs[0].SectionName = new(gwv1.SectionName("https")) },
		},
		{
			Field:  "Hostnames",
			Mutate: func(r *HttpRouteIR) { r.Hostnames = []string{"other.example.com"} },
		},
		{
			Field: "AttachedPolicies",
			Mutate: func(r *HttpRouteIR) {
				r.AttachedPolicies.Policies[gk] = []PolicyAtt{baseHarnessPolicyAtt()}
			},
		},
		{
			// Rules: resolved backends live here and are not covered by the source
			// object's generation, so rulesEqual must compare them.
			Field: "Rules",
			Mutate: func(r *HttpRouteIR) {
				r.Rules[0].Backends[0].Backend.ClusterName = "blackhole_cluster"
			},
		},
		{
			Field:  "PrecedenceWeight",
			Mutate: func(r *HttpRouteIR) { r.PrecedenceWeight = 10 },
		},
		{
			Field:  "DelegationInheritParentMatcher",
			Mutate: func(r *HttpRouteIR) { r.DelegationInheritParentMatcher = true },
		},
	}

	equalstest.Run(
		t,
		baseHarnessHttpRouteIR,
		func(a, b HttpRouteIR) bool { return a.Equals(b) },
		cases,
		embeddedObjectSourceFields,
	)
}

// TestHarnessHttpRouteIRRulesEquals covers the rest of what rulesEqual is
// responsible for: everything in a rule that is resolved from objects other
// than the route itself, and so cannot ride on the route's generation.
func TestHarnessHttpRouteIRRulesEquals(t *testing.T) {
	gk := schema.GroupKind{Group: "example.com", Kind: "MyPolicy"}

	for _, tc := range []struct {
		name   string
		mutate func(*HttpRouteIR)
	}{
		{
			name:   "rule count",
			mutate: func(r *HttpRouteIR) { r.Rules = append(r.Rules, HttpRouteRuleIR{}) },
		},
		{
			name: "rule attached policies",
			mutate: func(r *HttpRouteIR) {
				r.Rules[0].AttachedPolicies.Policies[gk] = []PolicyAtt{baseHarnessPolicyAtt()}
			},
		},
		{
			name: "rule extension refs",
			mutate: func(r *HttpRouteIR) {
				r.Rules[0].ExtensionRefs.Policies[gk] = []PolicyAtt{baseHarnessPolicyAtt()}
			},
		},
		{
			name:   "backend count",
			mutate: func(r *HttpRouteIR) { r.Rules[0].Backends = nil },
		},
		{
			name: "backend policies",
			mutate: func(r *HttpRouteIR) {
				r.Rules[0].Backends[0].AttachedPolicies.Policies[gk] = []PolicyAtt{baseHarnessPolicyAtt()}
			},
		},
		{
			name:   "rule error",
			mutate: func(r *HttpRouteIR) { r.Rules[0].Err = errTestRuleResolution },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := baseHarnessHttpRouteIR()
			mutated := baseHarnessHttpRouteIR()
			tc.mutate(&mutated)

			if orig.Equals(mutated) {
				t.Errorf("Equals returned true after changing %s; rulesEqual must detect it", tc.name)
			}
		})
	}
}

func baseHarnessTCPRouteObj() *gwv1a2.TCPRoute {
	return &gwv1a2.TCPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "my-tcp-route",
			Namespace:  "default",
			UID:        "tcp-route-uid-1",
			Generation: 1,
		},
	}
}

func baseHarnessTcpRouteIR() TcpRouteIR {
	return TcpRouteIR{
		ObjectSource: ObjectSource{
			Group:     gwv1a2.GroupVersion.Group,
			Kind:      "TCPRoute",
			Namespace: "default",
			Name:      "my-tcp-route",
		},
		SourceObject:     baseHarnessTCPRouteObj(),
		ParentRefs:       []gwv1.ParentReference{{Name: "my-gateway"}},
		AttachedPolicies: AttachedPolicies{Policies: map[schema.GroupKind][]PolicyAtt{}},
		Backends:         []BackendRefIR{baseHarnessBackendRefIR()},
	}
}

func TestHarnessTcpRouteIREquals(t *testing.T) {
	gk := schema.GroupKind{Group: "example.com", Kind: "MyPolicy"}

	cases := []equalstest.Case[TcpRouteIR]{
		{
			Field:  "ObjectSource",
			Mutate: func(r *TcpRouteIR) { r.ObjectSource.Name = "other-route" },
		},
		{
			Field: "SourceObject",
			Mutate: func(r *TcpRouteIR) {
				obj := baseHarnessTCPRouteObj()
				obj.Generation = 2
				r.SourceObject = obj
			},
		},
		{
			// ParentRefs: compared field by field, not left to the source object's generation.
			Field:  "ParentRefs",
			Mutate: func(r *TcpRouteIR) { r.ParentRefs[0].SectionName = new(gwv1.SectionName("https")) },
		},
		{
			Field: "AttachedPolicies",
			Mutate: func(r *TcpRouteIR) {
				r.AttachedPolicies.Policies[gk] = []PolicyAtt{baseHarnessPolicyAtt()}
			},
		},
		{
			Field:  "Backends",
			Mutate: func(r *TcpRouteIR) { r.Backends[0].ClusterName = "blackhole_cluster" },
		},
	}

	equalstest.Run(
		t,
		baseHarnessTcpRouteIR,
		func(a, b TcpRouteIR) bool { return a.Equals(b) },
		cases,
		embeddedObjectSourceFields,
	)
}

func baseHarnessTLSRouteObj() *gwv1a2.TLSRoute {
	return &gwv1a2.TLSRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "my-tls-route",
			Namespace:  "default",
			UID:        "tls-route-uid-1",
			Generation: 1,
		},
		Spec: gwv1a2.TLSRouteSpec{
			Hostnames: []gwv1.Hostname{"example.com"},
		},
	}
}

func baseHarnessTlsRouteIR() TlsRouteIR {
	return TlsRouteIR{
		ObjectSource: ObjectSource{
			Group:     gwv1a2.GroupVersion.Group,
			Kind:      "TLSRoute",
			Namespace: "default",
			Name:      "my-tls-route",
		},
		SourceObject:     baseHarnessTLSRouteObj(),
		ParentRefs:       []gwv1.ParentReference{{Name: "my-gateway"}},
		Hostnames:        []string{"example.com"},
		AttachedPolicies: AttachedPolicies{Policies: map[schema.GroupKind][]PolicyAtt{}},
		Backends:         []BackendRefIR{baseHarnessBackendRefIR()},
	}
}

func TestHarnessTlsRouteIREquals(t *testing.T) {
	gk := schema.GroupKind{Group: "example.com", Kind: "MyPolicy"}

	cases := []equalstest.Case[TlsRouteIR]{
		{
			Field:  "ObjectSource",
			Mutate: func(r *TlsRouteIR) { r.ObjectSource.Name = "other-route" },
		},
		{
			Field: "SourceObject",
			Mutate: func(r *TlsRouteIR) {
				obj := baseHarnessTLSRouteObj()
				obj.Generation = 2
				r.SourceObject = obj
			},
		},
		{
			// ParentRefs: compared field by field, not left to the source object's generation.
			Field:  "ParentRefs",
			Mutate: func(r *TlsRouteIR) { r.ParentRefs[0].SectionName = new(gwv1.SectionName("https")) },
		},
		{
			Field:  "Hostnames",
			Mutate: func(r *TlsRouteIR) { r.Hostnames = []string{"other.example.com"} },
		},
		{
			Field: "AttachedPolicies",
			Mutate: func(r *TlsRouteIR) {
				r.AttachedPolicies.Policies[gk] = []PolicyAtt{baseHarnessPolicyAtt()}
			},
		},
		{
			Field:  "Backends",
			Mutate: func(r *TlsRouteIR) { r.Backends[0].ClusterName = "blackhole_cluster" },
		},
	}

	equalstest.Run(
		t,
		baseHarnessTlsRouteIR,
		func(a, b TlsRouteIR) bool { return a.Equals(b) },
		cases,
		embeddedObjectSourceFields,
	)
}

// TestTypedIREqualsNilObject pins that IRs holding a typed object pointer (TCP and TLS
// routes, Gateway) compare without panicking when it is unset: a nil *TCPRoute passed as
// a metav1.Object is a non-nil interface, so versionEquals' own nil guard misses it.
func TestTypedIREqualsNilObject(t *testing.T) {
	gwUnset := baseHarnessGateway()
	gwUnset.Obj = nil
	if !gwUnset.Equals(gwUnset) {
		t.Error("Gateway with a nil Obj must equal itself")
	}
	if gwUnset.Equals(baseHarnessGateway()) || baseHarnessGateway().Equals(gwUnset) {
		t.Error("Gateway with a nil Obj must differ from one with an Obj")
	}

	tcpUnset := baseHarnessTcpRouteIR()
	tcpUnset.SourceObject = nil
	if !tcpUnset.Equals(tcpUnset) {
		t.Error("TcpRouteIR with a nil SourceObject must equal itself")
	}
	if tcpUnset.Equals(baseHarnessTcpRouteIR()) || baseHarnessTcpRouteIR().Equals(tcpUnset) {
		t.Error("TcpRouteIR with a nil SourceObject must differ from one with a SourceObject")
	}

	tlsUnset := baseHarnessTlsRouteIR()
	tlsUnset.SourceObject = nil
	if !tlsUnset.Equals(tlsUnset) {
		t.Error("TlsRouteIR with a nil SourceObject must equal itself")
	}
	if tlsUnset.Equals(baseHarnessTlsRouteIR()) || baseHarnessTlsRouteIR().Equals(tlsUnset) {
		t.Error("TlsRouteIR with a nil SourceObject must differ from one with a SourceObject")
	}
}

func baseHarnessSecretObj() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "my-secret",
			Namespace:       "default",
			UID:             "secret-uid-1",
			ResourceVersion: "1",
		},
		Data: map[string][]byte{"tls.key": []byte("original")},
	}
}

func baseHarnessSecret() Secret {
	obj := baseHarnessSecretObj()
	return Secret{
		ObjectSource: ObjectSource{
			Kind:      "Secret",
			Namespace: "default",
			Name:      "my-secret",
		},
		Obj:  obj,
		Data: obj.Data,
	}
}

func TestHarnessSecretEquals(t *testing.T) {
	cases := []equalstest.Case[Secret]{
		{
			Field:  "ObjectSource",
			Mutate: func(s *Secret) { s.ObjectSource.Name = "other-secret" },
		},
		{
			Field: "Obj",
			Mutate: func(s *Secret) {
				obj := baseHarnessSecretObj()
				obj.ResourceVersion = "2"
				s.Obj = obj
			},
		},
		{
			Field:  "Data",
			Mutate: func(s *Secret) { s.Data = map[string][]byte{"tls.key": []byte("rotated")} },
		},
	}

	equalstest.Run(
		t,
		baseHarnessSecret,
		func(a, b Secret) bool { return a.Equals(b) },
		cases,
		// TLSValidation caches a result derived from Data, which has its own case.
		append(slices.Clone(embeddedObjectSourceFields), "TLSValidation"),
	)
}

func harnessEndpoint(address string) EndpointWithMd {
	return EndpointWithMd{
		LbEndpoint: &envoyendpointv3.LbEndpoint{
			HostIdentifier: &envoyendpointv3.LbEndpoint_Endpoint{
				Endpoint: &envoyendpointv3.Endpoint{
					Hostname: address,
				},
			},
		},
		EndpointMd: EndpointMetadata{Labels: map[string]string{"pod": address}},
	}
}

func baseHarnessEndpointsForBackend() EndpointsForBackend {
	eps := NewEndpointsForBackend(backendWithLabelsForHashTest(map[string]string{
		"app":     "my-app",
		"version": "v1",
		"tier":    "backend",
	}))
	eps.Add(PodLocality{Region: "us-east-1", Zone: "us-east-1a"}, harnessEndpoint("10.0.0.1"))
	return *eps
}

func TestHarnessEndpointsForBackendEquals(t *testing.T) {
	cases := []equalstest.Case[EndpointsForBackend]{
		{
			Field:  "ClusterName",
			Mutate: func(e *EndpointsForBackend) { e.ClusterName = "other_cluster" },
		},
		{
			Field:  "UpstreamResourceName",
			Mutate: func(e *EndpointsForBackend) { e.UpstreamResourceName = "other-upstream" },
		},
		{
			Field:  "Port",
			Mutate: func(e *EndpointsForBackend) { e.Port = 9090 },
		},
		{
			Field:  "Hostname",
			Mutate: func(e *EndpointsForBackend) { e.Hostname = "other.svc.cluster.local" },
		},
		{
			Field:  "TrafficDistribution",
			Mutate: func(e *EndpointsForBackend) { e.TrafficDistribution = wellknown.TrafficDistributionPreferSameZone },
		},
		{
			Field:  "LbEpsEqualityHash",
			Mutate: func(e *EndpointsForBackend) { e.LbEpsEqualityHash++ },
		},
		{
			// LbEps is +noKrtEquals: Add() maintains epsEqualityHash, which is compared.
			Field: "LbEps",
			Mutate: func(e *EndpointsForBackend) {
				e.Add(PodLocality{Region: "us-east-1", Zone: "us-east-1b"}, harnessEndpoint("10.0.0.2"))
			},
		},
		// The unexported summaries are what the BackendLabels and LbEps exemptions
		// rely on, so each must be compared on its own.
		{
			Field:  "upstreamHash",
			Mutate: func(e *EndpointsForBackend) { e.upstreamHash++ },
		},
		{
			Field:  "epsEqualityHash",
			Mutate: func(e *EndpointsForBackend) { e.epsEqualityHash++ },
		},
		{
			Field:  "endpointCount",
			Mutate: func(e *EndpointsForBackend) { e.endpointCount++ },
		},
		{
			Field:  "foldedVersionHash",
			Mutate: func(e *EndpointsForBackend) { e.foldedVersionHash++ },
		},
		{
			Field:  "hasFoldedVersionHash",
			Mutate: func(e *EndpointsForBackend) { e.hasFoldedVersionHash = !e.hasFoldedVersionHash },
		},
	}

	equalstest.Run(
		t,
		baseHarnessEndpointsForBackend,
		func(a, b EndpointsForBackend) bool { return a.Equals(b) },
		cases,
		[]string{
			// Folded into upstreamHash by NewEndpointsForBackend; see
			// TestEndpointsForBackendEqualityHashCoversLabels.
			"BackendLabels",
			// Folded into LbEpsEqualityHash by newFinalBackendEndpoints; see
			// TestFinalBackendEndpointsEqualsObservesPolicyChange in proxy_syncer.
			"AttachedPolicies",
		},
		equalstest.IncludeUnexported(),
	)
}

// TestEndpointsForBackendEmptyCopyEquality documents that EmptyCopy drops the
// endpoints (and so must not compare equal to a populated set) while preserving
// the backend identity hash.
func TestEndpointsForBackendEmptyCopyEquality(t *testing.T) {
	populated := baseHarnessEndpointsForBackend()

	empty := populated.EmptyCopy()
	if populated.Equals(empty) {
		t.Error("Equals returned true comparing a populated EndpointsForBackend to its EmptyCopy")
	}

	// Two EmptyCopies of the same backend must still be equal.
	if !empty.Equals(populated.EmptyCopy()) {
		t.Error("two EmptyCopy results for the same backend compared unequal")
	}
}
