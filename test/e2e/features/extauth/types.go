//go:build e2e

package extauth

import (
	"path/filepath"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/fsutils"
)

// Manifest files
var (
	// route to the shared base echo backend
	routeManifest                = getTestFile("route.yaml")
	gatewayWithRouteManifest     = getTestFile("common.yaml")
	extAuthManifest              = getTestFile("ext-authz-server.yaml")
	securedGatewayPolicyManifest = getTestFile("secured-gateway-policy.yaml")
	securedRouteManifest         = getTestFile("secured-route.yaml")
	insecureRouteManifest        = getTestFile("insecure-route.yaml")
	// ext_authz reading the body with the buffer filter staged ahead of it, and the same policy at
	// the buffer filter's default placement
	bufferedRouteManifest             = getTestFile("buffered-route.yaml")
	bufferedRouteDefaultStageManifest = getTestFile("buffered-route-default-stage.yaml")
	// an extension whose backend does not exist
	invalidExtensionManifest = getTestFile("invalid-extension.yaml")
	bufferingOptOutManifest  = getTestFile("buffering-opt-out.yaml")
)

func getTestFile(filename string) string {
	return filepath.Join(fsutils.MustGetThisDir(), "testdata", filename)
}
