package backendconfigpolicy

import (
	"fmt"
	"testing"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	envoymatcher "github.com/envoyproxy/go-control-plane/envoy/type/matcher/v3"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/testing/protocmp"
	corev1 "k8s.io/api/core/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	eiutils "github.com/kgateway-dev/kgateway/v2/internal/envoyinit/pkg/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/sslutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// MockSecretGetter implements SecretGetter for testing
type MockSecretGetter struct {
	secrets map[string]*ir.Secret
}

func NewMockSecretGetter() *MockSecretGetter {
	return &MockSecretGetter{
		secrets: make(map[string]*ir.Secret),
	}
}

func (m *MockSecretGetter) AddSecret(name, namespace string, secret *ir.Secret) {
	key := namespace + "/" + name
	m.secrets[key] = secret
}

func (m *MockSecretGetter) GetSecret(secretRef gwv1.SecretObjectReference, policyNamespace string) (*ir.Secret, error) {
	name, namespace := string(secretRef.Name), policyNamespace
	if secretRef.Namespace != nil {
		namespace = string(*secretRef.Namespace)
	}
	key := namespace + "/" + name
	if secret, ok := m.secrets[key]; ok {
		return secret, nil
	}
	return nil, fmt.Errorf("secret %s/%s not found", namespace, name)
}

// openssl req -x509 -newkey rsa:2048 -keyout test.key -out test.crt -days 365 -nodes -subj "/CN=test.example.com" -addext "subjectAltName=DNS:test.example.com"
var CACert = `-----BEGIN CERTIFICATE-----
MIIDNDCCAhygAwIBAgIUL6jJHHVicPbTrxNXjTX2ti/2swgwDQYJKoZIhvcNAQEL
BQAwGzEZMBcGA1UEAwwQdGVzdC5leGFtcGxlLmNvbTAeFw0yNTA1MjkxNTQ5MTha
Fw0yNjA1MjkxNTQ5MThaMBsxGTAXBgNVBAMMEHRlc3QuZXhhbXBsZS5jb20wggEi
MA0GCSqGSIb3DQEBAQUAA4IBDwAwggEKAoIBAQC0zE9AuZN4Uc5VOsUbLYHZaEh/
db2HiHsYdyxpuLx1C2aXYUpIyGjwVSs84+TwS46XRCstZHsTDrSvlM6hwU2x+B7E
FksEM5TPU/0e6+lUde0yUweiYCYIKnJU1PzWO7pldS8K8ayvTYbIMSWawzCgWeq1
OWPgwCfSK0GF2MyfhfAqMYazZB9rZhGycyaaE1iKX97JyYU79klhnaEdZE3bhCNr
wH2s5h55jbIrizUAbjz6+t5B+euakUrfKCeGXfCb3TNz48IEWdNIMPmyfgSWzXlz
MXKpfZ0tza6SzeqrDLZN2nl/YydM1yHmI7MALrIXJo0hXk4N469f/MIdCKZdAgMB
AAGjcDBuMB0GA1UdDgQWBBS1oJXQN8/QuWWlo+UfZe2SKxy2ezAfBgNVHSMEGDAW
gBS1oJXQN8/QuWWlo+UfZe2SKxy2ezAPBgNVHRMBAf8EBTADAQH/MBsGA1UdEQQU
MBKCEHRlc3QuZXhhbXBsZS5jb20wDQYJKoZIhvcNAQELBQADggEBAFtjff8nA/+I
2vLVq6SE3eLe/x4w09RtpdNZ+qirAQsbu0DrI1F9/MNxSYhKMA+4DCj1OXpUaaPO
mwZIwEtFklUyDqz8aaBK8xCBjzvc++rbaiY2XVDo+/e6ML0c90LXyGI3pDK6bUU1
15dFeYikl+7iVf4L+DrWgj7imK5LtWqKS7VTUX/+yFnA19d7LJF2/uOnprIeEHsj
LSlVx4yPJjGQYighFyK6VQKi3rsiuFU/LsedNEq2kJonn/NfT9pCvoReQqjijlyS
D8sD7wlIiyowZO09KIU7MUfPUqGlGsNXQ9Hy9sHJgPmsz4ZM4NofSOdt8MGETulJ
Tr8dXUTlbn0=
-----END CERTIFICATE-----
`

var TLSKey = `-----BEGIN PRIVATE KEY-----
MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC0zE9AuZN4Uc5V
OsUbLYHZaEh/db2HiHsYdyxpuLx1C2aXYUpIyGjwVSs84+TwS46XRCstZHsTDrSv
lM6hwU2x+B7EFksEM5TPU/0e6+lUde0yUweiYCYIKnJU1PzWO7pldS8K8ayvTYbI
MSWawzCgWeq1OWPgwCfSK0GF2MyfhfAqMYazZB9rZhGycyaaE1iKX97JyYU79klh
naEdZE3bhCNrwH2s5h55jbIrizUAbjz6+t5B+euakUrfKCeGXfCb3TNz48IEWdNI
MPmyfgSWzXlzMXKpfZ0tza6SzeqrDLZN2nl/YydM1yHmI7MALrIXJo0hXk4N469f
/MIdCKZdAgMBAAECggEAFLPqhVZauSXg8yiCJo0M9+i1mIbSd6Ecu132I3sIdXyj
OEVnPLNaNN8Dzvqnng6A2vhu20lMwI9oCE0JZkNc0rq/RyPoXihL63vKGc7Yzpec
XC1ey+ynnjrCEc270ApR20lSZDXtWLuPagAatsCQImR5eFwEgFlwlePnIl0DfWan
JQQYf5hbayLXwcoaDXxCB8rmkGpwBsamYVDjLgxjxmQwjMf809jWi16OM6mIgXot
H4ZowMj26HbKhBZqpM85hzliHNAsNuCnfSQJGSeJzMvJR/UBRnnofDPKhCdeoIMt
7iu5uMMd42h1tYIgk9KFw3S24G3GjRYIb3VpqfaMPwKBgQDa1iZA1BLb2rzWayrE
Tq43dMM9n3seMOx12VaA9MPfGMJh/uJEgQXH8MxvbsRhTw2IUzT4eJ/3SxHQF1ru
G8421IZQPShE3/1J1vRngE9EUMKfO8fLKVIM7VzugFTBN4HB/raDbtH6go2Qg/t+
UDzFLv1qt3Mjmbluwvr2Cw0kLwKBgQDTgHNm53VSHUyrgVkAl6BvFO6S07pNsKIe
LCWcIIXDLjat7kYgnaMXkmNuSsfPesYeq9kyLPh4YYUTJlSpWZPkm+8NtjPSLwa2
phxX5AIiC/ZZEutTkQy+a3KERjE5sW4dJbjeFXNjqO4f1v/L03hcfaTeFK6zkz0v
LpJhXpNfMwKBgQCVcVcQQINcdoUs3GSJSL36ixdltspqNLjWRgSn7f7xFMRyDZDR
fVbIUq4Zjwg297hjF4d+A0oio7ZXaAulvYFWuk267/jXCCu9yDiBkgMPwSMXgMiQ
+ffZciNbkHHQvSo0o9BZ800cCRnJzgfqG7tUYSGYRg0wC6Oxex/M9IEV6wKBgD8t
B0udp7W3esdgA63hnNKRdhH1nJjIQiSxGyrfrBT5IOwjWF81txm7aGfxfm3DRpqy
ylXqiO2sc4ucz30mfL60tVtrKV+HHIJCbAT03o489ID23cRAd4YJolNQhDOvhCzA
r8/mqGkEdNyd5BqGOFWoUi7kDqslOAl359Gd5ndxAoGAK3TVwhuLR9XoicDjmo6b
6qtYp/ln1Sx61ERo4Vaz/EdMCeVBD/DH3g0trdjI6XgFBJjuMvrz6LaRpvPkIxul
8VsYXhVwMPnyJzEd+wpEsIgIh5W9YluY0f5TxqcQkRGPUW5Sb5dXuk9BXRtaBzR0
35NY368cSzjvlBCisA91TbY=
-----END PRIVATE KEY-----
` // must have this newline at the end

// File paths for tls.files tests. They exist only inside the Envoy container,
// so translation must pass them through without reading them.
const (
	certPath = "/etc/envoy/certs/tls.crt"
	keyPath  = "/etc/envoy/certs/tls.key"
	caPath   = "/etc/ssl/certs/ca-certificates.crt"
)

func TestTranslateTLSConfig(t *testing.T) {
	tests := []struct {
		name      string
		tlsConfig *kgateway.TLS
		secret    *ir.Secret
		wantErr   bool
		expected  *envoytlsv3.UpstreamTlsContext
	}{
		{
			name: "secret-based TLS config",
			tlsConfig: &kgateway.TLS{
				SecretRef: &gwv1.SecretObjectReference{
					Name: "test-secret",
				},
				Sni:                new("test.example.com"),
				AllowRenegotiation: new(true),
				AlpnProtocols:      []string{"h2", "http/1.1"},
			},
			secret: &ir.Secret{
				ObjectSource: ir.ObjectSource{
					Group:     "",
					Kind:      "Secret",
					Namespace: "default",
					Name:      "test-secret",
				},
				Obj: &corev1.Secret{},
				Data: map[string][]byte{
					"tls.crt": []byte(CACert),
					"tls.key": []byte(TLSKey),
					"ca.crt":  []byte(CACert),
				},
			},
			wantErr: false,
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					AlpnProtocols: []string{"h2", "http/1.1"},
					TlsCertificates: []*envoytlsv3.TlsCertificate{{
						CertificateChain: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_InlineString{InlineString: CACert}},
						PrivateKey:       &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_InlineString{InlineString: TLSKey}},
					}},
					ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{
						ValidationContext: &envoytlsv3.CertificateValidationContext{
							TrustedCa: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_InlineString{InlineString: CACert}},
						},
					},
				},
				Sni:                "test.example.com",
				AllowRenegotiation: true,
			},
		},
		{
			// Envoy rejects a cluster whose trusted CA does not parse, so the
			// policy must report the error instead of passing it through.
			name: "invalid ca.crt in secret",
			tlsConfig: &kgateway.TLS{
				SecretRef: &gwv1.SecretObjectReference{
					Name: "invalid-ca-secret",
				},
			},
			secret: &ir.Secret{
				ObjectSource: ir.ObjectSource{
					Group:     "",
					Kind:      "Secret",
					Namespace: "default",
					Name:      "invalid-ca-secret",
				},
				Obj: &corev1.Secret{},
				Data: map[string][]byte{
					"ca.crt": []byte("not a PEM certificate"),
				},
			},
			wantErr: true,
		},
		{
			name: "file-based TLS config",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					TLSCertificate: new(certPath),
					TLSKey:         new(keyPath),
					RootCA:         new(caPath),
				},
				Sni:                new("test.example.com"),
				AllowRenegotiation: new(true),
			},
			wantErr: false,
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					TlsCertificates: []*envoytlsv3.TlsCertificate{{
						CertificateChain: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: certPath}},
						PrivateKey:       &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: keyPath}},
					}},
					ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{
						ValidationContext: &envoytlsv3.CertificateValidationContext{
							TrustedCa: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: caPath}},
						},
					},
				},
				Sni:                "test.example.com",
				AllowRenegotiation: true,
			},
		},
		{
			name: "TLS config with parameters",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					TLSCertificate: new(certPath),
					TLSKey:         new(keyPath),
				},
				Parameters: &kgateway.TLSParameters{
					MinVersion:          new(kgateway.TLSVersion1_2),
					MaxVersion:          new(kgateway.TLSVersion1_3),
					CipherSuites:        []string{"TLS_AES_128_GCM_SHA256"},
					EcdhCurves:          []string{"X25519"},
					SignatureAlgorithms: []string{"rsa_pss_rsae_sha256"},
				},
				AllowRenegotiation: new(true),
			},
			wantErr: false,
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					TlsCertificates: []*envoytlsv3.TlsCertificate{{
						CertificateChain: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: certPath}},
						PrivateKey:       &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: keyPath}},
					}},
					TlsParams: &envoytlsv3.TlsParameters{
						TlsMinimumProtocolVersion: envoytlsv3.TlsParameters_TLSv1_2,
						TlsMaximumProtocolVersion: envoytlsv3.TlsParameters_TLSv1_3,
						CipherSuites:              []string{"TLS_AES_128_GCM_SHA256"},
						EcdhCurves:                []string{"X25519"},
						SignatureAlgorithms:       []string{"rsa_pss_rsae_sha256"},
					},
				},
				AllowRenegotiation: true,
			},
		},
		{
			name: "TLS config with only minVersion parameter",
			tlsConfig: &kgateway.TLS{
				Parameters: &kgateway.TLSParameters{
					MinVersion: new(kgateway.TLSVersion1_2),
				},
			},
			wantErr: false,
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					TlsParams: &envoytlsv3.TlsParameters{
						TlsMinimumProtocolVersion: envoytlsv3.TlsParameters_TLSv1_2,
						TlsMaximumProtocolVersion: envoytlsv3.TlsParameters_TLS_AUTO,
					},
					ValidationContextType: systemCAContext().ValidationContextType,
				},
			},
		},
		{
			name: "TLS config with only maxVersion parameter",
			tlsConfig: &kgateway.TLS{
				Parameters: &kgateway.TLSParameters{
					MaxVersion: new(kgateway.TLSVersion1_3),
				},
			},
			wantErr: false,
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					TlsParams: &envoytlsv3.TlsParameters{
						TlsMinimumProtocolVersion: envoytlsv3.TlsParameters_TLS_AUTO,
						TlsMaximumProtocolVersion: envoytlsv3.TlsParameters_TLSv1_3,
					},
					ValidationContextType: systemCAContext().ValidationContextType,
				},
			},
		},
		{
			name: "invalid TLS config - missing secret",
			tlsConfig: &kgateway.TLS{
				SecretRef: &gwv1.SecretObjectReference{
					Name: "non-existent-secret",
				},
				AllowRenegotiation: new(true),
			},
			wantErr: true,
		},
		{
			name: "should not error with only rootca",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					RootCA: new(caPath),
				},
			},
			wantErr: false,
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{
						ValidationContext: &envoytlsv3.CertificateValidationContext{
							TrustedCa: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: caPath}},
						},
					},
				},
			},
		},
		{
			name: "should error with san and no rootca",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					TLSCertificate: new(certPath),
					TLSKey:         new(keyPath),
				},
				VerifySubjectAltNames: []string{"test.example.com"},
			},
			wantErr: true,
		},
		{
			name: "should error with only cert and no key",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					TLSCertificate: new(certPath),
				},
			},
			wantErr: true,
		},
		{
			name: "TLS config with only private key provided",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					TLSKey: new(keyPath),
				},
			},
			wantErr: true,
		},
		{
			name: "SimpleTLS with SAN verification and root CA",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					TLSCertificate: new(certPath),
					TLSKey:         new(keyPath),
					RootCA:         new(caPath),
				},
				SimpleTLS:             new(true),
				VerifySubjectAltNames: []string{"test.example.com"},
			},
			wantErr: false,
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{
						ValidationContext: &envoytlsv3.CertificateValidationContext{
							TrustedCa: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: caPath}},
							MatchTypedSubjectAltNames: []*envoytlsv3.SubjectAltNameMatcher{{
								SanType: envoytlsv3.SubjectAltNameMatcher_DNS,
								Matcher: &envoymatcher.StringMatcher{MatchPattern: &envoymatcher.StringMatcher_Exact{Exact: "test.example.com"}},
							}},
						},
					},
				},
			},
		},
		{
			name: "should only have validation context if simple tls",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					TLSCertificate: new(certPath),
					TLSKey:         new(keyPath),
					RootCA:         new(caPath),
				},
				SimpleTLS: new(true),
			},
			wantErr: false,
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{
						ValidationContext: &envoytlsv3.CertificateValidationContext{
							TrustedCa: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: caPath}},
						},
					},
				},
			},
		},
		{
			name: "should not have validation context if no rootca",
			tlsConfig: &kgateway.TLS{
				SecretRef: &gwv1.SecretObjectReference{
					Name: "test-secret",
				},
			},
			secret: &ir.Secret{
				ObjectSource: ir.ObjectSource{
					Group:     "",
					Kind:      "Secret",
					Namespace: "default",
					Name:      "test-secret",
				},
				Obj: &corev1.Secret{},
				Data: map[string][]byte{
					"tls.crt": []byte(CACert),
					"tls.key": []byte(TLSKey),
				},
			},
			wantErr: false,
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					TlsCertificates: []*envoytlsv3.TlsCertificate{{
						CertificateChain: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_InlineString{InlineString: CACert}},
						PrivateKey:       &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_InlineString{InlineString: TLSKey}},
					}},
				},
			},
		},
		{
			name: "TLS config with SAN verification",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					TLSCertificate: new(certPath),
					TLSKey:         new(keyPath),
					RootCA:         new(caPath),
				},
				VerifySubjectAltNames: []string{"test.example.com", "api.example.com"},
				Sni:                   new("test.example.com"),
			},
			wantErr: false,
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					TlsCertificates: []*envoytlsv3.TlsCertificate{{
						CertificateChain: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: certPath}},
						PrivateKey:       &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: keyPath}},
					}},
					ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{
						ValidationContext: &envoytlsv3.CertificateValidationContext{
							TrustedCa: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: caPath}},
							MatchTypedSubjectAltNames: []*envoytlsv3.SubjectAltNameMatcher{
								{SanType: envoytlsv3.SubjectAltNameMatcher_DNS, Matcher: &envoymatcher.StringMatcher{MatchPattern: &envoymatcher.StringMatcher_Exact{Exact: "test.example.com"}}},
								{SanType: envoytlsv3.SubjectAltNameMatcher_DNS, Matcher: &envoymatcher.StringMatcher{MatchPattern: &envoymatcher.StringMatcher_Exact{Exact: "api.example.com"}}},
							},
						},
					},
				},
				Sni: "test.example.com",
			},
		},
		{
			name: "TLS config with system ca",
			tlsConfig: &kgateway.TLS{
				WellKnownCACertificates: new(gwv1.WellKnownCACertificatesSystem),
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					ValidationContextType: &envoytlsv3.CommonTlsContext_CombinedValidationContext{
						CombinedValidationContext: &envoytlsv3.CommonTlsContext_CombinedCertificateValidationContext{
							DefaultValidationContext:         &envoytlsv3.CertificateValidationContext{},
							ValidationContextSdsSecretConfig: &envoytlsv3.SdsSecretConfig{Name: eiutils.SystemCaSecretName},
						},
					},
				},
			},
		},
		{
			name: "TLS config with system ca and san",
			tlsConfig: &kgateway.TLS{
				WellKnownCACertificates: new(gwv1.WellKnownCACertificatesSystem),
				VerifySubjectAltNames:   []string{"test.example.com", "api.example.com"},
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					ValidationContextType: &envoytlsv3.CommonTlsContext_CombinedValidationContext{
						CombinedValidationContext: &envoytlsv3.CommonTlsContext_CombinedCertificateValidationContext{
							DefaultValidationContext: &envoytlsv3.CertificateValidationContext{
								MatchTypedSubjectAltNames: []*envoytlsv3.SubjectAltNameMatcher{
									{SanType: envoytlsv3.SubjectAltNameMatcher_DNS, Matcher: &envoymatcher.StringMatcher{MatchPattern: &envoymatcher.StringMatcher_Exact{Exact: "test.example.com"}}},
									{SanType: envoytlsv3.SubjectAltNameMatcher_DNS, Matcher: &envoymatcher.StringMatcher{MatchPattern: &envoymatcher.StringMatcher_Exact{Exact: "api.example.com"}}},
								},
							},
							ValidationContextSdsSecretConfig: &envoytlsv3.SdsSecretConfig{Name: eiutils.SystemCaSecretName},
						},
					},
				},
			},
		},
		{
			name: "should error with unsupported well-known ca set",
			tlsConfig: &kgateway.TLS{
				WellKnownCACertificates: new(gwv1.WellKnownCACertificatesType("example.com/corporate-roots")),
				Sni:                     new("test.example.com"),
			},
			wantErr: true,
		},
		{
			name: "TLS config with system ca validates SAN against the sent SNI",
			tlsConfig: &kgateway.TLS{
				WellKnownCACertificates: new(gwv1.WellKnownCACertificatesSystem),
				Sni:                     new("test.example.com"),
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext:     systemCAContext(),
				Sni:                  "test.example.com",
				AutoSniSanValidation: true,
			},
		},
		{
			name: "TLS config with system ca prefers explicit SANs over the sent SNI",
			tlsConfig: &kgateway.TLS{
				WellKnownCACertificates: new(gwv1.WellKnownCACertificatesSystem),
				Sni:                     new("test.example.com"),
				VerifySubjectAltNames:   []string{"api.example.com"},
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: systemCAContext("api.example.com"),
				Sni:              "test.example.com",
			},
		},
		{
			name:      "stored TLS config with no trust source and no SNI defaults to system ca",
			tlsConfig: &kgateway.TLS{},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: systemCAContext(),
			},
		},
		{
			name: "stored TLS config with only SNI defaults to system ca validated against the sent SNI",
			tlsConfig: &kgateway.TLS{
				Sni:       new("test.example.com"),
				SimpleTLS: new(true),
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext:     systemCAContext(),
				Sni:                  "test.example.com",
				AutoSniSanValidation: true,
			},
		},
		{
			name: "stored TLS config with insecure skip verify false defaults to system ca",
			tlsConfig: &kgateway.TLS{
				InsecureSkipVerify: new(false),
				Sni:                new("test.example.com"),
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext:     systemCAContext(),
				Sni:                  "test.example.com",
				AutoSniSanValidation: true,
			},
		},
		{
			name: "TLS config with system ca and autoHostSni validates SAN against each host's SNI",
			tlsConfig: &kgateway.TLS{
				WellKnownCACertificates: new(gwv1.WellKnownCACertificatesSystem),
				AutoHostSni:             new(true),
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext:     systemCAContext(),
				AutoHostSni:          true,
				AutoSniSanValidation: true,
			},
		},
		{
			name: "TLS config with system ca, autoHostSni and a fallback sni",
			tlsConfig: &kgateway.TLS{
				WellKnownCACertificates: new(gwv1.WellKnownCACertificatesSystem),
				AutoHostSni:             new(true),
				Sni:                     new("fallback.example.com"),
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext:     systemCAContext(),
				Sni:                  "fallback.example.com",
				AutoHostSni:          true,
				AutoSniSanValidation: true,
			},
		},
		{
			name: "TLS config with system ca and autoSni validates SAN against the request's SNI",
			tlsConfig: &kgateway.TLS{
				WellKnownCACertificates: new(gwv1.WellKnownCACertificatesSystem),
				AutoSni:                 &kgateway.AutoSni{},
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext:     systemCAContext(),
				AutoSniSanValidation: true,
			},
		},
		{
			name: "TLS config with system ca, autoHostSni and explicit SANs keeps the SANs",
			tlsConfig: &kgateway.TLS{
				WellKnownCACertificates: new(gwv1.WellKnownCACertificatesSystem),
				AutoHostSni:             new(true),
				VerifySubjectAltNames:   []string{"api.example.com"},
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: systemCAContext("api.example.com"),
				AutoHostSni:      true,
			},
		},
		{
			name: "TLS config with a root CA and autoSniSanValidation",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					RootCA: new(caPath),
				},
				AutoHostSni:          new(true),
				AutoSniSanValidation: new(true),
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{
						ValidationContext: &envoytlsv3.CertificateValidationContext{
							TrustedCa: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: caPath}},
						},
					},
				},
				AutoHostSni:          true,
				AutoSniSanValidation: true,
			},
		},
		{
			name: "TLS config with a root CA and autoHostSni does not validate SAN unless asked",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					RootCA: new(caPath),
				},
				AutoHostSni: new(true),
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{
						ValidationContext: &envoytlsv3.CertificateValidationContext{
							TrustedCa: &envoycorev3.DataSource{Specifier: &envoycorev3.DataSource_Filename{Filename: caPath}},
						},
					},
				},
				AutoHostSni: true,
			},
		},
		{
			name: "should error with autoSniSanValidation and no rootca",
			tlsConfig: &kgateway.TLS{
				Files: &kgateway.TLSFiles{
					TLSCertificate: new(certPath),
					TLSKey:         new(keyPath),
				},
				AutoSniSanValidation: new(true),
			},
			wantErr: true,
		},
		{
			name: "TLS config with insecure skip verify and autoHostSni sends the host's SNI without checking it",
			tlsConfig: &kgateway.TLS{
				InsecureSkipVerify: new(true),
				AutoHostSni:        new(true),
			},
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{},
				},
				AutoHostSni: true,
			},
		},
		{
			name: "TLS config with insecure skip verify",
			tlsConfig: &kgateway.TLS{
				InsecureSkipVerify: new(true),
				Sni:                new("test.example.com"),
			},
			wantErr: false,
			expected: &envoytlsv3.UpstreamTlsContext{
				CommonTlsContext: &envoytlsv3.CommonTlsContext{
					ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{},
				},
				Sni: "test.example.com",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create a mock secret getter
			secretGetter := NewMockSecretGetter()

			// Add secret to mock if provided
			if tt.secret != nil {
				secretGetter.AddSecret(tt.secret.Name, tt.secret.Namespace, tt.secret)
			}

			// Call the function
			result, err := translateTLSConfig(secretGetter, tt.tlsConfig, "default")

			// Check error
			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			diff := cmp.Diff(tt.expected, result, protocmp.Transform())
			assert.Empty(t, diff)
		})
	}
}

