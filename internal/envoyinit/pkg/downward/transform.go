package downward

import (
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"sigs.k8s.io/yaml"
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
// re-encoded as YAML. The re-encoding may reorder keys and normalize scalar formatting.
// This is safe because Envoy parses the YAML again.
func mergeIntoBootstrap(bootstrapYaml []byte, locality *envoycorev3.Locality) ([]byte, error) {
	if locality == nil {
		return bootstrapYaml, nil
	}

	bootstrap := map[string]any{}
	if err := yaml.Unmarshal(bootstrapYaml, &bootstrap); err != nil {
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
		localityMap["sub_zone"] = locality.SubZone
	}
	node["locality"] = localityMap

	return yaml.Marshal(bootstrap)
}
