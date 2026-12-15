package trafficpolicy

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	envoymatchingv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/common/matching/v3"
	jwtauthnv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/jwt_authn/v3"
	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/filters"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestTranslateKey(t *testing.T) {
	tests := []struct {
		name          string
		key           string
		expectedError bool
		expectedKeys  int
	}{
		{
			name: "valid JWKS",
			key: `{
				"keys": [
					{
						"kty": "RSA",
						"kid": "test-key",
						"use": "sig",
						"alg": "RS256",
						"n": "test-n",
						"e": "AQAB"
					}
				]
			}`,
			expectedError: false,
			expectedKeys:  1,
		},
		{
			name: "valid single JWK",
			key: `{
				"kty": "RSA",
				"kid": "test-key",
				"use": "sig",
				"alg": "RS256",
				"n": "test-n",
				"e": "AQAB"
			}`,
			expectedError: false,
			expectedKeys:  1,
		},
		{
			name:          "invalid JSON",
			key:           "{invalid json}",
			expectedError: true,
			expectedKeys:  0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keyset, err := TranslateKey(tt.key)
			if tt.expectedError {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expectedKeys, len(keyset.Keys))
		})
	}
}

const jwksTestRSAPEM = `-----BEGIN PUBLIC KEY-----
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAruK9KacQjDePRyfG7oPI
aqAIyCeOCBIGB2nBbDLGp1Szdm7rsWcrzGf7Avpa/ijLV9huoNvpdflld4B+SaT7
m3EDDMDUyA4LayJC5JBI10Qfu3Qn8BEpcdN2uRiycXOzgsoIXneXp9hENlS5Vsr3
ur5BaBCc+BZZRRaXDTLy6KyD1Pyd6XRsxyZXt/SYOIww0NSt5u0CTyZUGJhQungJ
pI8Hhrzdf87mLZGZd16dOGObE5LqFwk2prN3D0+owLsA25WJOPZXizxpTB4tPvJu
YGATajDpzrHf+WXgOgvwyxaHJSN/fE+eFuRT3ooDaAuytsfYotsn4z/ajdEPSwXY
CwIDAQAB
-----END PUBLIC KEY-----`

func jwksTestRSA(t *testing.T) jose.JSONWebKey {
	t.Helper()
	keyset, err := TranslateKey(jwksTestRSAPEM)
	require.NoError(t, err)
	require.Len(t, keyset.Keys, 1)
	assert.Equal(t, "RS256", keyset.Keys[0].Algorithm)
	key := keyset.Keys[0]
	key.KeyID = "rsa"
	return key
}

func jwksTestJSON(t *testing.T, key jose.JSONWebKey) string {
	t.Helper()
	data, err := json.Marshal(key)
	require.NoError(t, err)
	return string(data)
}

func TestTranslateKeySet(t *testing.T) {
	rsaKey := jwksTestRSA(t)
	scalar := make([]byte, 32)
	scalar[len(scalar)-1] = 1
	ecdsaKey, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), scalar)
	require.NoError(t, err)
	ecKey := jose.JSONWebKey{
		Key:   &ecdsaKey.PublicKey,
		KeyID: "ec", Algorithm: "ES256", Use: "sig",
	}
	edKey := jose.JSONWebKey{
		Key:   ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public(),
		KeyID: "ed", Algorithm: "EdDSA", Use: "sig",
	}
	rsaJSON := jwksTestJSON(t, rsaKey)
	ecJSON := jwksTestJSON(t, ecKey)
	edJSON := jwksTestJSON(t, edKey)
	ed448Public, err := hex.DecodeString("5fd7449b59b461fd2ce787ec616ad46a1da1342485a70e1f8a0ea75d80e96778edf124769b46c7061bd6783df1e50f6cd1fa1abeafe8256180")
	require.NoError(t, err)
	ed448 := fmt.Sprintf(`{"kty":"OKP","crv":"Ed448","x":"%s"}`, base64.RawURLEncoding.EncodeToString(ed448Public))
	x25519 := fmt.Sprintf(`{"kty":"OKP","crv":"X25519","x":"%s"}`, base64.RawURLEncoding.EncodeToString(append([]byte{9}, make([]byte, 31)...)))
	secp256k1 := `{"kty":"EC","crv":"secp256k1","x":"eb5mfvncu6xVoGKVzocLBwKb_NstzijZWfKBWxb4F5g","y":"SDradyajxGVdpPv8DhEIqP0XtEimhVQZnEfQj_sQ1Lg"}`
	private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), make([]byte, mldsa.PrivateKeySize))
	require.NoError(t, err)
	akp := fmt.Sprintf(`{"kty":"AKP","alg":"ML-DSA-44","pub":"%s"}`, base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes()))
	set := func(keys ...string) string { return `{"keys":[` + strings.Join(keys, ",") + `]}` }

	for _, tt := range []struct {
		name  string
		input string
		want  []jose.JSONWebKey
	}{
		{"RSA only", set(rsaJSON), []jose.JSONWebKey{rsaKey}},
		{"EC only", set(ecJSON), []jose.JSONWebKey{ecKey}},
		{"Ed25519 only", set(edJSON), []jose.JSONWebKey{edKey}},
		{"Ed448 last", set(rsaJSON, ed448), []jose.JSONWebKey{rsaKey}},
		{"X25519 first", set(x25519, rsaJSON), []jose.JSONWebKey{rsaKey}},
		{"secp256k1", set(rsaJSON, secp256k1), []jose.JSONWebKey{rsaKey}},
		{"AKP between supported keys", set(rsaJSON, akp, ecJSON), []jose.JSONWebKey{rsaKey, ecKey}},
		{"only unsupported", set(ed448, secp256k1), nil},
		{"empty set", set(), nil},
		{"invalid JSON", `{"keys":[`, nil},
		{"missing keys", `{}`, nil},
		{"null keys", `{"keys":null}`, nil},
		{"wrong keys type", `{"keys":{}}`, nil},
		{"malformed set with valid top-level JWK", strings.TrimSuffix(rsaJSON, "}") + `,"keys":{}}`, nil},
		{"supported key missing required fields", set(rsaJSON, `{"kty":"RSA","n":"AQ"}`), nil},
		{"EC key missing curve", set(rsaJSON, `{"kty":"EC"}`), nil},
		{"EC key missing coordinates on unsupported curve", set(rsaJSON, `{"kty":"EC","crv":"secp256k1"}`), nil},
		{"EC key with malformed coordinates", set(rsaJSON, `{"kty":"EC","crv":"secp256k1","x":"!"}`), nil},
		{"single JWK", rsaJSON, []jose.JSONWebKey{rsaKey}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := TranslateKey(tt.input)
			if tt.want == nil {
				require.Error(t, err)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Len(t, got.Keys, len(tt.want))
			for i, key := range got.Keys {
				assert.JSONEq(t, jwksTestJSON(t, tt.want[i]), jwksTestJSON(t, key))
			}
		})
	}
}

