package locality

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"istio.io/api/label"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

// podLabelsPath is the labels file of the podinfo downward API volume.
const podLabelsPath = "/etc/podinfo/labels"

// Env vars that set the proxy's locality. Users set them through the GatewayParameters
// env field, as docs/guides/zone-aware-routing.md describes.
const (
	envRegion  = "KGATEWAY_NODE_REGION"
	envZone    = "KGATEWAY_NODE_ZONE"
	envSubzone = "KGATEWAY_NODE_SUBZONE"
)

// AddToBootstrap adds the proxy's locality to an Envoy bootstrap in YAML. The locality
// comes from the KGATEWAY_NODE_* env vars or the pod's topology labels, as
// localityFromEnvOrLabels describes. It changes no other value in the bootstrap.
func AddToBootstrap(bootstrapYaml []byte) ([]byte, error) {
	return mergeIntoBootstrap(bootstrapYaml, localityFromEnvOrLabels(readPodLabels()))
}

// mergeIntoBootstrap merges locality into the bootstrap's node.locality. When locality is
// nil the input bytes are returned unchanged. Otherwise the bootstrap is decoded into a
// generic map, merged (preserving unknown fields and any existing locality keys), and
// re-encoded as YAML. The re-encoding may reorder keys and normalize scalar formatting,
// but keeps every value. This is safe because Envoy parses the YAML again.
func mergeIntoBootstrap(bootstrapYaml []byte, locality *envoycorev3.Locality) ([]byte, error) {
	if locality == nil {
		return bootstrapYaml, nil
	}

	// Decode without rounding integers through float64, so every value the locality
	// does not set is encoded again unchanged.
	bootstrap, err := DecodeYAMLMap(bootstrapYaml)
	if err != nil {
		return nil, err
	}

	node, ok := bootstrap["node"].(map[string]any)
	if !ok || node == nil {
		node = map[string]any{}
		bootstrap["node"] = node
	}

	localityMap, ok := node["locality"].(map[string]any)
	if !ok || localityMap == nil {
		localityMap = map[string]any{}
	}
	if locality.Region != "" {
		localityMap["region"] = locality.Region
	}
	if locality.Zone != "" {
		localityMap["zone"] = locality.Zone
	}
	if locality.SubZone != "" {
		// A bootstrap can name this field sub_zone or subZone. A locality that has both
		// fails to parse as a Bootstrap, so write to subZone when the bootstrap already
		// uses it.
		key := "sub_zone"
		if _, ok := localityMap["subZone"]; ok {
			key = "subZone"
		}
		localityMap[key] = locality.SubZone
	}
	node["locality"] = localityMap

	return yaml.Marshal(bootstrap)
}

// DecodeYAMLMap decodes a YAML mapping into a generic map. Numbers are decoded as
// json.Number rather than float64, so encoding the map again with yaml.Marshal keeps
// every value, including integers above 2^53. Key order and number formatting may
// change. An empty document decodes to an empty map.
func DecodeYAMLMap(data []byte) (map[string]any, error) {
	// Convert to JSON, which keeps integers exact, then decode without float64.
	jsn, err := yaml.YAMLToJSON(data)
	if err != nil {
		return nil, fmt.Errorf("does not parse as YAML: %w", err)
	}
	var m map[string]any
	decoder := json.NewDecoder(bytes.NewReader(jsn))
	decoder.UseNumber()
	if err := decoder.Decode(&m); err != nil {
		return nil, fmt.Errorf("is not a YAML mapping: %w", err)
	}

	// Treat an empty document as an empty mapping.
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

// localityFromEnvOrLabels returns the proxy's locality. Each field comes from its
// KGATEWAY_NODE_* env var. When that env var is empty, the field comes from the pod's
// topology label in labels. It returns nil when no field is set.
func localityFromEnvOrLabels(labels map[string]string) *envoycorev3.Locality {
	region := cmp.Or(os.Getenv(envRegion), labels[corev1.LabelTopologyRegion])
	zone := cmp.Or(os.Getenv(envZone), labels[corev1.LabelTopologyZone])
	subzone := cmp.Or(os.Getenv(envSubzone), labels[label.TopologySubzone.Name])
	if zone == "" && region == "" && subzone == "" {
		return nil
	}
	return &envoycorev3.Locality{
		Region:  region,
		Zone:    zone,
		SubZone: subzone,
	}
}

// readPodLabels reads the pod's labels from the podinfo volume. It returns nil when the
// file cannot be read, such as when the volume is not mounted.
func readPodLabels() map[string]string {
	data, err := os.ReadFile(podLabelsPath)
	if err != nil {
		return nil
	}
	return parsePodLabels(data)
}

// parsePodLabels parses the labels file of a downward API volume. Each line is
// key="value", with the value quoted as a Go string. Lines in any other form are skipped.
func parsePodLabels(data []byte) map[string]string {
	m := map[string]string{}

	lines := strings.SplitSeq(string(data), "\n")
	for l := range lines {
		l = strings.TrimSpace(l)
		parts := strings.SplitN(l, "=", 2)
		if len(parts) != 2 {
			continue
		}

		key := parts[0]
		value, err := strconv.Unquote(parts[1])
		if err != nil {
			continue
		}
		m[key] = value
	}
	return m
}
