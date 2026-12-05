package locality

import (
	"testing"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoyhcmv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	// Register Envoy types used in bootstrap typed_config attributes before test unmarshalling.
	_ "github.com/kgateway-dev/kgateway/v2/pkg/utils/filter_types"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/protoutils"
)

const staticNodeBootstrap = `
node:
  id: static
`

func TestParsePodLabels(t *testing.T) {
	input := `
  kgateway="kgateway.dev"

`
	assert.Equal(t, map[string]string{"kgateway": "kgateway.dev"}, parsePodLabels([]byte(input)))
}

func TestParsePodLabelsIgnoresBadLabels(t *testing.T) {
	input := `
 bad label...
not=quoted
`
	assert.Empty(t, parsePodLabels([]byte(input)))
}

func TestLocalityFromEnv(t *testing.T) {
	// Set the node's topology.
	clearLocalityEnv(t)
	t.Setenv(envZone, "us-east1-b")
	t.Setenv(envRegion, "us-east1")
	t.Setenv(envSubzone, "rack-a")

	// Check that each value is read from its env var.
	locality := localityFromEnvOrLabels(nil)
	assert.Equal(t, "us-east1-b", locality.GetZone())
	assert.Equal(t, "us-east1", locality.GetRegion())
	assert.Equal(t, "rack-a", locality.GetSubZone())
}

func TestLocalityPrefersEnvOverLabels(t *testing.T) {
	// Set each env var to a value that differs from the pod's topology label.
	clearLocalityEnv(t)
	t.Setenv(envRegion, "region-override")
	t.Setenv(envZone, "zone-override")
	t.Setenv(envSubzone, "rack-override")

	// Check that each value is read from its env var, not from the label.
	locality := localityFromEnvOrLabels(topologyPodLabels())
	assert.Equal(t, "region-override", locality.GetRegion())
	assert.Equal(t, "zone-override", locality.GetZone())
	assert.Equal(t, "rack-override", locality.GetSubZone())
}

func TestLocalityUnset(t *testing.T) {
	clearLocalityEnv(t)

	labels := map[string]string{"app.kubernetes.io/name": "zone-gw"}
	assert.Nil(t, localityFromEnvOrLabels(labels))
}

func TestAddToBootstrapSetsLocality(t *testing.T) {
	// Set the node's region and zone.
	clearLocalityEnv(t)
	t.Setenv(envRegion, "us-east1")
	t.Setenv(envZone, "us-east1-b")

	// Add the locality and check that the node has both values.
	input := `
node:
  id: static
  cluster: static
`
	bootstrap := addToBootstrapAndDecode(t, input)
	assert.Equal(t, "us-east1", bootstrap.GetNode().GetLocality().GetRegion())
	assert.Equal(t, "us-east1-b", bootstrap.GetNode().GetLocality().GetZone())
}

func TestAddToBootstrapPreservesLocalClusterEDS(t *testing.T) {
	// Set the node's topology.
	clearLocalityEnv(t)
	t.Setenv(envRegion, "us-east1")
	t.Setenv(envZone, "us-east1-b")
	t.Setenv(envSubzone, "rack-a")

	// Add the locality to a bootstrap whose local cluster uses EDS.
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

	// Check that the locality is added.
	assert.Equal(t, "us-east1", bootstrap.GetNode().GetLocality().GetRegion())
	assert.Equal(t, "us-east1-b", bootstrap.GetNode().GetLocality().GetZone())
	assert.Equal(t, "rack-a", bootstrap.GetNode().GetLocality().GetSubZone())

	// Check that the local cluster and its EDS config are kept.
	assert.Equal(t, "local-proxy", bootstrap.GetClusterManager().GetLocalClusterName())
	clusters := bootstrap.GetStaticResources().GetClusters()
	require.Len(t, clusters, 1, "the local cluster should be kept")
	assert.Equal(t, envoyclusterv3.Cluster_EDS, clusters[0].GetType())
	assert.NotNil(t, clusters[0].GetEdsClusterConfig().GetEdsConfig().GetAds())
}

func TestAddToBootstrapPreservesTypedConfigs(t *testing.T) {
	// Set a locality so the bootstrap is decoded and re-encoded as YAML.
	clearLocalityEnv(t)
	t.Setenv(envRegion, "us-east1")

	// Add the locality to a bootstrap that has a typed config inside another typed config.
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
	assert.Equal(t, "us-east1", bootstrap.GetNode().GetLocality().GetRegion(), "the region should be added, which shows the bootstrap was decoded and re-encoded")

	// Check that the listener's filter keeps its typed config.
	listeners := bootstrap.GetStaticResources().GetListeners()
	require.Len(t, listeners, 1, "the listener should be kept")
	chains := listeners[0].GetFilterChains()
	require.Len(t, chains, 1, "the filter chain should be kept")
	filters := chains[0].GetFilters()
	require.Len(t, filters, 1, "the network filter should be kept")
	assert.Equal(t, "type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager", filters[0].GetTypedConfig().GetTypeUrl())

	// Check that the HTTP filter inside it keeps its typed config.
	hcm := &envoyhcmv3.HttpConnectionManager{}
	require.NoError(t, filters[0].GetTypedConfig().UnmarshalTo(hcm))
	httpFilters := hcm.GetHttpFilters()
	require.Len(t, httpFilters, 1, "the HTTP filter should be kept")
	assert.Equal(t, "type.googleapis.com/envoy.extensions.filters.http.router.v3.Router", httpFilters[0].GetTypedConfig().GetTypeUrl())
}

