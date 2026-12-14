package downward_test

import (
	"bytes"
	"strings"
	"testing"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	"sigs.k8s.io/yaml"

	. "github.com/onsi/gomega"

	. "github.com/kgateway-dev/kgateway/v2/internal/envoyinit/pkg/downward"
	// Register Envoy types used in bootstrap typed_config attributes before test unmarshalling.
	_ "github.com/kgateway-dev/kgateway/v2/pkg/utils/filter_types"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/protoutils"
)

func TestTransformBootstrap(t *testing.T) {
	newAPI := func() *mockDownward {
		return &mockDownward{
			podName: "Test",
			nodeIp:  "5.5.5.5",
		}
	}

	t.Run("should set node locality through the public IO transform", func(t *testing.T) {
		g := NewWithT(t)
		setLocalityEnv(t, "us-east1", "us-east1-b", "")

		transformed := transformBootstrapYaml(t, `
node:
  id: static
  cluster: static
`)
		g.Expect(transformed.Node.Locality).NotTo(BeNil())
		g.Expect(transformed.Node.Locality.Region).To(Equal("us-east1"))
		g.Expect(transformed.Node.Locality.Zone).To(Equal("us-east1-b"))
	})

	t.Run("should interpolate node id, cluster and metadata through the public IO transform", func(t *testing.T) {
		g := NewWithT(t)
		t.Setenv("POD_NAME", "test-pod")

		transformed := transformBootstrapYaml(t,
			"node:\n"+
				"  id: '{{.PodName}}'\n"+
				"  cluster: '{{.PodName}}'\n"+
				"  metadata:\n"+
				"    role: '{{.PodName}}'\n",
		)
		g.Expect(transformed.GetNode().GetId()).To(Equal("test-pod"))
		g.Expect(transformed.GetNode().GetCluster()).To(Equal("test-pod"))
		g.Expect(transformed.GetNode().GetMetadata().GetFields()["role"].GetStringValue()).To(Equal("test-pod"))
	})

	t.Run("should preserve local cluster EDS wiring through the public IO transform", func(t *testing.T) {
		g := NewWithT(t)
		setLocalityEnv(t, "us-east1", "us-east1-b", "rack-a")

		transformed := transformBootstrapYaml(t,
			"node:\n"+
				"  id: static\n"+
				"  cluster: local-proxy\n"+
				"cluster_manager:\n"+
				"  local_cluster_name: local-proxy\n"+
				"static_resources:\n"+
				"  clusters:\n"+
				"  - name: local-proxy\n"+
				"    connect_timeout: 0.250s\n"+
				"    type: EDS\n"+
				"    lb_policy: ROUND_ROBIN\n"+
				"    eds_cluster_config:\n"+
				"      eds_config:\n"+
				"        ads: {}\n"+
				"        resource_api_version: V3\n",
		)
		g.Expect(transformed.GetClusterManager().GetLocalClusterName()).To(Equal("local-proxy"))
		g.Expect(transformed.GetNode().GetLocality().GetRegion()).To(Equal("us-east1"))
		g.Expect(transformed.GetNode().GetLocality().GetZone()).To(Equal("us-east1-b"))
		g.Expect(transformed.GetNode().GetLocality().GetSubZone()).To(Equal("rack-a"))
		localCluster := transformed.GetStaticResources().GetClusters()[0]
		g.Expect(localCluster.GetType()).To(Equal(envoyclusterv3.Cluster_EDS))
		g.Expect(localCluster.GetEdsClusterConfig().GetEdsConfig().GetAds()).ToNot(BeNil())
	})

	t.Run("should preserve typed configs through the public IO transform", func(t *testing.T) {
		g := NewWithT(t)
		transformed := transformBootstrapYaml(t,
			"static_resources:\n"+
				"  listeners:\n"+
				"  - name: listener-0\n"+
				"    address:\n"+
				"      socket_address:\n"+
				"        address: 0.0.0.0\n"+
				"        port_value: 8080\n"+
				"    filter_chains:\n"+
				"    - filters:\n"+
				"      - name: envoy.filters.network.http_connection_manager\n"+
				"        typed_config:\n"+
				"          '@type': type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager\n"+
				"          stat_prefix: ingress_http\n"+
				"          route_config:\n"+
				"            name: local_route\n"+
				"          http_filters:\n"+
				"          - name: envoy.filters.http.router\n"+
				"            typed_config:\n"+
				"              '@type': type.googleapis.com/envoy.extensions.filters.http.router.v3.Router\n",
		)
		filters := transformed.GetStaticResources().GetListeners()[0].GetFilterChains()[0].GetFilters()
		g.Expect(filters).To(HaveLen(1))
		g.Expect(filters[0].GetTypedConfig().GetTypeUrl()).To(Equal("type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager"))
	})

	t.Run("should transform static resources through the public IO transform", func(t *testing.T) {
		g := NewWithT(t)
		t.Setenv("NODE_IP", "5.5.5.5")

		transformed := transformBootstrapYaml(t,
			"static_resources:\n"+
				"  clusters:\n"+
				"  - name: static\n"+
				"    connect_timeout: 0.250s\n"+
				"    type: STATIC\n"+
				"    load_assignment:\n"+
				"      cluster_name: static\n"+
				"      endpoints:\n"+
				"      - lb_endpoints:\n"+
				"        - endpoint:\n"+
				"            address:\n"+
				"              socket_address:\n"+
				"                address: '{{.NodeIp}}'\n"+
				"                port_value: 8080\n",
		)
		address := transformed.GetStaticResources().GetClusters()[0].GetLoadAssignment().GetEndpoints()[0].GetLbEndpoints()[0].GetEndpoint().GetAddress().GetSocketAddress().GetAddress()
		g.Expect(address).To(Equal("5.5.5.5"))
	})

	t.Run("should preserve unknown yaml fields when adding node locality", func(t *testing.T) {
		g := NewWithT(t)
		api := newAPI()
		api.nodeZone = "us-east1-b"

		output, err := AddNodeLocalityToBootstrapYaml([]byte(`
node:
  id: static
  unknown_node_field: keep-me
unknown_top_level:
  nested: true
`), api)
		g.Expect(err).NotTo(HaveOccurred())

		var decoded map[string]any
		g.Expect(yaml.Unmarshal(output, &decoded)).To(Succeed())
		g.Expect(decoded).To(HaveKey("unknown_top_level"))

		node, ok := decoded["node"].(map[string]any)
		g.Expect(ok).To(BeTrue())
		g.Expect(node).To(HaveKeyWithValue("unknown_node_field", "keep-me"))

		locality, ok := node["locality"].(map[string]any)
		g.Expect(ok).To(BeTrue())
		g.Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
	})

	t.Run("should derive node locality from pod topology labels when env vars are unset", func(t *testing.T) {
		g := NewWithT(t)
		api := newAPI()
		api.podLabels = topologyPodLabels()

		output, err := AddNodeLocalityToBootstrapYaml([]byte(staticNodeBootstrap), api)
		g.Expect(err).NotTo(HaveOccurred())

		locality := decodeNodeLocality(t, output)
		g.Expect(locality).To(HaveKeyWithValue("region", "us-east1"))
		g.Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
		g.Expect(locality).To(HaveKeyWithValue("sub_zone", "rack-a"))
	})

	t.Run("should prefer KGATEWAY_NODE_* values over pod topology labels field by field", func(t *testing.T) {
		g := NewWithT(t)
		api := newAPI()
		// Subzone comes from the env var (it is not covered by PodTopologyLabelsAdmission);
		// zone and region fall back to the pod's topology labels.
		api.nodeSubzone = "rack-override"
		api.podLabels = topologyPodLabels()

		output, err := AddNodeLocalityToBootstrapYaml([]byte(staticNodeBootstrap), api)
		g.Expect(err).NotTo(HaveOccurred())

		locality := decodeNodeLocality(t, output)
		g.Expect(locality).To(HaveKeyWithValue("region", "us-east1"))
		g.Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
		g.Expect(locality).To(HaveKeyWithValue("sub_zone", "rack-override"))
	})

	t.Run("should not add locality when pod labels contain no topology keys", func(t *testing.T) {
		g := NewWithT(t)
		api := newAPI()
		api.podLabels = map[string]string{
			"app.kubernetes.io/name": "zone-gw",
		}

		output, err := AddNodeLocalityToBootstrapYaml([]byte(staticNodeBootstrap), api)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(output).To(Equal([]byte(staticNodeBootstrap)), "bootstrap should pass through unchanged without locality sources")
	})

	t.Run("should merge node locality fields when adding partial node locality", func(t *testing.T) {
		g := NewWithT(t)
		api := newAPI()
		api.nodeZone = "us-east1-b"

		output, err := AddNodeLocalityToBootstrapYaml([]byte(`
node:
  locality:
    region: us-east1
    zone: old-zone
    sub_zone: rack-a
    custom_field: keep-me
`), api)
		g.Expect(err).NotTo(HaveOccurred())

		var decoded map[string]any
		g.Expect(yaml.Unmarshal(output, &decoded)).To(Succeed())
		node, ok := decoded["node"].(map[string]any)
		g.Expect(ok).To(BeTrue())
		locality, ok := node["locality"].(map[string]any)
		g.Expect(ok).To(BeTrue())

		g.Expect(locality).To(HaveKeyWithValue("region", "us-east1"))
		g.Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
		g.Expect(locality).To(HaveKeyWithValue("sub_zone", "rack-a"))
		g.Expect(locality).To(HaveKeyWithValue("custom_field", "keep-me"))
	})
}