func TestResolveJwtProvidersWithUnsupportedLocalKeys(t *testing.T) {
	rsaKey := jwksTestRSA(t)
	rsaJSON := jwksTestJSON(t, rsaKey)
	unsupported := `{"kty":"OKP","crv":"X25519","x":"CQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`
	source := ir.ObjectSource{Namespace: "test-ns", Name: "test-ext"}
	jwt := &kgateway.JWT{Providers: []kgateway.NamedJWTProvider{
		{
			Name: "mixed",
			JWTProvider: kgateway.JWTProvider{
				Issuer:    "mixed-issuer",
				Audiences: []string{"test-audience"},
				JWKS: kgateway.JWKS{LocalJWKS: &kgateway.LocalJWKS{
					Inline: new(`{"keys":[` + rsaJSON + "," + unsupported + `]}`),
				}},
			},
		},
		{
			Name: "valid",
			JWTProvider: kgateway.JWTProvider{
				Issuer: "valid-issuer",
				JWKS:   kgateway.JWKS{LocalJWKS: &kgateway.LocalJWKS{Inline: &rsaJSON}},
			},
		},
	}}
	wantJWKS := `{"keys":[` + rsaJSON + `]}`

	t.Run("inline keeps both providers", func(t *testing.T) {
		got, err := resolveJwtProviders(nil, nil, nil, source, jwt)
		require.NoError(t, err)
		require.Len(t, got.Providers, 2)
		for _, provider := range jwt.Providers {
			name := ProviderName("test-ext_test-ns", provider.Name)
			translated := got.Providers[name]
			require.NotNil(t, translated)
			assert.Equal(t, provider.Issuer, translated.Issuer)
			assert.Equal(t, provider.Audiences, translated.Audiences)
			assert.JSONEq(t, wantJWKS, translated.GetLocalJwks().GetInlineString())
		}
		require.Contains(t, got.RequirementMap, "test-ext_test-ns_requirements")
		assert.Empty(t, nonStrictArm(got.RequirementMap["test-ext_test-ns_requirements"]))
	})

	t.Run("ConfigMap emits only the supported key", func(t *testing.T) {
		cm := &corev1.ConfigMap{Data: map[string]string{jwtConfigMapKey: *jwt.Providers[0].JWKS.LocalJWKS.Inline}}
		got, err := translateJwksConfigMap(cm)
		require.NoError(t, err)
		assert.JSONEq(t, wantJWKS, got.LocalJwks.GetInlineString())
	})

	t.Run("provider with no supported keys fails translation", func(t *testing.T) {
		jwt.Providers[0].JWKS.LocalJWKS.Inline = new(`{"keys":[` + unsupported + `]}`)
		got, err := resolveJwtProviders(nil, nil, nil, source, jwt)
		require.Error(t, err)
		assert.Nil(t, got)
	})
}

// nonStrictArm reports which non-strict JwtRequirement arm, if any, is OR-ed onto a
// requirement: "allowMissing", "allowMissingOrFailed", or "" when the requirement is strict.
func nonStrictArm(req *jwtauthnv3.JwtRequirement) string {
	if req.GetAllowMissing() != nil {
		return "allowMissing"
	}
	if req.GetAllowMissingOrFailed() != nil {
		return "allowMissingOrFailed"
	}
	for _, r := range req.GetRequiresAny().GetRequirements() {
		if arm := nonStrictArm(r); arm != "" {
			return arm
		}
	}
	return ""
}

