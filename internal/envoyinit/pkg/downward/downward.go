package downward

import (
	"cmp"
	"os"
	"strconv"
	"strings"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"istio.io/api/label"
	corev1 "k8s.io/api/core/v1"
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
