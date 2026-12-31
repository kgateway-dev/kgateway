package ir

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
)

func TestParseAppProtocol(t *testing.T) {
	tests := []struct {
		name     string
		input    *string
		expected AppProtocol
	}{
		{
			name:     "http2",
			input:    new("http2"),
			expected: HTTP2AppProtocol,
		},
		{
			name:     "grpc",
			input:    new("grpc"),
			expected: HTTP2AppProtocol,
		},
		{
			name:     "grpc-web",
			input:    new("grpc-web"),
			expected: HTTP2AppProtocol,
		},
		{
			name:     "kubernetes.io/h2c",
			input:    new("kubernetes.io/h2c"),
			expected: HTTP2AppProtocol,
		},
		{
			name:     "kubernetes.io/ws",
			input:    new("kubernetes.io/ws"),
			expected: WebSocketAppProtocol,
		},
		{
			name:     "kubernetes.io/wss",
			input:    new("kubernetes.io/wss"),
			expected: WebSocketAppProtocol,
		},
		{
			name:     "HTTP2",
			input:    new("HTTP2"),
			expected: HTTP2AppProtocol,
		},
		{
			name:     "http",
			input:    new("http"),
			expected: HTTP1AppProtocol,
		},
		{
			name:     "HTTP",
			input:    new("HTTP"),
			expected: HTTP1AppProtocol,
		},
		{
			name:     "https is the default",
			input:    new("https"),
			expected: DefaultAppProtocol,
		},
		{
			name:     "(empty)",
			input:    nil,
			expected: DefaultAppProtocol,
		},
		{
			name:     "unknown",
			input:    new("unknown"),
			expected: DefaultAppProtocol,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := assert.New(t)
			actual := ParseAppProtocol(tt.input)
			a.Equal(tt.expected, actual)
		})
	}
}

func createTestBackendObjectIR(trafficDist wellknown.TrafficDistribution) BackendObjectIR {
	backend := NewBackendObjectIR(ObjectSource{
		Namespace: "default",
		Name:      "test-service",
		Group:     "",
		Kind:      "Service",
	}, 8080, "", "")
	backend.Obj = &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "test-service",
			Namespace:       "default",
			UID:             "test-uid",
			ResourceVersion: "1",
			Generation:      1,
		},
	}
	backend.TrafficDistribution = trafficDist
	return backend
}