func TestBuildJwtRequirementFromProviders(t *testing.T) {
	tests := []struct {
		name           string
		routeName      string
		providers      map[string]*jwtauthnv3.JwtProvider
		validationMode *kgateway.ValidationMode
		expectedType   string
		expectedCount  int
		// expectedNonStrict is the JwtRequirement arm OR-ed onto the provider requirements
		// for non-strict modes: "" (strict), "allowMissing", or "allowMissingOrFailed".
		expectedNonStrict string
	}{
		{
			name:      "single provider strict mode",
			routeName: "test-route",
			providers: map[string]*jwtauthnv3.JwtProvider{
				"provider1": {Issuer: "test-issuer"},
			},
			validationMode:    nil,
			expectedType:      "provider_name",
			expectedCount:     1,
			expectedNonStrict: "",
		},
		{
			name:      "multiple providers strict mode",
			routeName: "test-route",
			providers: map[string]*jwtauthnv3.JwtProvider{
				"provider1": {Issuer: "test-issuer-1"},
				"provider2": {Issuer: "test-issuer-2"},
			},
			validationMode:    nil,
			expectedType:      "requires_any",
			expectedCount:     2,
			expectedNonStrict: "",
		},
		{
			name:      "single provider allow missing mode",
			routeName: "test-route",
			providers: map[string]*jwtauthnv3.JwtProvider{
				"provider1": {Issuer: "test-issuer"},
			},
			validationMode:    new(kgateway.ValidationModeAllowMissing),
			expectedType:      "requires_any",
			expectedCount:     2, // provider requirement + allow missing
			expectedNonStrict: "allowMissing",
		},
		{
			name:      "multiple providers allow missing mode",
			routeName: "test-route",
			providers: map[string]*jwtauthnv3.JwtProvider{
				"provider1": {Issuer: "test-issuer-1"},
				"provider2": {Issuer: "test-issuer-2"},
			},
			validationMode:    new(kgateway.ValidationModeAllowMissing),
			expectedType:      "requires_any",
			expectedCount:     2, // requires_any with providers + allow missing
			expectedNonStrict: "allowMissing",
		},
		{
			name:      "single provider allow missing or failed mode",
			routeName: "test-route",
			providers: map[string]*jwtauthnv3.JwtProvider{
				"provider1": {Issuer: "test-issuer"},
			},
			validationMode:    new(kgateway.ValidationModeAllowMissingOrFailed),
			expectedType:      "requires_any",
			expectedCount:     2, // provider requirement + allow missing or failed
			expectedNonStrict: "allowMissingOrFailed",
		},
		{
			name:      "multiple providers allow missing or failed mode",
			routeName: "test-route",
			providers: map[string]*jwtauthnv3.JwtProvider{
				"provider1": {Issuer: "test-issuer-1"},
				"provider2": {Issuer: "test-issuer-2"},
			},
			validationMode:    new(kgateway.ValidationModeAllowMissingOrFailed),
			expectedType:      "requires_any",
			expectedCount:     2, // requires_any with providers + allow missing or failed
			expectedNonStrict: "allowMissingOrFailed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := buildJwtRequirementFromProviders(tt.providers, tt.validationMode)
			if tt.expectedNonStrict != "" {
				// In a non-strict mode the top level should be RequiresAny
				assert.NotNil(t, req.GetRequiresAny())
				assert.Equal(t, tt.expectedCount, len(req.GetRequiresAny().Requirements))
				assert.Equal(t, tt.expectedNonStrict, nonStrictArm(req), "unexpected non-strict requirement")
			} else if tt.expectedType == "provider_name" {
				assert.NotNil(t, req.GetProviderName())
				assert.Equal(t, "provider1", req.GetProviderName())
			} else {
				assert.NotNil(t, req.GetRequiresAny())
				assert.Equal(t, tt.expectedCount, len(req.GetRequiresAny().Requirements))
			}
		})
	}
}

func TestTranslateJwksConfigMap(t *testing.T) {
	tests := []struct {
		name          string
		cm            *corev1.ConfigMap
		expectedError bool
	}{
		{
			name: "valid configmap",
			cm: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-cm",
				},
				Data: map[string]string{
					"jwks": `{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`,
				},
			},
			expectedError: false,
		},
		{
			name: "missing key in configmap",
			cm: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-cm",
				},
				Data: map[string]string{},
			},
			expectedError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jwks, err := translateJwksConfigMap(tt.cm)
			if tt.expectedError {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.NotNil(t, jwks)
			assert.NotNil(t, jwks.LocalJwks)
		})
	}
}