func systemCAContext(sans ...string) *envoytlsv3.CommonTlsContext {
	return &envoytlsv3.CommonTlsContext{
		ValidationContextType: &envoytlsv3.CommonTlsContext_CombinedValidationContext{
			CombinedValidationContext: &envoytlsv3.CommonTlsContext_CombinedCertificateValidationContext{
				DefaultValidationContext: &envoytlsv3.CertificateValidationContext{
					MatchTypedSubjectAltNames: sslutils.VerifySanListToTypedMatchSanList(sans),
				},
				ValidationContextSdsSecretConfig: &envoytlsv3.SdsSecretConfig{Name: eiutils.SystemCaSecretName},
			},
		},
	}
}

func TestTranslateAutoSni(t *testing.T) {
	tests := []struct {
		name     string
		tls      *kgateway.TLS
		expected *envoycorev3.UpstreamHttpProtocolOptions
	}{
		{
			name: "unset",
			tls:  &kgateway.TLS{AutoHostSni: new(true)},
		},
		{
			name:     "request host",
			tls:      &kgateway.TLS{AutoSni: &kgateway.AutoSni{}},
			expected: &envoycorev3.UpstreamHttpProtocolOptions{AutoSni: true},
		},
		{
			name:     "override header",
			tls:      &kgateway.TLS{AutoSni: &kgateway.AutoSni{Header: new(gwv1.HeaderName("x-upstream-sni"))}},
			expected: &envoycorev3.UpstreamHttpProtocolOptions{AutoSni: true, OverrideAutoSniHeader: "x-upstream-sni"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Empty(t, cmp.Diff(tt.expected, translateAutoSni(tt.tls), protocmp.Transform()))
		})
	}
}
