package deployer

import (
	"os"
	"strings"
	"testing"

	"github.com/onsi/gomega"
	"sigs.k8s.io/yaml"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
)

const (
	defaultGatewayParametersDoc   = "../../docs/guides/default-gateway-parameters.md"
	defaultGatewayParametersBegin = "<!-- default-gatewayparameters:begin -->"
	defaultGatewayParametersEnd   = "<!-- default-gatewayparameters:end -->"
)

// TestDefaultGatewayParametersDocMatchesCode fails when the defaults documented in
// docs/guides/default-gateway-parameters.md drift from defaultGatewayParameters.
func TestDefaultGatewayParametersDocMatchesCode(t *testing.T) {
	g := gomega.NewWithT(t)

	doc, err := os.ReadFile(defaultGatewayParametersDoc)
	g.Expect(err).NotTo(gomega.HaveOccurred(), "reading %s", defaultGatewayParametersDoc)

	block := extractDocYAML(t, string(doc))

	var documented kgateway.GatewayParameters
	g.Expect(yaml.UnmarshalStrict([]byte(block), &documented)).To(gomega.Succeed(),
		"the YAML block in %s must be a valid GatewayParameters", defaultGatewayParametersDoc)

	// The doc shows the image values with the Helm chart's defaults, with a
	// placeholder for the tag, which defaults to the chart's appVersion.
	expected := defaultGatewayParameters(&ImageInfo{
		Registry:   "cr.kgateway.dev/kgateway-dev",
		Tag:        "<image.tag>",
		PullPolicy: "IfNotPresent",
	}, false)
	expected.APIVersion = kgateway.GroupVersion.String()
	expected.Kind = "GatewayParameters"

	documentedYAML, err := yaml.Marshal(&documented)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	expectedYAML, err := yaml.Marshal(expected)
	g.Expect(err).NotTo(gomega.HaveOccurred())

	g.Expect(string(documentedYAML)).To(gomega.MatchYAML(string(expectedYAML)),
		"the defaults in %s are out of date: update its YAML block to match defaultGatewayParameters", defaultGatewayParametersDoc)
}

// extractDocYAML returns the body of the fenced yaml block between the
// default-gatewayparameters markers.
func extractDocYAML(t *testing.T, doc string) string {
	t.Helper()

	_, rest, ok := strings.Cut(doc, defaultGatewayParametersBegin)
	if !ok {
		t.Fatalf("marker %q not found in %s", defaultGatewayParametersBegin, defaultGatewayParametersDoc)
	}
	section, _, ok := strings.Cut(rest, defaultGatewayParametersEnd)
	if !ok {
		t.Fatalf("marker %q not found in %s", defaultGatewayParametersEnd, defaultGatewayParametersDoc)
	}
	_, body, ok := strings.Cut(section, "```yaml\n")
	if !ok {
		t.Fatalf("no ```yaml block between the markers in %s", defaultGatewayParametersDoc)
	}
	body, _, ok = strings.Cut(body, "```")
	if !ok {
		t.Fatalf("unterminated ```yaml block between the markers in %s", defaultGatewayParametersDoc)
	}
	return body
}
