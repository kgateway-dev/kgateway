package trafficpolicy

import (
	"fmt"
	"strings"
	"testing"

	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	envoyoauth2v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/oauth2/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	kgwv1a1 "github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/filters"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestBuildOAuth2JWTConfig(t *testing.T) {
	makeBackend := func(name string) *ir.BackendObjectIR {
		b := ir.NewBackendObjectIR(ir.ObjectSource{
			Namespace: "default",
			Name:      name,
			Kind:      "Backend",
		}, 443, "", "")
		return &b
	}
	cookieNames := &envoyoauth2v3.OAuth2Credentials_CookieNames{
		BearerToken: "AccessToken-abc",
		IdToken:     "IdToken-abc",
	}

	t.Run("uses provided jwksBackend cluster for RemoteJwks", func(t *testing.T) {
		jwksBackend := makeBackend("jwks-backend")
		ext := &ir.GatewayExtension{
			OAuth2: &kgwv1a1.OAuth2Provider{
				JWT: &kgwv1a1.OAuth2JWTConfig{
					AccessToken: &kgwv1a1.OAuth2JWTProcessingConfig{},
				},
			},
		}

		jwtCfg, err := buildOAuth2JWTConfig(ext, "https://example.com/jwks.json", cookieNames, jwksBackend)

		require.NoError(t, err)
		require.NotNil(t, jwtCfg)
		provider := jwtCfg.Providers[oauthJWTAccessTokenProvider]
		require.NotNil(t, provider)
		assert.Equal(t, jwksBackend.ClusterName(), provider.GetRemoteJwks().GetHttpUri().GetCluster())
	})

	t.Run("jwksBackend cluster is independent of primary backend", func(t *testing.T) {
		primaryBackend := makeBackend("primary-backend")
		jwksBackend := makeBackend("jwks-backend")
		require.NotEqual(t, primaryBackend.ClusterName(), jwksBackend.ClusterName())

		ext := &ir.GatewayExtension{
			OAuth2: &kgwv1a1.OAuth2Provider{
				JWT: &kgwv1a1.OAuth2JWTConfig{
					AccessToken: &kgwv1a1.OAuth2JWTProcessingConfig{},
				},
			},
		}

		jwtCfg, err := buildOAuth2JWTConfig(ext, "https://example.com/jwks.json", cookieNames, jwksBackend)

		require.NoError(t, err)
		provider := jwtCfg.Providers[oauthJWTAccessTokenProvider]
		cluster := provider.GetRemoteJwks().GetHttpUri().GetCluster()
		assert.Equal(t, jwksBackend.ClusterName(), cluster)
		assert.NotEqual(t, primaryBackend.ClusterName(), cluster)
	})
}

func TestRedirectPath(t *testing.T) {
	tests := []struct {
		uri     string
		want    string
		wantErr string
	}{
		{
			uri:  defaultRedictURI,
			want: "/oauth2/redirect",
		},
		{
			uri:  "https://foo.com/bar/baz",
			want: "/bar/baz",
		},
		{
			uri:     "foo.com/bar/baz",
			want:    "",
			wantErr: "missing scheme",
		},
		{
			uri:     "https://foo.com/",
			want:    "",
			wantErr: "missing path",
		},
	}
	for _, tt := range tests {
		t.Run(tt.uri, func(t *testing.T) {
			a := assert.New(t)
			path, err := parseRedirectPath(tt.uri)
			a.Equal(tt.want, path)
			if tt.wantErr != "" {
				a.ErrorContains(err, tt.wantErr)
			} else {
				a.NoError(err)
			}
		})
	}
}

func TestHttpFiltersOAuth2(t *testing.T) {
	t.Run("adds oauth2 filter and auth-enabled filter to chain", func(t *testing.T) {
		plugin := &trafficPolicyPluginGwPass{
			enableAuthMetadata: true,
			oauth2PerProvider: ProviderNeededMap{
				Providers: map[string][]Provider{
					"test-filter-chain": {
						{
							Name: "test-oauth2",
							Extension: &TrafficPolicyGatewayExtensionIR{
								Name: "test-oauth2",
								OAuth2: &oauthPerProviderConfig{
									cfg: &envoyoauth2v3.OAuth2{},
								},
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
		// auth-enabled metadata filter followed by oauth2 filter
		assert.Equal(t, 2, len(httpFilters))
		assert.Equal(t, OauthEnabledFilterName, httpFilters[0].Filter.GetName())
		assert.Equal(t, filters.AfterStage(filters.AuthNStage), httpFilters[0].Stage)
		assert.Equal(t, oauthFilterName("test-oauth2"), httpFilters[1].Filter.GetName())
		assert.Equal(t, filters.BeforeStage(filters.AuthNStage), httpFilters[1].Stage)
	})
}

func TestOAuth2PolicyPlugin(t *testing.T) {
	t.Run("applies oauth2 configuration to route", func(t *testing.T) {
		// Setup
		plugin := &trafficPolicyPluginGwPass{enableAuthMetadata: true}
		policy := &TrafficPolicy{
			spec: trafficPolicySpecIr{
				oauth2: &oauthIR{
					oauthPerProviderConfig: &oauthPerProviderConfig{
						cfg: &envoyoauth2v3.OAuth2{},
					},
					source: &TrafficPolicyGatewayExtensionIR{
						Name: "test-oauth2",
						OAuth2: &oauthPerProviderConfig{
							cfg: &envoyoauth2v3.OAuth2{},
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
		oauthConfig, ok := pCtx.TypedFilterConfig[oauthFilterName("test-oauth2")]
		assert.True(t, ok)
		assert.NotNil(t, oauthConfig)
		assert.NotEmpty(t, pCtx.TypedFilterConfig[OauthEnabledFilterName])
		assert.Contains(t, fmt.Sprintf("%s", pCtx.TypedFilterConfig[OauthEnabledFilterName]),
			`\"key\":\"auth_succeeded\",\"value\":{\"stringValue\":\"true\"}}`, "oauth2_enabled must set dynamic metadata")
	})
}

func TestBuildOAuth2CookieConfigs(t *testing.T) {
	lax := kgwv1a1.OAuth2CookieSameSiteLax
	flowOnly := func(path string) *envoyoauth2v3.CookieConfigs {
		return &envoyoauth2v3.CookieConfigs{
			OauthNonceCookieConfig:   &envoyoauth2v3.CookieConfig{Path: path},
			CodeVerifierCookieConfig: &envoyoauth2v3.CookieConfig{Path: path},
		}
	}
	strict := kgwv1a1.OAuth2CookieSameSiteStrict
	none := kgwv1a1.OAuth2CookieSameSiteNone
	withSameSite := func(sameSite envoyoauth2v3.CookieConfig_SameSite, flowPath string) *envoyoauth2v3.CookieConfigs {
		return &envoyoauth2v3.CookieConfigs{
			BearerTokenCookieConfig:  &envoyoauth2v3.CookieConfig{SameSite: sameSite},
			IdTokenCookieConfig:      &envoyoauth2v3.CookieConfig{SameSite: sameSite},
			OauthHmacCookieConfig:    &envoyoauth2v3.CookieConfig{SameSite: sameSite},
			OauthExpiresCookieConfig: &envoyoauth2v3.CookieConfig{SameSite: sameSite},
			RefreshTokenCookieConfig: &envoyoauth2v3.CookieConfig{SameSite: sameSite},
			OauthNonceCookieConfig:   &envoyoauth2v3.CookieConfig{SameSite: sameSite, Path: flowPath},
			CodeVerifierCookieConfig: &envoyoauth2v3.CookieConfig{SameSite: sameSite, Path: flowPath},
		}
	}
	longPath := "/" + strings.Repeat("a", maxCookiePathBytes-1)
	tests := []struct {
		name         string
		cookies      *kgwv1a1.OAuth2CookieConfig
		redirectPath string
		want         *envoyoauth2v3.CookieConfigs
	}{
		{
			name:         "flow cookies are scoped to the default redirect path",
			redirectPath: "/oauth2/redirect",
			want:         flowOnly("/oauth2/redirect"),
		},
		{
			name:         "flow cookies are scoped to a custom redirect path",
			cookies:      &kgwv1a1.OAuth2CookieConfig{},
			redirectPath: "/auth/callback",
			want:         flowOnly("/auth/callback"),
		},
		{
			name:         "query string is not part of the cookie path",
			redirectPath: "/auth/callback?x=1",
			want:         flowOnly("/auth/callback"),
		},
		{
			name:         "sameSite applies to all cookies and the path only to flow cookies",
			cookies:      &kgwv1a1.OAuth2CookieConfig{SameSite: &lax},
			redirectPath: "/oauth2/redirect",
			want:         withSameSite(envoyoauth2v3.CookieConfig_LAX, "/oauth2/redirect"),
		},
		{
			name:         "sameSite strict applies to all cookies and the path only to flow cookies",
			cookies:      &kgwv1a1.OAuth2CookieConfig{SameSite: &strict},
			redirectPath: "/oauth2/redirect",
			want:         withSameSite(envoyoauth2v3.CookieConfig_STRICT, "/oauth2/redirect"),
		},
		{
			name:         "sameSite none applies to all cookies and the path only to flow cookies",
			cookies:      &kgwv1a1.OAuth2CookieConfig{SameSite: &none},
			redirectPath: "/oauth2/redirect",
			want:         withSameSite(envoyoauth2v3.CookieConfig_NONE, "/oauth2/redirect"),
		},
		{
			name:         "sameSite with an unusable path leaves the flow path empty",
			cookies:      &kgwv1a1.OAuth2CookieConfig{SameSite: &strict},
			redirectPath: "/auth;callback",
			want:         withSameSite(envoyoauth2v3.CookieConfig_STRICT, ""),
		},
		{
			name:         "a path of exactly the maximum length is kept",
			redirectPath: longPath,
			want:         flowOnly(longPath),
		},
		{
			name:         "a path over the maximum length is left unset",
			redirectPath: longPath + "a",
			want:         nil,
		},
		{
			name:         "fragment is not part of the cookie path",
			redirectPath: "/auth/callback#x",
			want:         flowOnly("/auth/callback"),
		},
		{
			name:         "a path Envoy rejects on a cookie is left unset",
			redirectPath: "/auth;callback",
			want:         nil,
		},
		{
			name:         "a path with a format specifier is left unset",
			redirectPath: "/%REQ(x-path)%",
			want:         nil,
		},
		{
			name:         "a percent-encoded path is left unset",
			redirectPath: "/a%20b",
			want:         nil,
		},
		{
			name:         "a path with a space is left unset",
			redirectPath: "/a b",
			want:         nil,
		},
		{
			name:         "a rejected path keeps the sameSite config",
			cookies:      &kgwv1a1.OAuth2CookieConfig{SameSite: &lax},
			redirectPath: "/a,b",
			want: &envoyoauth2v3.CookieConfigs{
				BearerTokenCookieConfig:  &envoyoauth2v3.CookieConfig{SameSite: envoyoauth2v3.CookieConfig_LAX},
				IdTokenCookieConfig:      &envoyoauth2v3.CookieConfig{SameSite: envoyoauth2v3.CookieConfig_LAX},
				OauthHmacCookieConfig:    &envoyoauth2v3.CookieConfig{SameSite: envoyoauth2v3.CookieConfig_LAX},
				OauthExpiresCookieConfig: &envoyoauth2v3.CookieConfig{SameSite: envoyoauth2v3.CookieConfig_LAX},
				RefreshTokenCookieConfig: &envoyoauth2v3.CookieConfig{SameSite: envoyoauth2v3.CookieConfig_LAX},
				OauthNonceCookieConfig:   &envoyoauth2v3.CookieConfig{SameSite: envoyoauth2v3.CookieConfig_LAX},
				CodeVerifierCookieConfig: &envoyoauth2v3.CookieConfig{SameSite: envoyoauth2v3.CookieConfig_LAX},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildOAuth2CookieConfigs(tt.cookies, tt.redirectPath)
			if tt.want == nil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.True(t, proto.Equal(tt.want, got), "got %v, want %v", got, tt.want)
			require.NoError(t, got.ValidateAll())
		})
	}
}
