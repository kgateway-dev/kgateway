package locality

import (
	"testing"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	"sigs.k8s.io/yaml"

	. "github.com/onsi/gomega"

	// Register Envoy types used in bootstrap typed_config attributes before test unmarshalling.
	_ "github.com/kgateway-dev/kgateway/v2/pkg/utils/filter_types"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/protoutils"
)

const staticNodeBootstrap = `
node:
  id: static
`

func TestParsePodLabels(t *testing.T) {
	g := NewWithT(t)

	input := `
  kgateway="kgateway.dev"

`
	g.Expect(parsePodLabels([]byte(input))).To(HaveKeyWithValue("kgateway", "kgateway.dev"))
}

func TestParsePodLabelsIgnoresBadLabels(t *testing.T) {
	g := NewWithT(t)

	input := `
 bad label...
not=quoted
`
	g.Expect(parsePodLabels([]byte(input))).To(BeEmpty())
}

func TestLocalityFromEnv(t *testing.T) {
	g := NewWithT(t)

	// Set the node's topology.
	clearLocalityEnv(t)
	t.Setenv(envZone, "us-east1-b")
	t.Setenv(envRegion, "us-east1")
	t.Setenv(envSubzone, "rack-a")

	// Check that each value is read from its env var.
	locality := localityFromEnvOrLabels(nil)
	g.Expect(locality.GetZone()).To(Equal("us-east1-b"))
	g.Expect(locality.GetRegion()).To(Equal("us-east1"))
	g.Expect(locality.GetSubZone()).To(Equal("rack-a"))
}

func TestLocalityUnset(t *testing.T) {
	g := NewWithT(t)
	clearLocalityEnv(t)

	labels := map[string]string{"app.kubernetes.io/name": "zone-gw"}
	g.Expect(localityFromEnvOrLabels(labels)).To(BeNil())
}

func TestAddToBootstrapSetsLocality(t *testing.T) {
	g := NewWithT(t)
	clearLocalityEnv(t)
	t.Setenv(envRegion, "us-east1")
	t.Setenv(envZone, "us-east1-b")

	input := `
node:
  id: static
  cluster: static
`
	bootstrap := addToBootstrapAndDecode(t, input)
	g.Expect(bootstrap.Node.Locality).NotTo(BeNil())
	g.Expect(bootstrap.Node.Locality.Region).To(Equal("us-east1"))
	g.Expect(bootstrap.Node.Locality.Zone).To(Equal("us-east1-b"))
}

func TestAddToBootstrapPreservesLocalClusterEDS(t *testing.T) {
	g := NewWithT(t)
	clearLocalityEnv(t)
	t.Setenv(envRegion, "us-east1")
	t.Setenv(envZone, "us-east1-b")
	t.Setenv(envSubzone, "rack-a")

	input := `
node:
  id: static
  cluster: local-proxy
cluster_manager:
  local_cluster_name: local-proxy
static_resources:
  clusters:
  - name: local-proxy
    connect_timeout: 0.250s
    type: EDS
    lb_policy: ROUND_ROBIN
    eds_cluster_config:
      eds_config:
        ads: {}
        resource_api_version: V3
`
	bootstrap := addToBootstrapAndDecode(t, input)
	g.Expect(bootstrap.GetClusterManager().GetLocalClusterName()).To(Equal("local-proxy"))
	g.Expect(bootstrap.GetNode().GetLocality().GetRegion()).To(Equal("us-east1"))
	g.Expect(bootstrap.GetNode().GetLocality().GetZone()).To(Equal("us-east1-b"))
	g.Expect(bootstrap.GetNode().GetLocality().GetSubZone()).To(Equal("rack-a"))
	localCluster := bootstrap.GetStaticResources().GetClusters()[0]
	g.Expect(localCluster.GetType()).To(Equal(envoyclusterv3.Cluster_EDS))
	g.Expect(localCluster.GetEdsClusterConfig().GetEdsConfig().GetAds()).ToNot(BeNil())
}

func TestAddToBootstrapPreservesTypedConfigs(t *testing.T) {
	g := NewWithT(t)

	// Set a locality so the bootstrap is decoded and re-encoded as YAML.
	clearLocalityEnv(t)
	t.Setenv(envRegion, "us-east1")

	// Add the locality and check the listener's typed config.
	input := `
static_resources:
  listeners:
  - name: listener-0
    address:
      socket_address:
        address: 0.0.0.0
        port_value: 8080
    filter_chains:
    - filters:
      - name: envoy.filters.network.http_connection_manager
        typed_config:
          '@type': type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
          stat_prefix: ingress_http
          route_config:
            name: local_route
          http_filters:
          - name: envoy.filters.http.router
            typed_config:
              '@type': type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
`
	bootstrap := addToBootstrapAndDecode(t, input)
	filters := bootstrap.GetStaticResources().GetListeners()[0].GetFilterChains()[0].GetFilters()
	g.Expect(filters).To(HaveLen(1))
	g.Expect(filters[0].GetTypedConfig().GetTypeUrl()).To(Equal("type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager"))
}

func TestMergeIntoBootstrapPreservesUnknownFields(t *testing.T) {
	g := NewWithT(t)

	// Add a zone to a bootstrap with unknown fields.
	clearLocalityEnv(t)
	t.Setenv(envZone, "us-east1-b")
	input := `
node:
  id: static
  unknown_node_field: keep-me
unknown_top_level:
  nested: true
`
	output := mergeLocality(t, input, nil)

	// Check that the unknown fields are kept.
	var decoded map[string]any
	g.Expect(yaml.Unmarshal(output, &decoded)).To(Succeed())
	g.Expect(decoded).To(HaveKey("unknown_top_level"))
	node, ok := decoded["node"].(map[string]any)
	g.Expect(ok).To(BeTrue())
	g.Expect(node).To(HaveKeyWithValue("unknown_node_field", "keep-me"))

	// Check that the zone is added.
	locality, ok := node["locality"].(map[string]any)
	g.Expect(ok).To(BeTrue())
	g.Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
}