func TestBackendObjectIREquals(t *testing.T) {
	tests := []struct {
		name     string
		backend1 func() BackendObjectIR
		backend2 func() BackendObjectIR
		want     bool
	}{
		{
			name:     "same backend objects should be equal",
			backend1: func() BackendObjectIR { return createTestBackendObjectIR(wellknown.TrafficDistributionAny) },
			backend2: func() BackendObjectIR { return createTestBackendObjectIR(wellknown.TrafficDistributionAny) },
			want:     true,
		},
		{
			name:     "backends with different traffic distribution should not be equal",
			backend1: func() BackendObjectIR { return createTestBackendObjectIR(wellknown.TrafficDistributionAny) },
			backend2: func() BackendObjectIR { return createTestBackendObjectIR(wellknown.TrafficDistributionPreferSameZone) },
			want:     false,
		},
		{
			name:     "backends with different traffic distribution PreferSameZone vs PreferNetwork should not be equal",
			backend1: func() BackendObjectIR { return createTestBackendObjectIR(wellknown.TrafficDistributionPreferSameZone) },
			backend2: func() BackendObjectIR { return createTestBackendObjectIR(wellknown.TrafficDistributionPreferNetwork) },
			want:     false,
		},
		{
			name:     "backends with different traffic distribution PreferSameNode vs PreferNetwork should not be equal",
			backend1: func() BackendObjectIR { return createTestBackendObjectIR(wellknown.TrafficDistributionPreferSameNode) },
			backend2: func() BackendObjectIR { return createTestBackendObjectIR(wellknown.TrafficDistributionPreferNetwork) },
			want:     false,
		},
		{
			name:     "backends with same PreferNetwork traffic distribution should be equal",
			backend1: func() BackendObjectIR { return createTestBackendObjectIR(wellknown.TrafficDistributionPreferNetwork) },
			backend2: func() BackendObjectIR { return createTestBackendObjectIR(wellknown.TrafficDistributionPreferNetwork) },
			want:     true,
		},
		{
			name: "backends with different gateway backend client certificates should not be equal",
			backend1: func() BackendObjectIR {
				backend := createTestBackendObjectIR(wellknown.TrafficDistributionAny)
				backend.GatewayBackendClientCertificate = &GatewayBackendClientCertificateIR{
					Certificate: TLSCertificate{
						CertChain:  []byte("cert-a"),
						PrivateKey: []byte("key-a"),
					},
				}
				return backend
			},
			backend2: func() BackendObjectIR {
				backend := createTestBackendObjectIR(wellknown.TrafficDistributionAny)
				backend.GatewayBackendClientCertificate = &GatewayBackendClientCertificateIR{
					Certificate: TLSCertificate{
						CertChain:  []byte("cert-b"),
						PrivateKey: []byte("key-b"),
					},
				}
				return backend
			},
			want: false,
		},
		{
			name: "backends with different supported route kinds should not be equal",
			backend1: func() BackendObjectIR {
				backend := createTestBackendObjectIR(wellknown.TrafficDistributionAny)
				backend.SupportedRouteKinds = HTTPRouteKinds
				return backend
			},
			backend2: func() BackendObjectIR {
				return createTestBackendObjectIR(wellknown.TrafficDistributionAny)
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := assert.New(t)
			backend1 := tt.backend1()
			backend2 := tt.backend2()

			// Test forward equality
			result := backend1.Equals(&backend2)
			a.Equal(tt.want, result, "BackendObjectIR.Equals() result mismatch")

			// Test symmetry: a.Equals(b) should equal b.Equals(a)
			reverseResult := backend2.Equals(&backend1)
			a.Equal(result, reverseResult, "symmetry check failed: a.Equals(b) != b.Equals(a)")

			// Test reflexivity: x.Equals(x) should always be true
			a.True(backend1.Equals(&backend1), "reflexivity check failed for backend1")
			a.True(backend2.Equals(&backend2), "reflexivity check failed for backend2")
		})
	}
}

func TestBackendObjectIRClusterName(t *testing.T) {
	base := createTestBackendObjectIR(wellknown.TrafficDistributionAny)

	t.Run("keeps the same name when BackendTLSPolicy is attached", func(t *testing.T) {
		withPolicy := base
		withPolicy.AttachedPolicies = AttachedPolicies{
			Policies: map[schema.GroupKind][]PolicyAtt{
				wellknown.BackendTLSPolicyGVK.GroupKind(): {{
					GroupKind: wellknown.BackendTLSPolicyGVK.GroupKind(),
					PolicyRef: &AttachedPolicyRef{
						Group:     wellknown.BackendTLSPolicyGVK.Group,
						Kind:      wellknown.BackendTLSPolicyGVK.Kind,
						Namespace: "default",
						Name:      "backend-tls",
					},
				}},
			},
		}

		assert.Equal(t, base.ClusterName(), withPolicy.ClusterName())
	})
}

func TestBackendObjectIRConstructsClusterNameWithPrefix(t *testing.T) {
	backend := NewBackendObjectIR(ObjectSource{
		Namespace: "default",
		Name:      "test-service",
		Kind:      "Service",
	}, 8080, "", "kube")

	assert.Equal(t, "kube_default_test-service_8080", backend.ClusterName())
}