const staticNodeBootstrap = `
node:
  id: static
`

func topologyPodLabels() map[string]string {
	return map[string]string{
		"topology.kubernetes.io/region": "us-east1",
		"topology.kubernetes.io/zone":   "us-east1-b",
		"topology.istio.io/subzone":     "rack-a",
	}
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

func setLocalityEnv(t *testing.T, region, zone, subzone string) {
	t.Helper()
	setEnvIfNotEmpty(t, "KGATEWAY_NODE_REGION", region)
	setEnvIfNotEmpty(t, "KGATEWAY_NODE_ZONE", zone)
	setEnvIfNotEmpty(t, "KGATEWAY_NODE_SUBZONE", subzone)
}

func setEnvIfNotEmpty(t *testing.T, name, value string) {
	t.Helper()
	if value == "" {
		return
	}
	t.Setenv(name, value)
}

func transformBootstrapYaml(t *testing.T, input string) *envoybootstrapv3.Bootstrap {
	t.Helper()
	g := NewWithT(t)

	var output bytes.Buffer
	g.Expect(Transform(strings.NewReader(input), &output)).To(Succeed())

	transformed := &envoybootstrapv3.Bootstrap{}
	g.Expect(protoutils.UnmarshalYaml(output.Bytes(), transformed)).To(Succeed())
	return transformed
}
