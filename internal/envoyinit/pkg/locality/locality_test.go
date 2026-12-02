package locality

import (
	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	"sigs.k8s.io/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	// Register Envoy types used in bootstrap typed_config attributes before test unmarshalling.
	_ "github.com/kgateway-dev/kgateway/v2/pkg/utils/filter_types"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/protoutils"
)

var _ = Describe("Locality", func() {
	// Clear the locality env vars so values set in the shell running the tests are not read.
	BeforeEach(func() {
		GinkgoT().Setenv(envRegion, "")
		GinkgoT().Setenv(envZone, "")
		GinkgoT().Setenv(envSubzone, "")
	})

	Context("reading the locality", func() {
		It("should parse labels", func() {
			labels := parsePodLabels([]byte(`
			kgateway="kgateway.dev"

			`))
			Expect(labels).To(HaveKeyWithValue("kgateway", "kgateway.dev"))
		})

		It("should ignore bad labels", func() {
			labels := parsePodLabels([]byte(`
			 bad label...
			not=quoted
			`))
			Expect(labels).To(BeEmpty())
		})

		It("should read the node locality from the env vars", func() {
			// Set the node's topology.
			GinkgoT().Setenv(envZone, "us-east1-b")
			GinkgoT().Setenv(envRegion, "us-east1")
			GinkgoT().Setenv(envSubzone, "rack-a")

			// Check that each value is read from its env var.
			locality := localityFromEnvOrLabels(nil)
			Expect(locality.GetZone()).To(Equal("us-east1-b"))
			Expect(locality.GetRegion()).To(Equal("us-east1"))
			Expect(locality.GetSubZone()).To(Equal("rack-a"))
		})

		It("should return no locality when nothing sets it", func() {
			labels := map[string]string{"app.kubernetes.io/name": "zone-gw"}
			Expect(localityFromEnvOrLabels(labels)).To(BeNil())
		})
	})

	Context("adding the locality to the bootstrap", func() {
		var labels map[string]string
		BeforeEach(func() {
			labels = nil
		})

		// merge adds the locality that labels and the env vars set to the bootstrap.
		merge := func(bootstrapYaml string) ([]byte, error) {
			return mergeIntoBootstrap([]byte(bootstrapYaml), localityFromEnvOrLabels(labels))
		}

		It("should set node locality through AddToBootstrap", func() {
			GinkgoT().Setenv(envRegion, "us-east1")
			GinkgoT().Setenv(envZone, "us-east1-b")

			bootstrap := addToBootstrapAndDecode(`
node:
  id: static
  cluster: static
`)
			Expect(bootstrap.Node.Locality).NotTo(BeNil())
			Expect(bootstrap.Node.Locality.Region).To(Equal("us-east1"))
			Expect(bootstrap.Node.Locality.Zone).To(Equal("us-east1-b"))
		})

		It("should preserve local cluster EDS wiring through AddToBootstrap", func() {
			GinkgoT().Setenv(envRegion, "us-east1")
			GinkgoT().Setenv(envZone, "us-east1-b")
			GinkgoT().Setenv(envSubzone, "rack-a")

			bootstrap := addToBootstrapAndDecode(
				"node:\n" +
					"  id: static\n" +
					"  cluster: local-proxy\n" +
					"cluster_manager:\n" +
					"  local_cluster_name: local-proxy\n" +
					"static_resources:\n" +
					"  clusters:\n" +
					"  - name: local-proxy\n" +
					"    connect_timeout: 0.250s\n" +
					"    type: EDS\n" +
					"    lb_policy: ROUND_ROBIN\n" +
					"    eds_cluster_config:\n" +
					"      eds_config:\n" +
					"        ads: {}\n" +
					"        resource_api_version: V3\n",
			)
			Expect(bootstrap.GetClusterManager().GetLocalClusterName()).To(Equal("local-proxy"))
			Expect(bootstrap.GetNode().GetLocality().GetRegion()).To(Equal("us-east1"))
			Expect(bootstrap.GetNode().GetLocality().GetZone()).To(Equal("us-east1-b"))
			Expect(bootstrap.GetNode().GetLocality().GetSubZone()).To(Equal("rack-a"))
			localCluster := bootstrap.GetStaticResources().GetClusters()[0]
			Expect(localCluster.GetType()).To(Equal(envoyclusterv3.Cluster_EDS))
			Expect(localCluster.GetEdsClusterConfig().GetEdsConfig().GetAds()).ToNot(BeNil())
		})

		It("should preserve typed configs through AddToBootstrap", func() {
			// Set a locality so the bootstrap is decoded and re-encoded as YAML.
			GinkgoT().Setenv(envRegion, "us-east1")

			bootstrap := addToBootstrapAndDecode(
				"static_resources:\n" +
					"  listeners:\n" +
					"  - name: listener-0\n" +
					"    address:\n" +
					"      socket_address:\n" +
					"        address: 0.0.0.0\n" +
					"        port_value: 8080\n" +
					"    filter_chains:\n" +
					"    - filters:\n" +
					"      - name: envoy.filters.network.http_connection_manager\n" +
					"        typed_config:\n" +
					"          '@type': type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager\n" +
					"          stat_prefix: ingress_http\n" +
					"          route_config:\n" +
					"            name: local_route\n" +
					"          http_filters:\n" +
					"          - name: envoy.filters.http.router\n" +
					"            typed_config:\n" +
					"              '@type': type.googleapis.com/envoy.extensions.filters.http.router.v3.Router\n",
			)
			filters := bootstrap.GetStaticResources().GetListeners()[0].GetFilterChains()[0].GetFilters()
			Expect(filters).To(HaveLen(1))
			Expect(filters[0].GetTypedConfig().GetTypeUrl()).To(Equal("type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager"))
		})

		It("should preserve unknown yaml fields when adding node locality", func() {
			GinkgoT().Setenv(envZone, "us-east1-b")

			output, err := merge(`
node:
  id: static
  unknown_node_field: keep-me
unknown_top_level:
  nested: true
`)
			Expect(err).NotTo(HaveOccurred())

			var decoded map[string]any
			Expect(yaml.Unmarshal(output, &decoded)).To(Succeed())
			Expect(decoded).To(HaveKey("unknown_top_level"))

			node, ok := decoded["node"].(map[string]any)
			Expect(ok).To(BeTrue())
			Expect(node).To(HaveKeyWithValue("unknown_node_field", "keep-me"))

			locality, ok := node["locality"].(map[string]any)
			Expect(ok).To(BeTrue())
			Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
		})

		It("should derive node locality from pod topology labels when env vars are unset", func() {
			labels = topologyPodLabels()

			output, err := merge(staticNodeBootstrap)
			Expect(err).NotTo(HaveOccurred())

			locality := decodeNodeLocality(output)
			Expect(locality).To(HaveKeyWithValue("region", "us-east1"))
			Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
			Expect(locality).To(HaveKeyWithValue("sub_zone", "rack-a"))
		})

		It("should prefer KGATEWAY_NODE_* values over pod topology labels field by field", func() {
			// Subzone comes from the env var (it is not covered by PodTopologyLabelsAdmission);
			// zone and region fall back to the pod's topology labels.
			GinkgoT().Setenv(envSubzone, "rack-override")
			labels = topologyPodLabels()

			output, err := merge(staticNodeBootstrap)
			Expect(err).NotTo(HaveOccurred())

			locality := decodeNodeLocality(output)
			Expect(locality).To(HaveKeyWithValue("region", "us-east1"))
			Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
			Expect(locality).To(HaveKeyWithValue("sub_zone", "rack-override"))
		})

		It("should not add locality when pod labels contain no topology keys", func() {
			labels = map[string]string{
				"app.kubernetes.io/name": "zone-gw",
			}

			output, err := merge(staticNodeBootstrap)
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(Equal([]byte(staticNodeBootstrap)), "bootstrap should pass through unchanged without locality sources")
		})

		It("should merge node locality fields when adding partial node locality", func() {
			GinkgoT().Setenv(envZone, "us-east1-b")

			output, err := merge(`
node:
  locality:
    region: us-east1
    zone: old-zone
    sub_zone: rack-a
    custom_field: keep-me
`)
			Expect(err).NotTo(HaveOccurred())

			var decoded map[string]any
			Expect(yaml.Unmarshal(output, &decoded)).To(Succeed())
			node, ok := decoded["node"].(map[string]any)
			Expect(ok).To(BeTrue())
			locality, ok := node["locality"].(map[string]any)
			Expect(ok).To(BeTrue())

			Expect(locality).To(HaveKeyWithValue("region", "us-east1"))
			Expect(locality).To(HaveKeyWithValue("zone", "us-east1-b"))
			Expect(locality).To(HaveKeyWithValue("sub_zone", "rack-a"))
			Expect(locality).To(HaveKeyWithValue("custom_field", "keep-me"))
		})

		It("should replace a subZone key instead of adding sub_zone", func() {
			GinkgoT().Setenv(envSubzone, "rack-b")

			output, err := merge(`
node:
  locality:
    subZone: rack-a
`)
			Expect(err).NotTo(HaveOccurred())

			locality := decodeNodeLocality(output)
			Expect(locality).To(HaveKeyWithValue("subZone", "rack-b"))
			Expect(locality).NotTo(HaveKey("sub_zone"), "the subzone should be set under one key only")

			// Check that the output parses as a Bootstrap. It would not with both keys set.
			bootstrap := &envoybootstrapv3.Bootstrap{}
			Expect(protoutils.UnmarshalYaml(output, bootstrap)).To(Succeed())
			Expect(bootstrap.GetNode().GetLocality().GetSubZone()).To(Equal("rack-b"))
		})
	})
})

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

func decodeNodeLocality(bootstrapYaml []byte) map[string]any {
	GinkgoHelper()

	var decoded map[string]any
	Expect(yaml.Unmarshal(bootstrapYaml, &decoded)).To(Succeed())
	node, ok := decoded["node"].(map[string]any)
	Expect(ok).To(BeTrue(), "bootstrap should have a node section")
	locality, ok := node["locality"].(map[string]any)
	Expect(ok).To(BeTrue(), "node should have a locality section")
	return locality
}

func addToBootstrapAndDecode(input string) *envoybootstrapv3.Bootstrap {
	GinkgoHelper()

	output, err := AddToBootstrap([]byte(input))
	Expect(err).NotTo(HaveOccurred())

	bootstrap := &envoybootstrapv3.Bootstrap{}
	Expect(protoutils.UnmarshalYaml(output, bootstrap)).To(Succeed())
	return bootstrap
}
