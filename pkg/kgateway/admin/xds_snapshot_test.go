package admin

import (
	"testing"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoyendpointv3 "github.com/envoyproxy/go-control-plane/envoy/config/endpoint/v3"
	envoylistenerv3 "github.com/envoyproxy/go-control-plane/envoy/config/listener/v3"
	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	envoy_aws_common_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/common/aws/v3"
	envoyapikeyauthv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/api_key_auth/v3"
	envoy_request_signing_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/aws_request_signing/v3"
	envoy_basic_auth_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/basic_auth/v3"
	envoy_hcm "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	envoy_upstreams_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/upstreams/http/v3"
	"github.com/envoyproxy/go-control-plane/pkg/cache/types"
	"github.com/envoyproxy/go-control-plane/pkg/cache/v3"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
)

func TestRedactSecrets(t *testing.T) {
	testCases := []struct {
		name string
		in   *cache.Snapshot
		want *cache.Snapshot
	}{
		{
			name: "nil snapshot",
			in:   nil,
			want: nil,
		},
		{
			name: "secret data is redacted",
			in: &cache.Snapshot{
				// Index by the named response-type constants: their numeric
				// values shift whenever go-control-plane adds a type.
				Resources: [types.UnknownType]cache.Resources{
					types.Cluster: {
						Version: "cluster1",
						Items: map[string]types.ResourceWithTTL{
							"cluster1": {
								Resource: &envoyclusterv3.Cluster{
									Name: "cluster1",
								},
							},
						},
					},
					types.Endpoint: {
						Version: "endpoint1",
						Items: map[string]types.ResourceWithTTL{
							"endpoint1": {
								Resource: &envoyendpointv3.ClusterLoadAssignment{
									ClusterName: "cluster1",
								},
							},
						},
					},
					types.Listener: {
						Version: "listener",
					},
					types.Route: {
						Version: "route",
					},
					types.ScopedRoute: {
						Version: "scopedroute",
					},
					types.VirtualHost: {
						Version: "virtualhost",
					},
					types.Secret: {
						Version: "secret1",
						Items: map[string]types.ResourceWithTTL{
							"secret-foo": {
								Resource: &envoytlsv3.Secret{
									Name: "secret-foo",
									Type: &envoytlsv3.Secret_GenericSecret{
										GenericSecret: &envoytlsv3.GenericSecret{
											Secret: &envoycorev3.DataSource{
												Specifier: &envoycorev3.DataSource_InlineBytes{
													InlineBytes: []byte("secret-data"),
												},
											},
										},
									},
								},
							},
							"secret-bar": {
								Resource: &envoytlsv3.Secret{
									Name: "secret-bar",
									Type: &envoytlsv3.Secret_GenericSecret{
										GenericSecret: &envoytlsv3.GenericSecret{
											Secret: &envoycorev3.DataSource{
												Specifier: &envoycorev3.DataSource_InlineString{
													InlineString: "secret-data",
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want: &cache.Snapshot{
				Resources: [types.UnknownType]cache.Resources{
					types.Cluster: {
						Version: "cluster1",
						Items: map[string]types.ResourceWithTTL{
							"cluster1": {
								Resource: &envoyclusterv3.Cluster{
									Name: "cluster1",
								},
							},
						},
					},
					types.Endpoint: {
						Version: "endpoint1",
						Items: map[string]types.ResourceWithTTL{
							"endpoint1": {
								Resource: &envoyendpointv3.ClusterLoadAssignment{
									ClusterName: "cluster1",
								},
							},
						},
					},
					types.Listener: {
						Version: "listener",
					},
					types.Route: {
						Version: "route",
					},
					types.ScopedRoute: {
						Version: "scopedroute",
					},
					types.VirtualHost: {
						Version: "virtualhost",
					},
					types.Secret: {
						Version: "secret1",
						Items: map[string]types.ResourceWithTTL{
							"secret-foo": {
								Resource: &envoytlsv3.Secret{
									Name: "secret-foo",
								},
							},
							"secret-bar": {
								Resource: &envoytlsv3.Secret{
									Name: "secret-bar",
								},
							},
						},
					},
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			r := require.New(t)
			got := redactSecrets(tc.in)
			diff := cmp.Diff(tc.want, got, protocmp.Transform())
			r.Empty(diff)
		})
	}
}

func TestRedactSecrets_InlineCredentials(t *testing.T) {
	mustAny := func(msg proto.Message) *anypb.Any {
		a, err := utils.MessageToAny(msg)
		require.NoError(t, err)
		return a
	}

	origCluster := &envoyclusterv3.Cluster{
		Name: "lambda-cluster",
		TypedExtensionProtocolOptions: map[string]*anypb.Any{
			"envoy.extensions.upstreams.http.v3.HttpProtocolOptions": mustAny(&envoy_upstreams_v3.HttpProtocolOptions{
				HttpFilters: []*envoy_hcm.HttpFilter{
					{
						Name: "envoy.filters.http.aws_request_signing",
						ConfigType: &envoy_hcm.HttpFilter_TypedConfig{
							TypedConfig: mustAny(&envoy_request_signing_v3.AwsRequestSigning{
								ServiceName: "lambda",
								Region:      "us-east-1",
								CredentialProvider: &envoy_aws_common_v3.AwsCredentialProvider{
									InlineCredential: &envoy_aws_common_v3.InlineCredentialProvider{
										AccessKeyId:     "AKIAEXAMPLE",
										SecretAccessKey: "super-secret-aws-key",
										SessionToken:    "session-tok",
									},
								},
							}),
						},
					},
				},
			}),
		},
	}

	origRoute := &envoyroutev3.RouteConfiguration{
		Name: "route-1",
		VirtualHosts: []*envoyroutev3.VirtualHost{
			{
				Name: "vh-1",
				TypedPerFilterConfig: map[string]*anypb.Any{
					"envoy.filters.http.api_key_auth": mustAny(&envoyapikeyauthv3.ApiKeyAuthPerRoute{
						Credentials: []*envoyapikeyauthv3.Credential{
							{Client: "alice", Key: "secret-api-key"},
						},
					}),
				},
				Routes: []*envoyroutev3.Route{
					{
						Name: "r-1",
						TypedPerFilterConfig: map[string]*anypb.Any{
							"envoy.filters.http.basic_auth": mustAny(&envoyroutev3.FilterConfig{
								Config: mustAny(&envoy_basic_auth_v3.BasicAuthPerRoute{
									Users: &envoycorev3.DataSource{
										Specifier: &envoycorev3.DataSource_InlineString{
											InlineString: "alice:{SHA}hash",
										},
									},
								}),
							}),
						},
					},
				},
			},
		},
	}

	origListener := &envoylistenerv3.Listener{
		Name: "listener-1",
		FilterChains: []*envoylistenerv3.FilterChain{
			{
				Filters: []*envoylistenerv3.Filter{
					{
						Name: "envoy.filters.network.http_connection_manager",
						ConfigType: &envoylistenerv3.Filter_TypedConfig{
							TypedConfig: mustAny(&envoy_hcm.HttpConnectionManager{
								HttpFilters: []*envoy_hcm.HttpFilter{
									{
										Name: "envoy.filters.http.api_key_auth",
										ConfigType: &envoy_hcm.HttpFilter_TypedConfig{
											TypedConfig: mustAny(&envoyapikeyauthv3.ApiKeyAuth{
												Credentials: []*envoyapikeyauthv3.Credential{
													{Client: "bob", Key: "listener-api-key"},
												},
											}),
										},
									},
									{
										Name: "envoy.filters.http.basic_auth",
										ConfigType: &envoy_hcm.HttpFilter_TypedConfig{
											TypedConfig: mustAny(&envoy_basic_auth_v3.BasicAuth{
												Users: &envoycorev3.DataSource{
													Specifier: &envoycorev3.DataSource_InlineBytes{
														InlineBytes: []byte("bob:{SHA}hash"),
													},
												},
											}),
										},
									},
								},
							}),
						},
					},
				},
			},
		},
	}

	// Intentionally leave types.Secret empty to verify redaction still runs.
	in := &cache.Snapshot{
		Resources: [types.UnknownType]cache.Resources{
			types.Cluster: {
				Version: "c1",
				Items: map[string]types.ResourceWithTTL{
					"lambda-cluster": {Resource: origCluster},
				},
			},
			types.Route: {
				Version: "r1",
				Items: map[string]types.ResourceWithTTL{
					"route-1": {Resource: origRoute},
				},
			},
			types.Listener: {
				Version: "l1",
				Items: map[string]types.ResourceWithTTL{
					"listener-1": {Resource: origListener},
				},
			},
		},
	}

	got := redactSecrets(in)
	require.NotSame(t, in, got)

	// Verify AWS signing credentials were redacted in the returned cluster.
	gotCluster, ok := got.Resources[types.Cluster].Items["lambda-cluster"].Resource.(*envoyclusterv3.Cluster)
	require.True(t, ok)
	var gotHTTPPO envoy_upstreams_v3.HttpProtocolOptions
	require.NoError(t, gotCluster.TypedExtensionProtocolOptions["envoy.extensions.upstreams.http.v3.HttpProtocolOptions"].UnmarshalTo(&gotHTTPPO))
	var gotAWS envoy_request_signing_v3.AwsRequestSigning
	require.NoError(t, gotHTTPPO.HttpFilters[0].GetTypedConfig().UnmarshalTo(&gotAWS))
	require.Empty(t, gotAWS.GetCredentialProvider().GetInlineCredential().GetAccessKeyId())
	require.Empty(t, gotAWS.GetCredentialProvider().GetInlineCredential().GetSecretAccessKey())
	require.Empty(t, gotAWS.GetCredentialProvider().GetInlineCredential().GetSessionToken())
	require.Equal(t, "lambda", gotAWS.GetServiceName())

	// Verify API key and BasicAuth credentials were redacted in the returned route.
	gotRoute, ok := got.Resources[types.Route].Items["route-1"].Resource.(*envoyroutev3.RouteConfiguration)
	require.True(t, ok)
	var gotAPIKey envoyapikeyauthv3.ApiKeyAuthPerRoute
	require.NoError(t, gotRoute.VirtualHosts[0].TypedPerFilterConfig["envoy.filters.http.api_key_auth"].UnmarshalTo(&gotAPIKey))
	require.Equal(t, "alice", gotAPIKey.Credentials[0].GetClient())
	require.Empty(t, gotAPIKey.Credentials[0].GetKey())

	var gotFilterCfg envoyroutev3.FilterConfig
	require.NoError(t, gotRoute.VirtualHosts[0].Routes[0].TypedPerFilterConfig["envoy.filters.http.basic_auth"].UnmarshalTo(&gotFilterCfg))
	var gotBasic envoy_basic_auth_v3.BasicAuthPerRoute
	require.NoError(t, gotFilterCfg.Config.UnmarshalTo(&gotBasic))
	require.Empty(t, gotBasic.GetUsers().GetInlineString())

	// Verify Listener HttpConnectionManager filters were redacted.
	gotListener, ok := got.Resources[types.Listener].Items["listener-1"].Resource.(*envoylistenerv3.Listener)
	require.True(t, ok)
	var gotHCM envoy_hcm.HttpConnectionManager
	require.NoError(t, gotListener.FilterChains[0].Filters[0].GetTypedConfig().UnmarshalTo(&gotHCM))
	var gotGlobalAPIKey envoyapikeyauthv3.ApiKeyAuth
	require.NoError(t, gotHCM.HttpFilters[0].GetTypedConfig().UnmarshalTo(&gotGlobalAPIKey))
	require.Empty(t, gotGlobalAPIKey.Credentials[0].GetKey())
	var gotGlobalBasic envoy_basic_auth_v3.BasicAuth
	require.NoError(t, gotHCM.HttpFilters[1].GetTypedConfig().UnmarshalTo(&gotGlobalBasic))
	require.Empty(t, gotGlobalBasic.GetUsers().GetInlineBytes())

	// Verify the original snapshot was not mutated.
	var origHTTPPO envoy_upstreams_v3.HttpProtocolOptions
	require.NoError(t, origCluster.TypedExtensionProtocolOptions["envoy.extensions.upstreams.http.v3.HttpProtocolOptions"].UnmarshalTo(&origHTTPPO))
	var origAWS envoy_request_signing_v3.AwsRequestSigning
	require.NoError(t, origHTTPPO.HttpFilters[0].GetTypedConfig().UnmarshalTo(&origAWS))
	require.Equal(t, "AKIAEXAMPLE", origAWS.GetCredentialProvider().GetInlineCredential().GetAccessKeyId())
}