func TestConvertJwtValidationConfig(t *testing.T) {
	tests := []struct {
		name           string
		providers      []kgateway.NamedJWTProvider
		expectedError  bool
		expectedConfig *jwtauthnv3.JwtAuthentication
	}{
		{
			name: "basic provider with inline JWKS",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "test-provider",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer",
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
							},
						},
						ClaimsToHeaders: []kgateway.JWTClaimToHeader{
							{
								Name:   "sub",
								Header: "X-Subject",
							},
						},
						ForwardToken: new(true),
					},
				},
			},
			expectedError: false,
			expectedConfig: &jwtauthnv3.JwtAuthentication{
				Providers: map[string]*jwtauthnv3.JwtProvider{
					"test-ext_test-ns_test-provider": {
						Issuer:            "test-issuer",
						Audiences:         nil,
						PayloadInMetadata: PayloadInMetadata,
						ClaimToHeaders: []*jwtauthnv3.JwtClaimToHeader{
							{
								ClaimName:  "sub",
								HeaderName: "X-Subject",
							},
						},
						Forward:         true,
						ClearRouteCache: true,
					},
				},
			},
		},
		{
			name: "missing inline key for inline JWKS",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "test-provider",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer",
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new("abc"),
							},
						},
					},
				},
			},
			expectedError:  true,
			expectedConfig: nil,
		},
		{
			name: "multiple providers",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "provider1",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer-1",
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key-1","use":"sig","alg":"RS256","n":"test-n-1","e":"AQAB"}]}`),
							},
						},
					},
				},
				{
					Name: "provider2",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer-2",
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key-2","use":"sig","alg":"RS256","n":"test-n-2","e":"AQAB"}]}`),
							},
						},
					},
				},
			},
			expectedError: false,
			expectedConfig: &jwtauthnv3.JwtAuthentication{
				Providers: map[string]*jwtauthnv3.JwtProvider{
					"test-ext_test-ns_provider1": {
						Issuer:            "test-issuer-1",
						Audiences:         nil,
						PayloadInMetadata: PayloadInMetadata,
					},
					"test-ext_test-ns_provider2": {
						Issuer:            "test-issuer-2",
						Audiences:         nil,
						PayloadInMetadata: PayloadInMetadata,
					},
				},
			},
		},
		{
			name: "provider with audiences",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "test-provider",
					JWTProvider: kgateway.JWTProvider{
						Issuer:    "test-issuer",
						Audiences: []string{"aud1", "aud2"},
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
							},
						},
					},
				},
			},
			expectedError: false,
			expectedConfig: &jwtauthnv3.JwtAuthentication{
				Providers: map[string]*jwtauthnv3.JwtProvider{
					"test-ext_test-ns_test-provider": {
						Issuer:            "test-issuer",
						Audiences:         []string{"aud1", "aud2"},
						PayloadInMetadata: PayloadInMetadata,
					},
				},
			},
		},
		{
			name: "provider with token source",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "test-provider",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer",
						TokenSource: &kgateway.JWTTokenSource{
							HeaderSource: &kgateway.HeaderSource{
								Header: "Authorization",
							},
						},
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
							},
						},
					},
				},
			},
			expectedError: false,
			expectedConfig: &jwtauthnv3.JwtAuthentication{
				Providers: map[string]*jwtauthnv3.JwtProvider{
					"test-ext_test-ns_test-provider": {
						Issuer:            "test-issuer",
						Audiences:         nil,
						PayloadInMetadata: PayloadInMetadata,
					},
				},
			},
		},
		{
			name: "provider with query params",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "test-provider",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer",
						TokenSource: &kgateway.JWTTokenSource{
							QueryParameter: new("jwt"),
						},
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
							},
						},
					},
				},
			},
			expectedError: false,
			expectedConfig: &jwtauthnv3.JwtAuthentication{
				Providers: map[string]*jwtauthnv3.JwtProvider{
					"test-ext_test-ns_test-provider": {
						Issuer:            "test-issuer",
						Audiences:         nil,
						PayloadInMetadata: PayloadInMetadata,
						FromParams:        []string{"jwt"},
					},
				},
			},
		},
		{
			name: "provider with clock skew",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "test-provider",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer",
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
							},
						},
						ClockSkew: &metav1.Duration{Duration: time.Hour},
					},
				},
			},
			expectedError: false,
			expectedConfig: &jwtauthnv3.JwtAuthentication{
				Providers: map[string]*jwtauthnv3.JwtProvider{
					"test-ext_test-ns_test-provider": {
						Issuer:            "test-issuer",
						PayloadInMetadata: PayloadInMetadata,
						ClockSkewSeconds:  3600,
					},
				},
			},
		},
		{
			name: "provider with sub-minute clock skew",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "test-provider",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer",
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
							},
						},
						ClockSkew: &metav1.Duration{Duration: 90 * time.Second},
					},
				},
			},
			expectedError: false,
			expectedConfig: &jwtauthnv3.JwtAuthentication{
				Providers: map[string]*jwtauthnv3.JwtProvider{
					"test-ext_test-ns_test-provider": {
						Issuer:            "test-issuer",
						PayloadInMetadata: PayloadInMetadata,
						ClockSkewSeconds:  90,
					},
				},
			},
		},
		{
			name: "provider with cache",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "test-provider",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer",
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
							},
						},
						Cache: &kgateway.JWTCache{
							Size:         new(uint32(1024)),
							MaxTokenSize: new(uint32(8192)),
						},
					},
				},
			},
			expectedError: false,
			expectedConfig: &jwtauthnv3.JwtAuthentication{
				Providers: map[string]*jwtauthnv3.JwtProvider{
					"test-ext_test-ns_test-provider": {
						Issuer:            "test-issuer",
						PayloadInMetadata: PayloadInMetadata,
						JwtCacheConfig: &jwtauthnv3.JwtCacheConfig{
							JwtCacheSize:    1024,
							JwtMaxTokenSize: 8192,
						},
					},
				},
			},
		},
		{
			name: "provider with empty cache still enables the cache",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "test-provider",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer",
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
							},
						},
						Cache: &kgateway.JWTCache{},
					},
				},
			},
			expectedError: false,
			expectedConfig: &jwtauthnv3.JwtAuthentication{
				Providers: map[string]*jwtauthnv3.JwtProvider{
					"test-ext_test-ns_test-provider": {
						Issuer:            "test-issuer",
						PayloadInMetadata: PayloadInMetadata,
						JwtCacheConfig:    &jwtauthnv3.JwtCacheConfig{},
					},
				},
			},
		},
		{
			name: "provider with only cache size",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "test-provider",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer",
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
							},
						},
						Cache: &kgateway.JWTCache{Size: new(uint32(1))},
					},
				},
			},
			expectedError: false,
			expectedConfig: &jwtauthnv3.JwtAuthentication{
				Providers: map[string]*jwtauthnv3.JwtProvider{
					"test-ext_test-ns_test-provider": {
						Issuer:            "test-issuer",
						PayloadInMetadata: PayloadInMetadata,
						JwtCacheConfig: &jwtauthnv3.JwtCacheConfig{
							JwtCacheSize: 1,
						},
					},
				},
			},
		},
		{
			name: "provider with remove token",
			providers: []kgateway.NamedJWTProvider{
				{
					Name: "test-provider",
					JWTProvider: kgateway.JWTProvider{
						Issuer: "test-issuer",
						JWKS: kgateway.JWKS{
							LocalJWKS: &kgateway.LocalJWKS{
								Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
							},
						},
						ForwardToken: new(false),
					},
				},
			},
			expectedError: false,
			expectedConfig: &jwtauthnv3.JwtAuthentication{
				Providers: map[string]*jwtauthnv3.JwtProvider{
					"test-ext_test-ns_test-provider": {
						Issuer:            "test-issuer",
						Audiences:         nil,
						PayloadInMetadata: PayloadInMetadata,
						Forward:           false,
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jwt := &kgateway.JWT{
				Providers: tt.providers,
			}
			config, err := resolveJwtProviders(nil, nil, nil, ir.ObjectSource{Namespace: "test-ns", Name: "test-ext"}, jwt)
			if tt.expectedError {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.NotNil(t, config)
			assert.Equal(t, len(tt.expectedConfig.Providers), len(config.Providers))
			for providerName, expectedProvider := range tt.expectedConfig.Providers {
				actualProvider, ok := config.Providers[providerName]
				require.True(t, ok, "provider %s not found", providerName)
				assert.Equal(t, expectedProvider.Issuer, actualProvider.Issuer)
				assert.Equal(t, expectedProvider.Audiences, actualProvider.Audiences)
				assert.Equal(t, expectedProvider.PayloadInMetadata, actualProvider.PayloadInMetadata)
				assert.Equal(t, expectedProvider.Forward, actualProvider.Forward)
				assert.Equal(t, expectedProvider.ClockSkewSeconds, actualProvider.ClockSkewSeconds)
				assert.True(t, proto.Equal(expectedProvider.GetJwtCacheConfig(), actualProvider.GetJwtCacheConfig()),
					"jwt cache config mismatch: want %v, got %v", expectedProvider.GetJwtCacheConfig(), actualProvider.GetJwtCacheConfig())

				// Check claim to headers
				assert.Equal(t, len(expectedProvider.ClaimToHeaders), len(actualProvider.ClaimToHeaders))
				for i, expectedClaim := range expectedProvider.ClaimToHeaders {
					actualClaim := actualProvider.ClaimToHeaders[i]
					assert.Equal(t, expectedClaim.ClaimName, actualClaim.ClaimName)
					assert.Equal(t, expectedClaim.HeaderName, actualClaim.HeaderName)
				}

				// Check token source
				if expectedProvider.FromHeaders != nil {
					assert.Equal(t, len(expectedProvider.FromHeaders), len(actualProvider.FromHeaders))
					for i, expectedHeader := range expectedProvider.FromHeaders {
						actualHeader := actualProvider.FromHeaders[i]
						assert.Equal(t, expectedHeader.Name, actualHeader.Name)
						assert.Equal(t, expectedHeader.ValuePrefix, actualHeader.ValuePrefix)
					}
				}
				assert.Equal(t, expectedProvider.FromParams, actualProvider.FromParams)

				// Check JWKS source
				if expectedProvider.JwksSourceSpecifier != nil {
					assert.NotNil(t, actualProvider.JwksSourceSpecifier)
					expectedJwks := expectedProvider.JwksSourceSpecifier.(*jwtauthnv3.JwtProvider_LocalJwks)
					actualJwks := actualProvider.JwksSourceSpecifier.(*jwtauthnv3.JwtProvider_LocalJwks)
					assert.NotNil(t, expectedJwks)
					assert.NotNil(t, actualJwks)
					assert.NotNil(t, actualJwks.LocalJwks)
				}
			}
		})
	}
}

func TestResolveJwtProvidersWithValidationMode(t *testing.T) {
	tests := []struct {
		name string
		jwt  *kgateway.JWT
		// expectedNonStrict is the JwtRequirement arm OR-ed onto the provider requirements:
		// "" (strict), "allowMissing", or "allowMissingOrFailed".
		expectedNonStrict string
	}{
		{
			name: "strict mode (nil validation mode)",
			jwt: &kgateway.JWT{
				ValidationMode: nil,
				Providers: []kgateway.NamedJWTProvider{
					{
						Name: "test-provider",
						JWTProvider: kgateway.JWTProvider{
							Issuer: "test-issuer",
							JWKS: kgateway.JWKS{
								LocalJWKS: &kgateway.LocalJWKS{
									Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
								},
							},
						},
					},
				},
			},
			expectedNonStrict: "",
		},
		{
			name: "allow missing mode",
			jwt: &kgateway.JWT{
				ValidationMode: new(kgateway.ValidationModeAllowMissing),
				Providers: []kgateway.NamedJWTProvider{
					{
						Name: "test-provider",
						JWTProvider: kgateway.JWTProvider{
							Issuer: "test-issuer",
							JWKS: kgateway.JWKS{
								LocalJWKS: &kgateway.LocalJWKS{
									Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
								},
							},
						},
					},
				},
			},
			expectedNonStrict: "allowMissing",
		},
		{
			name: "allow missing mode with multiple providers",
			jwt: &kgateway.JWT{
				ValidationMode: new(kgateway.ValidationModeAllowMissing),
				Providers: []kgateway.NamedJWTProvider{
					{
						Name: "provider1",
						JWTProvider: kgateway.JWTProvider{
							Issuer: "test-issuer-1",
							JWKS: kgateway.JWKS{
								LocalJWKS: &kgateway.LocalJWKS{
									Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key-1","use":"sig","alg":"RS256","n":"test-n-1","e":"AQAB"}]}`),
								},
							},
						},
					},
					{
						Name: "provider2",
						JWTProvider: kgateway.JWTProvider{
							Issuer: "test-issuer-2",
							JWKS: kgateway.JWKS{
								LocalJWKS: &kgateway.LocalJWKS{
									Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key-2","use":"sig","alg":"RS256","n":"test-n-2","e":"AQAB"}]}`),
								},
							},
						},
					},
				},
			},
			expectedNonStrict: "allowMissing",
		},
		{
			name: "allow missing or failed mode",
			jwt: &kgateway.JWT{
				ValidationMode: new(kgateway.ValidationModeAllowMissingOrFailed),
				Providers: []kgateway.NamedJWTProvider{
					{
						Name: "test-provider",
						JWTProvider: kgateway.JWTProvider{
							Issuer: "test-issuer",
							JWKS: kgateway.JWKS{
								LocalJWKS: &kgateway.LocalJWKS{
									Inline: new(`{"keys":[{"kty":"RSA","kid":"test-key","use":"sig","alg":"RS256","n":"test-n","e":"AQAB"}]}`),
								},
							},
						},
					},
				},
			},
			expectedNonStrict: "allowMissingOrFailed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, err := resolveJwtProviders(nil, nil, nil, ir.ObjectSource{Namespace: "test-ns", Name: "test-ext"}, tt.jwt)
			require.NoError(t, err)
			assert.NotNil(t, config)
			assert.NotNil(t, config.RequirementMap)

			requirementsName := "test-ext_test-ns_requirements"
			req, ok := config.RequirementMap[requirementsName]
			require.True(t, ok, "requirements not found in map")

			if tt.expectedNonStrict != "" {
				// Non-strict modes OR an extra arm onto the provider requirements
				assert.NotNil(t, req.GetRequiresAny())
			}
			assert.Equal(t, tt.expectedNonStrict, nonStrictArm(req), "unexpected non-strict requirement")
		})
	}
}