func TestMergeIntoBootstrapPreservesUnknownFields(t *testing.T) {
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
	require.NoError(t, yaml.Unmarshal(output, &decoded))
	assert.Contains(t, decoded, "unknown_top_level")
	node, ok := decoded["node"].(map[string]any)
	require.True(t, ok, "bootstrap should have a node section")
	assert.Equal(t, "keep-me", node["unknown_node_field"])

	// Check that the zone is added.
	locality, ok := node["locality"].(map[string]any)
	require.True(t, ok, "node should have a locality section")
	assert.Equal(t, "us-east1-b", locality["zone"])
}

func TestMergeIntoBootstrapKeepsLargeIntegers(t *testing.T) {
	// Add a zone to a bootstrap with 2^53 + 1, the smallest integer a float64 cannot hold.
	clearLocalityEnv(t)
	t.Setenv(envZone, "us-east1-b")
	input := `
node:
  id: static
large_integer: 9007199254740993
`
	output := mergeLocality(t, input, nil)

	// Check that the integer is not rounded through float64.
	assert.Contains(t, string(output), "large_integer: 9007199254740993\n")
}

func TestMergeIntoBootstrapFromTopologyLabels(t *testing.T) {
	// Merge the locality with no env var set, so it comes from the pod's topology labels.
	clearLocalityEnv(t)
	output := mergeLocality(t, staticNodeBootstrap, topologyPodLabels())

	// Check that each field has its label's value.
	locality := decodeNodeLocality(t, output)
	assert.Equal(t, "us-east1", locality["region"])
	assert.Equal(t, "us-east1-b", locality["zone"])
	assert.Equal(t, "rack-a", locality["sub_zone"])
}

func TestMergeIntoBootstrapPrefersEnvOverLabels(t *testing.T) {
	// Subzone comes from the env var (it is not covered by PodTopologyLabelsAdmission);
	// zone and region fall back to the pod's topology labels.
	clearLocalityEnv(t)
	t.Setenv(envSubzone, "rack-override")
	output := mergeLocality(t, staticNodeBootstrap, topologyPodLabels())

	// Check that each field comes from the expected source.
	locality := decodeNodeLocality(t, output)
	assert.Equal(t, "us-east1", locality["region"])
	assert.Equal(t, "us-east1-b", locality["zone"])
	assert.Equal(t, "rack-override", locality["sub_zone"])
}

func TestMergeIntoBootstrapWithoutTopologyLabels(t *testing.T) {
	clearLocalityEnv(t)

	labels := map[string]string{"app.kubernetes.io/name": "zone-gw"}
	output := mergeLocality(t, staticNodeBootstrap, labels)
	assert.Equal(t, staticNodeBootstrap, string(output), "bootstrap should pass through unchanged without locality sources")
}

func TestMergeIntoBootstrapMergesPartialLocality(t *testing.T) {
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
	assert.Equal(t, "us-east1", locality["region"])
	assert.Equal(t, "us-east1-b", locality["zone"])
	assert.Equal(t, "rack-a", locality["sub_zone"])
	assert.Equal(t, "keep-me", locality["custom_field"])
}

func TestMergeIntoBootstrapReplacesSubZoneKey(t *testing.T) {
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
	assert.Equal(t, "rack-b", locality["subZone"])
	assert.NotContains(t, locality, "sub_zone", "the subzone should be set under one key only")

	// Check that the output parses as a Bootstrap. It would not with both keys set.
	bootstrap := &envoybootstrapv3.Bootstrap{}
	require.NoError(t, protoutils.UnmarshalYaml(output, bootstrap))
	assert.Equal(t, "rack-b", bootstrap.GetNode().GetLocality().GetSubZone())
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

// mergeLocality reads the locality from the env vars and labels, then merges it into the
// bootstrap. It fails the test when the merge returns an error.
func mergeLocality(t *testing.T, bootstrapYaml string, labels map[string]string) []byte {
	t.Helper()

	output, err := mergeIntoBootstrap([]byte(bootstrapYaml), localityFromEnvOrLabels(labels))
	require.NoError(t, err)
	return output
}

func decodeNodeLocality(t *testing.T, bootstrapYaml []byte) map[string]any {
	t.Helper()

	var decoded map[string]any
	require.NoError(t, yaml.Unmarshal(bootstrapYaml, &decoded))
	node, ok := decoded["node"].(map[string]any)
	require.True(t, ok, "bootstrap should have a node section")
	locality, ok := node["locality"].(map[string]any)
	require.True(t, ok, "node should have a locality section")
	return locality
}

func addToBootstrapAndDecode(t *testing.T, input string) *envoybootstrapv3.Bootstrap {
	t.Helper()

	output, err := AddToBootstrap([]byte(input))
	require.NoError(t, err)

	bootstrap := &envoybootstrapv3.Bootstrap{}
	require.NoError(t, protoutils.UnmarshalYaml(output, bootstrap))
	return bootstrap
}
