//go:build e2e

package tcproute

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kgateway-dev/kgateway/v2/test/e2e/tests/base"
)

func TestTCPRouteManifestForVersion(t *testing.T) {
	manifests, err := filepath.Glob(filepath.Join("testdata", "*tcproute.yaml"))
	require.NoError(t, err)
	require.NotEmpty(t, manifests, "expected TCPRoute testdata")

	for _, manifest := range manifests {
		content, err := os.ReadFile(manifest)
		require.NoError(t, err)
		routes := strings.Count(string(content), "kind: TCPRoute")
		require.Positive(t, routes, "%s should contain a TCPRoute", manifest)

		t.Run(filepath.Base(manifest)+"/pre-1.6 uses v1alpha2", func(t *testing.T) {
			out := string(tcpRouteManifestForVersion(content, base.GwApiVersionMustParse("1.5.1")))
			require.Equal(t, routes, strings.Count(out, "apiVersion: gateway.networking.k8s.io/v1alpha2\nkind: TCPRoute"),
				"every TCPRoute should be rewritten to v1alpha2")
		})

		t.Run(filepath.Base(manifest)+"/1.6+ is unchanged", func(t *testing.T) {
			for _, v := range []string{"1.6.0", "1.7.0"} {
				require.Equal(t, string(content), string(tcpRouteManifestForVersion(content, base.GwApiVersionMustParse(v))))
			}
		})
	}
}