type fakeBackendResolver struct {
	backend *ir.BackendObjectIR
	err     error
}

func (f *fakeBackendResolver) GetBackendFromRef(krtctx krt.HandlerContext, src ir.ObjectSource, ref gwv1.BackendObjectReference) (*ir.BackendObjectIR, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.backend, nil
}

func TestTranslateJwksRemote(t *testing.T) {
	makeBackendRef := func(name, namespace string, portNumber int32) gwv1.BackendObjectReference {
		ns := gwv1.Namespace(namespace)
		port := gwv1.PortNumber(portNumber)
		return gwv1.BackendObjectReference{
			Name:      gwv1.ObjectName(name),
			Namespace: &ns,
			Port:      &port,
		}
	}

	t.Run("success", func(t *testing.T) {
		t.Parallel()
		backendVal := ir.NewBackendObjectIR(ir.ObjectSource{
			Kind:      "Service",
			Namespace: "backend-ns",
			Name:      "backend",
		}, 8443, "", "svc")
		backend := &backendVal
		resolver := &fakeBackendResolver{backend: backend}
		out := &jwtauthnv3.JwtProvider{}
		cacheDuration := metav1.Duration{Duration: time.Minute}

		err := translateJwks(
			nil,
			kgateway.JWKS{
				RemoteJWKS: &kgateway.RemoteJWKS{
					URL:           "https://example.com/jwks",
					BackendRef:    makeBackendRef("backend", "backend-ns", 8443),
					CacheDuration: &cacheDuration,
				},
			},
			out,
			nil,
			resolver,
			ir.ObjectSource{Namespace: "ext-ns"},
		)
		require.NoError(t, err)

		remote, ok := out.JwksSourceSpecifier.(*jwtauthnv3.JwtProvider_RemoteJwks)
		require.True(t, ok, "expected remote jwks config to be set")
		assert.Equal(t, "https://example.com/jwks", remote.RemoteJwks.GetHttpUri().GetUri())
		assert.Equal(t, backend.ClusterName(), remote.RemoteJwks.GetHttpUri().GetCluster())
		require.NotNil(t, remote.RemoteJwks.GetCacheDuration())
		assert.Equal(t, time.Minute, remote.RemoteJwks.GetCacheDuration().AsDuration())
		require.NotNil(t, remote.RemoteJwks.GetHttpUri().GetTimeout())
		assert.Equal(t, int64(5), remote.RemoteJwks.GetHttpUri().GetTimeout().GetSeconds())
	})

	t.Run("async fetch and retry policy", func(t *testing.T) {
		t.Parallel()
		backendVal := ir.NewBackendObjectIR(ir.ObjectSource{
			Kind:      "Service",
			Namespace: "backend-ns",
			Name:      "backend",
		}, 8443, "", "svc")
		backend := &backendVal
		resolver := &fakeBackendResolver{backend: backend}
		out := &jwtauthnv3.JwtProvider{}

		err := translateJwks(
			nil,
			kgateway.JWKS{
				RemoteJWKS: &kgateway.RemoteJWKS{
					URL:        "https://example.com/jwks",
					BackendRef: makeBackendRef("backend", "backend-ns", 8443),
					AsyncFetch: &kgateway.JWKSAsyncFetch{
						FastListener:          new(true),
						FailedRefetchDuration: &metav1.Duration{Duration: 10 * time.Second},
					},
					RetryPolicy: &kgateway.JWKSRetryPolicy{
						NumRetries: new(int32(3)),
						BackOff: &kgateway.JWKSRetryBackOff{
							BaseInterval: metav1.Duration{Duration: time.Second},
							MaxInterval:  &metav1.Duration{Duration: 30 * time.Second},
						},
					},
				},
			},
			out,
			nil,
			resolver,
			ir.ObjectSource{Namespace: "ext-ns"},
		)
		require.NoError(t, err)

		remote, ok := out.JwksSourceSpecifier.(*jwtauthnv3.JwtProvider_RemoteJwks)
		require.True(t, ok, "expected remote jwks config to be set")

		asyncFetch := remote.RemoteJwks.GetAsyncFetch()
		require.NotNil(t, asyncFetch, "expected async fetch to be set")
		assert.True(t, asyncFetch.GetFastListener())
		assert.Equal(t, 10*time.Second, asyncFetch.GetFailedRefetchDuration().AsDuration())

		retryPolicy := remote.RemoteJwks.GetRetryPolicy()
		require.NotNil(t, retryPolicy, "expected retry policy to be set")
		assert.Equal(t, uint32(3), retryPolicy.GetNumRetries().GetValue())
		require.NotNil(t, retryPolicy.GetRetryBackOff(), "expected retry backoff to be set")
		assert.Equal(t, time.Second, retryPolicy.GetRetryBackOff().GetBaseInterval().AsDuration())
		assert.Equal(t, 30*time.Second, retryPolicy.GetRetryBackOff().GetMaxInterval().AsDuration())
	})

	t.Run("custom timeout", func(t *testing.T) {
		t.Parallel()
		backendVal := ir.NewBackendObjectIR(ir.ObjectSource{
			Kind:      "Service",
			Namespace: "backend-ns",
			Name:      "backend",
		}, 8443, "", "svc")
		backend := &backendVal
		resolver := &fakeBackendResolver{backend: backend}
		out := &jwtauthnv3.JwtProvider{}

		err := translateJwks(
			nil,
			kgateway.JWKS{
				RemoteJWKS: &kgateway.RemoteJWKS{
					URL:        "https://example.com/jwks",
					BackendRef: makeBackendRef("backend", "backend-ns", 8443),
					Timeout:    &metav1.Duration{Duration: 10 * time.Second}, // Custom 10s timeout
				},
			},
			out,
			nil,
			resolver,
			ir.ObjectSource{Namespace: "ext-ns"},
		)
		require.NoError(t, err)

		remote, ok := out.JwksSourceSpecifier.(*jwtauthnv3.JwtProvider_RemoteJwks)
		require.True(t, ok, "expected remote jwks config to be set")

		// Verify the timeout was overridden to 10 seconds
		require.NotNil(t, remote.RemoteJwks.GetHttpUri().GetTimeout())
		assert.Equal(t, int64(10), remote.RemoteJwks.GetHttpUri().GetTimeout().GetSeconds())
	})

	t.Run("missing backend ref errors", func(t *testing.T) {
		t.Parallel()
		resolver := &fakeBackendResolver{err: errors.New("backend missing")}
		out := &jwtauthnv3.JwtProvider{}

		err := translateJwks(
			nil,
			kgateway.JWKS{
				RemoteJWKS: &kgateway.RemoteJWKS{
					URL:        "https://example.com/jwks",
					BackendRef: makeBackendRef("backend", "backend-ns", 80),
				},
			},
			out,
			nil,
			resolver,
			ir.ObjectSource{Namespace: "ext-ns"},
		)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "remote jwks: unresolved backend ref")
	})
}