func TestBackendObjectIRNormalizesEmptyPrefix(t *testing.T) {
	backend := NewBackendObjectIR(ObjectSource{
		Namespace: "default",
		Name:      "test-service",
		Kind:      "Service",
	}, 8080, "", "")

	assert.Equal(t, "service", backend.gvPrefix)
	assert.Equal(t, "service_default_test-service_8080", backend.ClusterName())
}

func TestBackendObjectIRCloneRecomputesClusterName(t *testing.T) {
	backend := NewBackendObjectIR(ObjectSource{
		Namespace: "ns",
		Name:      "svc",
		Kind:      "Service",
	}, 80, "", "kube")

	original := backend.ClusterName()
	clone := backend.CloneForGatewayBackendClientCertificate(
		ObjectSource{Group: "gateway.networking.k8s.io", Kind: "Gateway", Namespace: "gwns", Name: "gw"},
		&GatewayBackendClientCertificateIR{},
	)

	assert.NotEqual(t, original, clone.ClusterName(), "clone should have a distinct cluster name after ExtraKey change")
	assert.Contains(t, clone.ClusterName(), "gw_backend_client_cert_gwns_gw")
}

func TestGatewayBackendClientCertificateIRMarshalJSONRedactsCertificate(t *testing.T) {
	clientCertificate := GatewayBackendClientCertificateIR{
		Certificate: TLSCertificate{
			CertChain:  []byte("gateway-cert"),
			PrivateKey: []byte("gateway-key"),
		},
	}

	marshaled, err := json.Marshal(clientCertificate)
	require.NoError(t, err)

	assert.JSONEq(t, `{"certificate":"[REDACTED]"}`, string(marshaled))
	assert.NotContains(t, string(marshaled), "gateway-cert")
	assert.NotContains(t, string(marshaled), "gateway-key")
}

func TestBackendObjectIRSupportsRouteKind(t *testing.T) {
	base := createTestBackendObjectIR(wellknown.TrafficDistributionAny)
	tcp := wellknown.TCPRouteGVK.GroupKind()
	http := wellknown.HTTPRouteGVK.GroupKind()
	grpc := wellknown.GRPCRouteGVK.GroupKind()

	t.Run("no declaration supports every route kind", func(t *testing.T) {
		assert.True(t, base.SupportsRouteKind(tcp))
		assert.True(t, base.SupportsRouteKind(http))
	})

	t.Run("an HTTP-only backend rejects TCPRoute but not GRPCRoute", func(t *testing.T) {
		httpOnly := base
		httpOnly.SupportedRouteKinds = HTTPRouteKinds
		assert.False(t, httpOnly.SupportsRouteKind(tcp))
		assert.True(t, httpOnly.SupportsRouteKind(http))
		assert.True(t, httpOnly.SupportsRouteKind(grpc))
	})

	t.Run("the per-gateway client certificate clone keeps the declaration", func(t *testing.T) {
		httpOnly := base
		httpOnly.SupportedRouteKinds = HTTPRouteKinds
		clone := httpOnly.CloneForGatewayBackendClientCertificate(ObjectSource{Namespace: "default", Name: "gw"}, nil)
		assert.False(t, clone.SupportsRouteKind(tcp))
	})
}

// serviceBackedIR is a Service-backed IR: generation-less, so Equals falls back
// to comparing resourceVersion.
func serviceBackedIR(rv string, labels map[string]string, generation int64) BackendObjectIR {
	b := NewBackendObjectIR(ObjectSource{Group: "", Kind: "Service", Namespace: "ns", Name: "svc"}, 80, "", "")
	b.Obj = &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Namespace: "ns", Name: "svc", UID: "svc-uid", ResourceVersion: rv, Labels: labels, Generation: generation,
	}}
	return b
}

// addressesIR is a minimal plugin-owned ObjIr, standing in for the projections
// the kubernetes and serviceentry plugins attach.
type addressesIR struct{ addrs []string }

func (a *addressesIR) Equals(in any) bool {
	other, ok := in.(*addressesIR)
	return ok && slices.Equal(a.addrs, other.addrs)
}