func TestMergeIntoBootstrapFromTopologyLabels(t *testing.T) {
	g := NewWithT(t)
	clearLocalityEnv(t)

	output := mergeLocality(t, staticNodeBootstrap, topologyPodLabels())

	locality := decodeNodeLocality(t, output)
	g.Expect(locality).To(HaveKeyWithValue("region", "us-east1"))
	g.Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
	g.Expect(locality).To(HaveKeyWithValue("sub_zone", "rack-a"))
}

func TestMergeIntoBootstrapPrefersEnvOverLabels(t *testing.T) {
	g := NewWithT(t)

	// Subzone comes from the env var (it is not covered by PodTopologyLabelsAdmission);
	// zone and region fall back to the pod's topology labels.
	clearLocalityEnv(t)
	t.Setenv(envSubzone, "rack-override")
	output := mergeLocality(t, staticNodeBootstrap, topologyPodLabels())

	// Check that each field comes from the expected source.
	locality := decodeNodeLocality(t, output)
	g.Expect(locality).To(HaveKeyWithValue("region", "us-east1"))
	g.Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
	g.Expect(locality).To(HaveKeyWithValue("sub_zone", "rack-override"))
}

func TestMergeIntoBootstrapWithoutTopologyLabels(t *testing.T) {
	g := NewWithT(t)
	clearLocalityEnv(t)

	labels := map[string]string{"app.kubernetes.io/name": "zone-gw"}
	output := mergeLocality(t, staticNodeBootstrap, labels)
	g.Expect(output).To(Equal([]byte(staticNodeBootstrap)), "bootstrap should pass through unchanged without locality sources")
}

func TestMergeIntoBootstrapMergesPartialLocality(t *testing.T) {
	g := NewWithT(t)

	// Add a zone to a bootstrap that already sets a locality.
	clearLocalityEnv(t)
	t.Setenv(envZone, "us-east1-b")
	input := `
node:
  locality:
    region: us-east1
    zone: old-zone
    sub_zone: rack-a
    custom_field: keep-me
`
	output := mergeLocality(t, input, nil)

	// Check that only the zone is replaced.
	locality := decodeNodeLocality(t, output)
	g.Expect(locality).To(HaveKeyWithValue("region", "us-east1"))
	g.Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
	g.Expect(locality).To(HaveKeyWithValue("sub_zone", "rack-a"))
	g.Expect(locality).To(HaveKeyWithValue("custom_field", "keep-me"))
}

func TestMergeIntoBootstrapReplacesSubZoneKey(t *testing.T) {
	g := NewWithT(t)

	// Set a subzone on a bootstrap that uses the subZone key.
	clearLocalityEnv(t)
	t.Setenv(envSubzone, "rack-b")
	input := `
node:
  locality:
    subZone: rack-a
`
	output := mergeLocality(t, input, nil)

	// Check that the subzone is written under subZone only.
	locality := decodeNodeLocality(t, output)
	g.Expect(locality).To(HaveKeyWithValue("subZone", "rack-b"))
	g.Expect(locality).NotTo(HaveKey("sub_zone"), "the subzone should be set under one key only")

	// Check that the output parses as a Bootstrap. It would not with both keys set.
	bootstrap := &envoybootstrapv3.Bootstrap{}
	g.Expect(protoutils.UnmarshalYaml(output, bootstrap)).To(Succeed())
	g.Expect(bootstrap.GetNode().GetLocality().GetSubZone()).To(Equal("rack-b"))
}

// clearLocalityEnv clears the locality env vars so values set in the shell running the
// tests are not read.
func clearLocalityEnv(t *testing.T) {
	t.Helper()
	t.Setenv(envRegion, "")
	t.Setenv(envZone, "")
	t.Setenv(envSubzone, "")
}

func topologyPodLabels() map[string]string {
	return map[string]string{
		"topology.kubernetes.io/region": "us-east1",
		"topology.kubernetes.io/zone":   "us-east1-b",
		"topology.istio.io/subzone":     "rack-a",
	}
}

// mergeLocality merges the locality that labels and the env vars set into the bootstrap.
func mergeLocality(t *testing.T, bootstrapYaml string, labels map[string]string) []byte {
	t.Helper()

	output, err := mergeIntoBootstrap([]byte(bootstrapYaml), localityFromEnvOrLabels(labels))
	NewWithT(t).Expect(err).NotTo(HaveOccurred())
	return output
}

func decodeNodeLocality(t *testing.T, bootstrapYaml []byte) map[string]any {
	t.Helper()
	g := NewWithT(t)

	var decoded map[string]any
	g.Expect(yaml.Unmarshal(bootstrapYaml, &decoded)).To(Succeed())
	node, ok := decoded["node"].(map[string]any)
	g.Expect(ok).To(BeTrue(), "bootstrap should have a node section")
	locality, ok := node["locality"].(map[string]any)
	g.Expect(ok).To(BeTrue(), "node should have a locality section")
	return locality
}

func addToBootstrapAndDecode(t *testing.T, input string) *envoybootstrapv3.Bootstrap {
	t.Helper()
	g := NewWithT(t)

	output, err := AddToBootstrap([]byte(input))
	g.Expect(err).NotTo(HaveOccurred())

	bootstrap := &envoybootstrapv3.Bootstrap{}
	g.Expect(protoutils.UnmarshalYaml(output, bootstrap)).To(Succeed())
	return bootstrap
}