func TestHttpFiltersJwt(t *testing.T) {
	t.Run("adds jwt filter and auth-enabled filter to chain", func(t *testing.T) {
		plugin := &trafficPolicyPluginGwPass{
			enableAuthMetadata: true,
			jwtPerProvider: ProviderNeededMap{
				Providers: map[string][]Provider{
					"test-filter-chain": {
						{
							Name: "test-jwt",
							Extension: &TrafficPolicyGatewayExtensionIR{
								Name: "test-jwt",
								Jwt:  &envoymatchingv3.ExtensionWithMatcher{},
							},
						},
					},
				},
			},
		}
		fcc := ir.FilterChainCommon{FilterChainName: "test-filter-chain"}

		httpFilters, err := plugin.HttpFilters(ir.HttpFiltersContext{}, fcc)

		require.NoError(t, err)
		require.NotNil(t, httpFilters)
		// global disable filter, auth-enabled metadata filter, then jwt filter
		assert.Equal(t, 3, len(httpFilters))
		assert.Equal(t, jwtGlobalDisableFilterName, httpFilters[0].Filter.GetName())
		assert.Equal(t, filters.BeforeStage(filters.FaultStage), httpFilters[0].Stage)
		assert.Equal(t, JwtEnabledFilterName, httpFilters[1].Filter.GetName())
		assert.Equal(t, filters.AfterStage(filters.AuthNStage), httpFilters[1].Stage)
		assert.Equal(t, jwtFilterName("test-jwt"), httpFilters[2].Filter.GetName())
		assert.Equal(t, filters.DuringStage(filters.AuthNStage), httpFilters[2].Stage)
	})
}