// TestBackendObjectIREqualsIsSymmetricOnObjIr pins that Equals gives the same
// answer whichever side carries plugin state. Guarding only on the receiver's
// ObjIr made Equals(withIR, withoutIR) false but Equals(withoutIR, withIR)
// true. KRT compares the stored row against the new one, so which side is the
// receiver depends on event order, and an asymmetric Equals lets the same
// change be stored on one path and dropped as "unchanged" on another.
func TestBackendObjectIREqualsIsSymmetricOnObjIr(t *testing.T) {
	without := serviceBackedIR("1", nil, 0)
	with := serviceBackedIR("1", nil, 0)
	with.ObjIr = &addressesIR{addrs: []string{"10.0.0.1"}}

	assert.False(t, with.Equals(&without), "an IR with plugin state is not equal to one without")
	assert.False(t, without.Equals(&with), "and the answer must not depend on which side is the receiver")

	same := serviceBackedIR("1", nil, 0)
	same.ObjIr = &addressesIR{addrs: []string{"10.0.0.1"}}
	assert.True(t, with.Equals(&same), "equal plugin state on both sides compares equal")
	assert.True(t, same.Equals(&with))

	moved := serviceBackedIR("1", nil, 0)
	moved.ObjIr = &addressesIR{addrs: []string{"10.0.0.1", "2001:2::1"}}
	assert.False(t, with.Equals(&moved), "a change inside the plugin state is a change")
	assert.False(t, moved.Equals(&with))
}

// TestEqualsIgnoresGenerationOfSecretsAndServices pins that a Secret or Service created with a
// non-zero metadata.generation is still compared by resourceVersion. The API server keeps that
// generation as the creator sent it and never increments it for these kinds, so trusting it
// drops every later edit (a revoked key, a rotated certificate) as "unchanged".
func TestEqualsIgnoresGenerationOfSecretsAndServices(t *testing.T) {
	secret := func(rv string, data string) Secret {
		return Secret{
			ObjectSource: ObjectSource{Kind: "Secret", Namespace: "ns", Name: "keys"},
			Obj: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Namespace: "ns", Name: "keys", UID: "secret-uid", ResourceVersion: rv, Generation: 1,
			}},
			Data: map[string][]byte{"key": []byte(data)},
		}
	}
	created, edited := secret("1", "old"), secret("2", "new")
	assert.True(t, created.Equals(secret("1", "old")), "the same version of a Secret is equal")
	assert.False(t, created.Equals(edited), "an edited Secret is a change even when its generation stays the same")
	assert.False(t, edited.Equals(created))

	svc, editedSvc := serviceBackedIR("1", nil, 1), serviceBackedIR("2", nil, 1)
	same := serviceBackedIR("1", nil, 1)
	assert.True(t, svc.Equals(&same), "the same version of a Service is equal")
	assert.False(t, svc.Equals(&editedSvc), "an edited Service is a change even when its generation stays the same")
	assert.False(t, editedSvc.Equals(&svc))
}

// TestBackendObjectIRKrtEqualUsesEquals pins that krt compares backends with
// Equals, for both value and pointer collections. Without an Equaler for the
// element type, krt falls back to reflect.DeepEqual, which reads attached policy
// IR protos while other goroutines marshal clusters built from them (a data
// race on their size caches). The two backends differ only in Errors, which
// Equals deliberately skips, so DeepEqual would report them as different.
func TestBackendObjectIRKrtEqualUsesEquals(t *testing.T) {
	a := createTestBackendObjectIR(wellknown.TrafficDistributionAny)
	b := createTestBackendObjectIR(wellknown.TrafficDistributionAny)
	b.Errors = []error{errors.New("derived from ObjIr, ignored by Equals")}

	assert.True(t, krt.Equal(a, b), "value collections must compare with Equals")
	assert.True(t, krt.Equal(&a, &b), "pointer collections must compare with Equals")
}
