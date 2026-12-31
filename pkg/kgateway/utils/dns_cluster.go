package utils

import (
	"fmt"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoydnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/dns/v3"
	envoydfpclusterv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/dynamic_forward_proxy/v3"
)

const (
	// DnsClusterExtensionName is the custom cluster type of a cluster that
	// resolves its endpoints' hostnames through DNS.
	DnsClusterExtensionName = "envoy.clusters.dns"
	// DynamicForwardProxyClusterExtensionName is the custom cluster type of a
	// dynamic forward proxy cluster.
	DynamicForwardProxyClusterExtensionName = "envoy.clusters.dynamic_forward_proxy"
)

// UpdateDnsClusterConfig applies update to the DnsCluster config that controls
// how the cluster resolves hostnames:
//   - an envoy.clusters.dns cluster resolves its own endpoints with it;
//   - a dynamic forward proxy cluster in sub-cluster mode resolves each
//     sub-cluster with it, so it is created when absent.
//
// Other clusters are left untouched. The cluster's typed
// config is replaced rather than modified in place, so an Any shared with an
// IR is never mutated.
func UpdateDnsClusterConfig(cluster *envoyclusterv3.Cluster, update func(*envoydnsv3.DnsCluster)) error {
	clusterType := cluster.GetClusterType()
	if clusterType.GetTypedConfig() == nil {
		return nil
	}

	switch clusterType.GetName() {
	case DnsClusterExtensionName:
		dnsCluster := &envoydnsv3.DnsCluster{}
		if err := clusterType.GetTypedConfig().UnmarshalTo(dnsCluster); err != nil {
			return fmt.Errorf("failed to unpack dns cluster config: %w", err)
		}
		update(dnsCluster)
		typedConfig, err := MessageToAny(dnsCluster)
		if err != nil {
			return fmt.Errorf("failed to pack dns cluster config: %w", err)
		}
		clusterType.TypedConfig = typedConfig
		return nil

	case DynamicForwardProxyClusterExtensionName:
		dfpCluster := &envoydfpclusterv3.ClusterConfig{}
		if err := clusterType.GetTypedConfig().UnmarshalTo(dfpCluster); err != nil {
			return fmt.Errorf("failed to unpack dynamic forward proxy cluster config: %w", err)
		}
		subClusters := dfpCluster.GetSubClustersConfig()
		if subClusters == nil {
			// DNS cache mode resolves through a DnsCacheConfig, which kgateway
			// does not generate.
			return nil
		}
		if subClusters.GetDnsClusterConfig() == nil {
			subClusters.DnsClusterConfig = &envoydnsv3.DnsCluster{}
		}
		update(subClusters.GetDnsClusterConfig())
		typedConfig, err := MessageToAny(dfpCluster)
		if err != nil {
			return fmt.Errorf("failed to pack dynamic forward proxy cluster config: %w", err)
		}
		clusterType.TypedConfig = typedConfig
		return nil

	default:
		return nil
	}
}