func TestJwtPolicyPlugin(t *testing.T) {
	t.Run("applies jwt configuration to route", func(t *testing.T) {
		// Setup
		plugin := &trafficPolicyPluginGwPass{enableAuthMetadata: true}
		policy := &TrafficPolicy{
			spec: trafficPolicySpecIr{
				jwt: &jwtIr{
					perProviderConfig: []*perProviderJwtConfig{
						{
							provider: &TrafficPolicyGatewayExtensionIR{
								Name: "test-jwt",
								Jwt:  &envoymatchingv3.ExtensionWithMatcher{},
							},
							perRouteConfig: &jwtauthnv3.PerRouteConfig{
								RequirementSpecifier: &jwtauthnv3.PerRouteConfig_RequirementName{
									RequirementName: "test-jwt",
								},
							},
						},
					},
				},
			},
		}
		pCtx := &ir.RouteContext{
			Policy: policy,
		}
		outputRoute := &envoyroutev3.Route{}

		// Execute
		err := plugin.ApplyForRoute(pCtx, outputRoute)

		// Verify
		require.NoError(t, err)
		require.NotNil(t, pCtx.TypedFilterConfig)
		jwtConfig, ok := pCtx.TypedFilterConfig[jwtFilterName("test-jwt")]
		assert.True(t, ok)
		assert.NotNil(t, jwtConfig)
		assert.Empty(t, pCtx.TypedFilterConfig[jwtGlobalDisableFilterName])
		assert.NotEmpty(t, pCtx.TypedFilterConfig[JwtEnabledFilterName])
		assert.Contains(t, fmt.Sprintf("%s", pCtx.TypedFilterConfig[JwtEnabledFilterName]),
			`\"key\":\"auth_succeeded\",\"value\":{\"stringValue\":\"true\"}}`, "jwt_enabled must set dynamic metadata")
	})

	t.Run("handles disabled jwt configuration", func(t *testing.T) {
		// Setup
		plugin := &trafficPolicyPluginGwPass{enableAuthMetadata: true}
		policy := &TrafficPolicy{
			spec: trafficPolicySpecIr{
				jwt: &jwtIr{
					disableAllProviders: true,
				},
			},
		}
		pCtx := &ir.RouteContext{
			Policy: policy,
		}
		outputRoute := &envoyroutev3.Route{}

		// Execute
		err := plugin.ApplyForRoute(pCtx, outputRoute)

		// Verify
		require.NoError(t, err)
		assert.NotNil(t, pCtx.TypedFilterConfig, pCtx)
		assert.NotEmpty(t, pCtx.TypedFilterConfig[jwtGlobalDisableFilterName])
		assert.NotEmpty(t, pCtx.TypedFilterConfig[JwtEnabledFilterName])
		assert.NotContains(t, fmt.Sprintf("%s", pCtx.TypedFilterConfig[JwtEnabledFilterName]), AuthSucceededMetadataKey, "jwt_enabled must not set dynamic metadata if the policy is disabled at the route level")
	})
}
