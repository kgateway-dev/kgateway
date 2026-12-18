//go:build e2e

package accesslog

import (
	"path/filepath"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/fsutils"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/tests/base"
)

var (
	// manifests
	setupManifest       = filepath.Join(fsutils.MustGetThisDir(), "testdata", "setup.yaml")
	fileSinkManifest    = filepath.Join(fsutils.MustGetThisDir(), "testdata", "filesink.yaml")
	grpcServiceManifest = filepath.Join(fsutils.MustGetThisDir(), "testdata", "grpc.yaml")
	oTelManifest        = filepath.Join(fsutils.MustGetThisDir(), "testdata", "otel.yaml")
	tcpManifest         = filepath.Join(fsutils.MustGetThisDir(), "testdata", "tcp.yaml")

	// Core infrastructure objects that we need to track
	gatewayObjectMeta = metav1.ObjectMeta{
		Name:      "gateway",
		Namespace: "kgateway-base",
	}

	// TestAccessLogOnTCPListener
	tcpGatewayObjectMeta = metav1.ObjectMeta{
		Name:      "tcp-gateway",
		Namespace: "kgateway-base",
	}

	// TestAccessLogWithGrpcSink
	accessLoggerObjectMeta = metav1.ObjectMeta{
		Name:      "gateway-proxy-access-logger",
		Namespace: "kgateway-base",
	}

	setup = base.TestCase{
		Manifests: []string{setupManifest},
	}

	// test cases
	testCases = map[string]*base.TestCase{
		"TestAccessLogWithFileSink": {
			Manifests: []string{fileSinkManifest},
		},
		"TestAccessLogWithGrpcSink": {
			Manifests: []string{grpcServiceManifest},
		},
		"TestAccessLogWithOTelSink": {
			Manifests: []string{oTelManifest},
		},
		"TestAccessLogOnTCPListener": {
			Manifests:       []string{tcpManifest},
			MinGwApiVersion: base.GwApiRequireTcpRoutesV1,
		},
	}
)
