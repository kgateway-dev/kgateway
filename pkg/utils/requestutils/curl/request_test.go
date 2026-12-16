package curl_test

import (
	"testing"

	"github.com/onsi/gomega/types"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/requestutils/curl"
)

func TestBuildArgsOptions(t *testing.T) {
	tests := []struct {
		name            string
		option          curl.Option
		expectedMatcher types.GomegaMatcher
	}{
		{"VerboseOutput", curl.VerboseOutput(), ContainElement("-v")},
		{"IgnoreServerCert", curl.IgnoreServerCert(), ContainElement("-k")},
		{"Silent", curl.Silent(), ContainElement("-s")},
		{"WithHeadersOnly", curl.WithHeadersOnly(), ContainElement("-I")},
		{"WithCaFile", curl.WithCaFile("caFile"), ContainElement("--cacert")},
		{"WithBody", curl.WithBody("body"), ContainElement("--data-binary")},
		{"WithRetries", curl.WithRetries(1, 1, 1), ContainElements("--retry", "--retry-delay", "--retry-max-time")},
		{"WithArgs", curl.WithArgs([]string{"--custom-args"}), ContainElement("--custom-args")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(curl.BuildArgs(tt.option)).To(tt.expectedMatcher)
		})
	}
}
