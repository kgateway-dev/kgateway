package utils_test

import (
	"testing"
	"time"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycommondnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/common/dns/v3"
	envoydnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/dns/v3"
	envoydfpclusterv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/dynamic_forward_proxy/v3"
	envoydfpcommonv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/common/dynamic_forward_proxy/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
)

func customCluster(t *testing.T, name string, cfg proto.Message) *envoyclusterv3.Cluster {
	t.Helper()
	return &envoyclusterv3.Cluster{
		Name: "test",
		ClusterDiscoveryType: &envoyclusterv3.Cluster_ClusterType{
			ClusterType: &envoyclusterv3.Cluster_CustomClusterType{
				Name:        name,
				TypedConfig: utils.MustMessageToAny(cfg),
			},
		},
	}
}

func setV4Only(dnsCluster *envoydnsv3.DnsCluster) {
	dnsCluster.DnsLookupFamily = envoycommondnsv3.DnsLookupFamily_V4_ONLY
}

func TestUpdateDnsClusterConfig(t *testing.T) {
	t.Run("updates a dns cluster and keeps its other fields", func(t *testing.T) {
		cluster := customCluster(t, utils.DnsClusterExtensionName, &envoydnsv3.DnsCluster{
			AllAddressesInSingleEndpoint: true,
		})

		require.NoError(t, utils.UpdateDnsClusterConfig(cluster, setV4Only))

		got := &envoydnsv3.DnsCluster{}
		require.NoError(t, cluster.GetClusterType().GetTypedConfig().UnmarshalTo(got))
		assert.True(t, proto.Equal(&envoydnsv3.DnsCluster{
			AllAddressesInSingleEndpoint: true,
			DnsLookupFamily:              envoycommondnsv3.DnsLookupFamily_V4_ONLY,
		}, got), "got %v", got)
	})

	t.Run("creates the sub-cluster dns config of a dynamic forward proxy cluster", func(t *testing.T) {
		cluster := customCluster(t, utils.DynamicForwardProxyClusterExtensionName, &envoydfpclusterv3.ClusterConfig{
			ClusterImplementationSpecifier: &envoydfpclusterv3.ClusterConfig_SubClustersConfig{
				SubClustersConfig: &envoydfpclusterv3.SubClustersConfig{
					LbPolicy: envoyclusterv3.Cluster_LEAST_REQUEST,
				},
			},
		})

		require.NoError(t, utils.UpdateDnsClusterConfig(cluster, setV4Only))

		got := &envoydfpclusterv3.ClusterConfig{}
		require.NoError(t, cluster.GetClusterType().GetTypedConfig().UnmarshalTo(got))
		assert.True(t, proto.Equal(&envoydfpclusterv3.ClusterConfig{
			ClusterImplementationSpecifier: &envoydfpclusterv3.ClusterConfig_SubClustersConfig{
				SubClustersConfig: &envoydfpclusterv3.SubClustersConfig{
					LbPolicy: envoyclusterv3.Cluster_LEAST_REQUEST,
					DnsClusterConfig: &envoydnsv3.DnsCluster{
						DnsLookupFamily: envoycommondnsv3.DnsLookupFamily_V4_ONLY,
					},
				},
			},
		}, got), "got %v", got)
	})

	t.Run("updates an existing sub-cluster dns config in place", func(t *testing.T) {
		cluster := customCluster(t, utils.DynamicForwardProxyClusterExtensionName, &envoydfpclusterv3.ClusterConfig{
			ClusterImplementationSpecifier: &envoydfpclusterv3.ClusterConfig_SubClustersConfig{
				SubClustersConfig: &envoydfpclusterv3.SubClustersConfig{
					DnsClusterConfig: &envoydnsv3.DnsCluster{
						DnsRefreshRate: durationpb.New(60 * time.Second),
					},
				},
			},
		})

		require.NoError(t, utils.UpdateDnsClusterConfig(cluster, setV4Only))

		got := &envoydfpclusterv3.ClusterConfig{}
		require.NoError(t, cluster.GetClusterType().GetTypedConfig().UnmarshalTo(got))
		dnsCluster := got.GetSubClustersConfig().GetDnsClusterConfig()
		assert.Equal(t, envoycommondnsv3.DnsLookupFamily_V4_ONLY, dnsCluster.GetDnsLookupFamily())
		assert.Equal(t, int64(60), dnsCluster.GetDnsRefreshRate().GetSeconds(), "earlier settings should be kept")
	})

	t.Run("does not mutate the typed config it was given", func(t *testing.T) {
		cluster := customCluster(t, utils.DynamicForwardProxyClusterExtensionName, &envoydfpclusterv3.ClusterConfig{
			ClusterImplementationSpecifier: &envoydfpclusterv3.ClusterConfig_SubClustersConfig{
				SubClustersConfig: &envoydfpclusterv3.SubClustersConfig{},
			},
		})
		shared := cluster.GetClusterType().GetTypedConfig()
		before := proto.Clone(shared).(*anypb.Any)

		require.NoError(t, utils.UpdateDnsClusterConfig(cluster, setV4Only))

		assert.True(t, proto.Equal(before, shared), "an Any shared with an IR must not change")
		assert.NotSame(t, shared, cluster.GetClusterType().GetTypedConfig())
	})

	t.Run("leaves clusters without a dns config alone", func(t *testing.T) {
		for name, cluster := range map[string]*envoyclusterv3.Cluster{
			"eds cluster": {
				Name:                 "test",
				ClusterDiscoveryType: &envoyclusterv3.Cluster_Type{Type: envoyclusterv3.Cluster_EDS},
			},
			"other custom cluster": customCluster(t, "envoy.clusters.aggregate", &envoydnsv3.DnsCluster{}),
			"dynamic forward proxy cluster in dns cache mode": customCluster(t, utils.DynamicForwardProxyClusterExtensionName, &envoydfpclusterv3.ClusterConfig{
				ClusterImplementationSpecifier: &envoydfpclusterv3.ClusterConfig_DnsCacheConfig{
					DnsCacheConfig: &envoydfpcommonv3.DnsCacheConfig{Name: "cache"},
				},
			}),
		} {
			t.Run(name, func(t *testing.T) {
				before := proto.Clone(cluster)
				require.NoError(t, utils.UpdateDnsClusterConfig(cluster, setV4Only))
				assert.True(t, proto.Equal(before, cluster), "cluster should be unchanged")
			})
		}
	})

	t.Run("reports a typed config that does not match the cluster type", func(t *testing.T) {
		cluster := customCluster(t, utils.DynamicForwardProxyClusterExtensionName, &envoydnsv3.DnsCluster{})

		err := utils.UpdateDnsClusterConfig(cluster, setV4Only)
		assert.ErrorContains(t, err, "failed to unpack dynamic forward proxy cluster config")
	})
}
