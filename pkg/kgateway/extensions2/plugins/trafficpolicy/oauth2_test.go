package trafficpolicy

import (
	"fmt"
	"testing"
	"time"

	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	envoyoauth2v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/oauth2/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
			uri:  "https://foo.com/bar/baz?tenant=blue&next=/home",
			want: "/bar/baz",
		},
		{
			uri:  defaultRedictURI + "?tenant=blue",
			want: "/oauth2/redirect",
		},
		{
			uri:  "https://foo.com/bar%3Fbaz?tenant=blue",
			want: "/bar%3Fbaz",
		},
		{
			uri:  "https://foo.com/bar/baz?",
			want: "/bar/baz",
		},
		{
			uri:     "https://foo.com?next=/home",
			wantErr: "missing path",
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

func TestOAuth2RedirectURIWithQuery(t *testing.T) {
	redirectURI := "https://app.example.com/oauth2/callback?tenant=blue"
	ext := oauth2Extension("default", "sso", "")
	ext.Spec.OAuth2.IssuerURI = nil
	ext.Spec.OAuth2.TokenEndpoint = new(kgwv1a1.HttpsUri("https://idp.example.com/token"))
	ext.Spec.OAuth2.AuthorizationEndpoint = new(kgwv1a1.HttpsUri("https://idp.example.com/auth"))
	ext.Spec.OAuth2.RedirectURI = &redirectURI
	h := newOIDCHarness(t, nil, append(oauth2Namespace("default"), ext)...)

	require.Eventually(t, func() bool {
		out := h.get("default", "sso")
		return out != nil && out.Err == nil && out.OAuth2 != nil
	}, 5*time.Second, 5*time.Millisecond, "extension should produce OAuth2 config")
	cfg := h.get("default", "sso").OAuth2.cfg.GetConfig()
	require.Equal(t, redirectURI, cfg.GetRedirectUri())
	require.Equal(t, "/oauth2/callback", cfg.GetRedirectPathMatcher().GetPath().GetExact())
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
