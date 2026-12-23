package gateway_test

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoyendpointv3 "github.com/envoyproxy/go-control-plane/envoy/config/endpoint/v3"
	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/kclient"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	apiserverschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	// Register the UuidRequestIdConfig proto type so that it can be unmarshaled from Any in tests
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/request_id/uuid/v3"

	"github.com/kgateway-dev/kgateway/v2/api/conditions"
	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	backendplugin "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/backend"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	reportssdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/fsutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/version"
	"github.com/kgateway-dev/kgateway/v2/test/testutils"
	translatortest "github.com/kgateway-dev/kgateway/v2/test/translator"
)

type translatorTestCase struct {
	inputFiles  []string
	outputFile  string
	gwNN        types.NamespacedName
	extraConfig translatortest.ExtraConfig
}

// TestMain sets the package-level state translation reads, once and before any test
// runs, so that the tests below can run in parallel.
//
// version.Version reaches translation output through the OTel access-log resource
// attributes (see access_logging_converter.go), so without pinning it a golden recorded
// from a locally stamped build would not match one recorded in CI.
//
// Every backend plugin reads the EC2 instance lister when it is built, but only a
// gateway with EnableAwsEc2Discovery set (the "AWS EC2 backend" case) ever lists.
func TestMain(m *testing.M) {
	version.Version = "v1.0.0-ci1"
	backendplugin.SetEc2InstancesForTest([]backendplugin.TestEc2Instance{{
		InstanceID: "i-1234567890",
		PrivateIP:  "10.0.0.10",
		Zone:       "us-east-1a",
		Tags: map[string]string{
			"app": "payments",
		},
	}})
	os.Exit(m.Run())
}

func TestBasic(t *testing.T) {
	test := func(t *testing.T, in translatorTestCase, settingOpts ...translatortest.SettingsOpts) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dir := fsutils.MustGetThisDir()

		// Prepend settings to true so they can be overwritten by settingOpts
		settingOpts = append([]translatortest.SettingsOpts{
			func(s *apisettings.Settings) {
				s.EnableExperimentalGatewayAPIFeatures = true
				s.EnableAuthMetadata = true
			},
		}, settingOpts...)

		inputFiles := make([]string, 0, len(in.inputFiles))
		for _, input := range in.inputFiles {
			inputFiles = append(inputFiles, filepath.Join(dir, "testutils/inputs/", input))
		}
		expectedProxyFile := filepath.Join(dir, "testutils/outputs/", in.outputFile)
		translatortest.TestTranslationWithExtraPlugins(t, ctx, inputFiles, expectedProxyFile, in.gwNN, in.extraConfig, settingOpts...)
	}

	t.Run("gateway with no routes should not add empty filter chain", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"gateway-only/gateway.yaml"},
			outputFile: "gateway-only/proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	// KGW_LISTENER_BIND_IPV6 decides the family the data-plane listeners bind. The
	// two cases share an input so the only difference in the goldens is the bind
	// address: the default binds the IPv6 wildcard with ipv4_compat so it still
	// accepts IPv4, and disabling it binds the IPv4 wildcard with no ipv4_compat,
	// which is the only thing that works on a node with IPv6 disabled.
	t.Run("gateway listener binds IPv6 by default", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-bind/gateway.yaml"},
			outputFile: "listener-bind/bind-ipv6.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("gateway listener binds IPv4 when ListenerBindIpv6 is disabled", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-bind/gateway.yaml"},
			outputFile: "listener-bind/bind-ipv4-only.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.ListenerBindIpv6 = false
		})
	})

	t.Run("gateway with no valid listeners should report correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"gateway-only/gateway-invalid-listener.yaml"},
			outputFile: "gateway-only/gateway-invalid-listener-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("gateway with TLS listener with TLS options", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"gateway-only/tls-options.yaml"},
			outputFile: "gateway-only/tls-options.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("gateway with TLS listener with multiple TLS certificates", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"gateway-only/tls-multiple-certificates.yaml"},
			outputFile: "gateway-only/tls-multiple-certificates.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("gateway with FrontendTLSConfig", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"frontendtlsconfig/basic.yaml"},
			outputFile: "frontendtlsconfig/basic.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	// Same as basic.yaml, but the caCertificateRefs spell the core API group as
	// "core" instead of "". The output must be identical to basic.yaml.
	t.Run("gateway with FrontendTLSConfig and core group CA certificate refs", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"frontendtlsconfig/core-group.yaml"},
			outputFile: "frontendtlsconfig/core-group.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("frontendtlsconfig with verify subject alt names missing ca certificate", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"frontendtlsconfig/verify-subject-alt-names-missing-ca.yaml"},
			outputFile: "frontendtlsconfig/verify-subject-alt-names-missing-ca.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("frontendtlsconfig with verify subject alt names and ListenerPolicy ca certificate", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"frontendtlsconfig/verify-subject-alt-names-listenerpolicy-ca.yaml"},
			outputFile: "frontendtlsconfig/verify-subject-alt-names-listenerpolicy-ca.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("frontendtlsconfig with invalid conditions", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"frontendtlsconfig/invalid-conditions.yaml"},
			outputFile: "frontendtlsconfig/invalid-conditions.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("frontendtlsconfig with unknown tls option", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"frontendtlsconfig/unknown-tls-option.yaml"},
			outputFile: "frontendtlsconfig/unknown-tls-option.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("frontendtlsconfig with ListenerSet in different namespace", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"frontendtlsconfig/listenerset-cross-ns.yaml"},
			outputFile: "frontendtlsconfig/listenerset-cross-ns.yaml",
			gwNN: types.NamespacedName{
				Namespace: "namespace-one",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("frontendtlsconfig with ListenerSet and cross-namespace ReferenceGrant", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"frontendtlsconfig/listenerset-cross-ns-refgrant.yaml"},
			outputFile: "frontendtlsconfig/listenerset-cross-ns-refgrant.yaml",
			gwNN: types.NamespacedName{
				Namespace: "namespace-one",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("httproutes with the same hostname intersection sort by route hostname specificity", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-routing/hostname-intersection-precedence.yaml"},
			outputFile: "http-routing/hostname-intersection-precedence.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("httproutes with the same hostname intersection sort by route hostname specificity before matches", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-routing/hostname-intersection-precedence-matches.yaml"},
			outputFile: "http-routing/hostname-intersection-precedence-matches.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("http gateway with basic routing", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-routing/basic.yaml"},
			outputFile: "http-routing-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("http gateway with custom class", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"custom-gateway-class"},
			outputFile: "custom-gateway-class.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("https gateway with basic routing", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"https-routing/gateway.yaml"},
			outputFile: "https-routing-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("https gateway with invalid certificate ref", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"https-routing/invalid-cert.yaml"},
			outputFile: "https-invalid-cert-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("http gateway with multiple listeners on the same port", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"multiple-listeners-http-routing"},
			outputFile: "multiple-listeners-http-routing-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "http",
			},
		})
	})

	t.Run("https gateway with multiple listeners on the same port", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"multiple-listeners-https-routing"},
			outputFile: "multiple-listeners-https-routing-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "http",
			},
		})
	})

	t.Run("http gateway with multiple routing rules and HeaderModifier filter", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-with-header-modifier"},
			outputFile: "http-with-header-modifier-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "gw",
			},
		})
	})

	t.Run("Gateway API route sorting", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"route-sort.yaml"},
			outputFile: "route-sort.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("weight based route sorting", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"route-sort-weighted.yaml"},
			outputFile: "route-sort-weighted.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.WeightedRoutePrecedence = true
		})
	})

	t.Run("httproute with missing backend reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-routing-missing-backend"},
			outputFile: "http-routing-missing-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("httproute with invalid backend reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-routing-invalid-backend"},
			outputFile: "http-routing-invalid-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("httproute with backend ref to an undefined port reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backends/backend-ref-port-not-found.yaml"},
			outputFile: "backends/backend-ref-port-not-found.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.EnableIstioIntegration = true
		})
	})

	t.Run("httproute with backend port error reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backends/backend-ref-port-error.yaml"},
			outputFile: "backends/backend-ref-port-error.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy merging", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/merge.yaml"},
			outputFile: "traffic-policy/merge.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy request mirror behavior", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/request-mirror.yaml"},
			outputFile: "traffic-policy/request-mirror.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy request mirror listener precedence", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/request-mirror-listener.yaml"},
			outputFile: "traffic-policy/request-mirror-listener.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with targetSelectors", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/label_based.yaml"},
			outputFile: "traffic-policy/label_based.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with targetSelectors and global policy attachment", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/label_based.yaml"},
			outputFile: "traffic-policy/label_based_global_policy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		},
			func(s *apisettings.Settings) {
				s.GlobalPolicyNamespace = "kgateway-system"
			})
	})

	t.Run("TrafficPolicy gRPC ExtAuth different attachment points", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extauth-grpc.yaml"},
			outputFile: "traffic-policy/extauth-grpc.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy HTTP ExtAuth different attachment points", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extauth-http.yaml"},
			outputFile: "traffic-policy/extauth-http.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy on backendRef with errors fails closed", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/backendref-policy-errors.yaml"},
			outputFile: "traffic-policy/backendref-policy-errors.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	// test the default and fully configured values for gRPC ExtAuth
	t.Run("TrafficPolicy gRPC ExtAuth Full Config", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extauth-grpc-full-config.yaml"},
			outputFile: "traffic-policy/extauth-grpc-full-config.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy ExtAuth disable request body buffering", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extauth-disable-request-body-buffering.yaml"},
			outputFile: "traffic-policy/extauth-disable-request-body-buffering.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	// test the default and fully configured values for HTTP ExtAuth
	t.Run("TrafficPolicy HTTP ExtAuth Full Config", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extauth-http-full-config.yaml"},
			outputFile: "traffic-policy/extauth-http-full-config.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy ExtAuth with cross-namespace GatewayExtension", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extauth-cross-namespace.yaml"},
			outputFile: "traffic-policy/extauth-cross-namespace.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy API Key Authentication at route level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/api-key-auth-route.yaml"},
			outputFile: "traffic-policy/api-key-auth-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy API Key Authentication at httproute level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/api-key-auth-httproute.yaml"},
			outputFile: "traffic-policy/api-key-auth-httproute.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy API Key Authentication at gateway level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/api-key-auth-gateway.yaml"},
			outputFile: "traffic-policy/api-key-auth-gateway.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy API Key Authentication route override gateway", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/api-key-auth-override.yaml"},
			outputFile: "traffic-policy/api-key-auth-override.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy API Key Authentication route override gateway with sectionName", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/api-key-auth-override-section.yaml"},
			outputFile: "traffic-policy/api-key-auth-override-section.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy API Key Authentication with SecretRef", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/api-key-auth-secretref.yaml"},
			outputFile: "traffic-policy/api-key-auth-secretref.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy API Key Authentication with SecretRef and ReferenceGrant", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/api-key-auth-secretref-with-refgrant.yaml"},
			outputFile: "traffic-policy/api-key-auth-secretref-with-refgrant.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy API Key Authentication with SecretSelector and ReferenceGrant", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/api-key-auth-selector-with-refgrant.yaml"},
			outputFile: "traffic-policy/api-key-auth-selector-with-refgrant.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy API Key Authentication with SecretSelector no matching secrets", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/api-key-auth-selector-no-matching-secret.yaml"},
			outputFile: "traffic-policy/api-key-auth-selector-no-matching-secret.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with fail open rate limiting", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/fail-open"},
			outputFile: "traffic-policy/fail-open.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with rate limiting for extension ref", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/filter-extension-ref"},
			outputFile: "traffic-policy/filter-extension-ref.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with rate limiting on gateway section attachment", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/gateway-section-attachment"},
			outputFile: "traffic-policy/gateway-section-attachment.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Basic auth with inline users at route level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"basic-auth/inline-users-route.yaml"},
			outputFile: "basic-auth/inline-users-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Basic auth with secret reference", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"basic-auth/secret-ref.yaml"},
			outputFile: "basic-auth/secret-ref.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Basic auth at gateway level with route override", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"basic-auth/gateway-with-route-override.yaml"},
			outputFile: "basic-auth/gateway-with-route-override.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Basic auth disabled at route level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"basic-auth/route-disable.yaml"},
			outputFile: "basic-auth/route-disable.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with local rate limiting configurable percentage", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/local-rate-limit-configurable-percentage.yaml"},
			outputFile: "traffic-policy/local-rate-limit-configurable-percentage.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with local rate limiting shared across the gateway", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/local-rate-limit-share-across-gateway.yaml"},
			outputFile: "traffic-policy/local-rate-limit-share-across-gateway.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	// Envoy rejects local_cluster_rate_limit unless the bootstrap names a local cluster, so the
	// strict validation bootstrap must set one like the proxy bootstrap does, or the targeted
	// route rule is replaced with a 500.
	t.Run("TrafficPolicy with local rate limiting shared across the gateway in strict mode", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/local-rate-limit-share-across-gateway.yaml"},
			outputFile: "traffic-policy/local-rate-limit-share-across-gateway.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.ValidationMode = apisettings.ValidationStrict
		})
	})

	t.Run("TrafficPolicy with local and global rate limiting combined", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/local-and-global-combined"},
			outputFile: "traffic-policy/local-and-global-combined.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with multi-dimensional rate limiting descriptors", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/multi-dimensional-descriptors"},
			outputFile: "traffic-policy/multi-dimensional-descriptors.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with multiple descriptors OR rate limiting", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/multiple-descriptors-or"},
			outputFile: "traffic-policy/multiple-descriptors-or.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with multiple headers single descriptor rate limiting", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/multiple-headers-single-descriptor"},
			outputFile: "traffic-policy/multiple-headers-single-descriptor.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with rate limiting on route section attachment", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/route-section-attachment"},
			outputFile: "traffic-policy/route-section-attachment.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy ExtProc different attachment points", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extproc.yaml"},
			outputFile: "traffic-policy/extproc.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("TrafficPolicy ExtProc Full Config", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extproc-full-config.yaml"},
			outputFile: "traffic-policy/extproc-full-config.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy ExtProc with cross-namespace GatewayExtension", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extproc-cross-namespace.yaml"},
			outputFile: "traffic-policy/extproc-cross-namespace.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	// ReferenceGrantMode: Off — BackendRef to another namespace allowed without ReferenceGrant
	t.Run("ReferenceGrantMode Off allows BackendRef to another namespace without ReferenceGrant", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"reference-grant-mode/off-backendref-no-grant.yaml"},
			outputFile: "reference-grant-mode/off-backendref-no-grant.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.ReferenceGrantMode = apisettings.ReferenceGrantOff
		})
	})

	// ReferenceGrantMode: Permissive — ExtensionRef to another namespace allowed without ReferenceGrant
	t.Run("ReferenceGrantMode Permissive allows cross-namespace ExtensionRef without ReferenceGrant", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"reference-grant-mode/permissive-extensionref-no-grant.yaml"},
			outputFile: "reference-grant-mode/permissive-extensionref-no-grant.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.ReferenceGrantMode = apisettings.ReferenceGrantPermissive
		})
	})

	// ReferenceGrantMode: Strict — ExtensionRef to another namespace rejected when ReferenceGrant is missing
	t.Run("ReferenceGrantMode Strict rejects cross-namespace ExtensionRef without ReferenceGrant", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"reference-grant-mode/strict-extensionref-no-grant.yaml"},
			outputFile: "reference-grant-mode/strict-extensionref-no-grant.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.ReferenceGrantMode = apisettings.ReferenceGrantStrict
		})
	})

	// ReferenceGrantMode: Strict — ExtensionRef to another namespace allowed when ReferenceGrant is present
	t.Run("ReferenceGrantMode Strict allows cross-namespace ExtensionRef with ReferenceGrant", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"reference-grant-mode/strict-extensionref-with-grant.yaml"},
			outputFile: "reference-grant-mode/strict-extensionref-with-grant.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.ReferenceGrantMode = apisettings.ReferenceGrantStrict
		})
	})

	t.Run("TrafficPolicy ExtAuth deep merge", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extauth-deep-merge.yaml"},
			outputFile: "traffic-policy/extauth-deep-merge.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		},
			func(s *apisettings.Settings) {
				s.PolicyMerge = `{"trafficPolicy":{"extAuth":"DeepMerge"}}`
			})
	})

	t.Run("TrafficPolicy ExtProc deep merge", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extproc-deep-merge.yaml"},
			outputFile: "traffic-policy/extproc-deep-merge.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		},
			func(s *apisettings.Settings) {
				s.PolicyMerge = `{"trafficPolicy":{"extProc":"DeepMerge"}}`
			})
	})

	t.Run("TrafficPolicy ExtProc with overrides", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extproc-overrides.yaml"},
			outputFile: "traffic-policy/extproc-overrides.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("TrafficPolicy ExtProc with configurable filter stage", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extproc-filter-stage.yaml"},
			outputFile: "traffic-policy/extproc-filter-stage.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("TrafficPolicy ExtProc with after-route stage becomes upstream http filter", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extproc-after-route-stage.yaml"},
			outputFile: "traffic-policy/extproc-after-route-stage.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("TrafficPolicy ExtProc mixed stages before-AuthN in httpFilters and after-route in upstreamHttpFilters", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/extproc-mixed-stages.yaml"},
			outputFile: "traffic-policy/extproc-mixed-stages.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("TrafficPolicy Transformation deep merge", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/transformation-deep-merge.yaml"},
			outputFile: "traffic-policy/transformation-deep-merge.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		},
			func(s *apisettings.Settings) {
				s.PolicyMerge = `{"trafficPolicy":{"transformation":"DeepMerge"}}`
			})
	})

	// Default to deep merge but on conflict, fallback to shallow merge
	t.Run("TrafficPolicy ACL route level override with conflict fallback to shallow merge", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/acl-conflict-fallback-to-shallow-merge.yaml"},
			outputFile: "traffic-policy/acl-conflict-fallback-to-shallow-merge.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	// Default to deep merge, so rules are union together
	t.Run("TrafficPolicy ACL multiple policies default deep merge", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/acl-merge.yaml"},
			outputFile: "traffic-policy/acl-merge-deep.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	// Same input as above but force PolicyMerge to shallowMerge
	// means only the highest-priority policy (policy b, weight=5) wins per route;
	// policy a is skipped entirely and its rules never appear in the output.
	t.Run("TrafficPolicy ACL multiple policies default merge", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/acl-merge.yaml"},
			outputFile: "traffic-policy/acl-merge-shallow.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		},
			func(s *apisettings.Settings) {
				s.PolicyMerge = `{"trafficPolicy":{"acl":"ShallowMerge"}}`
			})
	})

	// Four delegation scenarios, one per inherited-policy-priority annotation value.
	// PolicyMerge is left at the default (no override) to show the annotation-driven behavior.
	t.Run("TrafficPolicy ACL route delegation", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/acl-route-delegation.yaml"},
			outputFile: "traffic-policy/acl-route-delegation.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("TrafficPolicy Transformation skip body buffering", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/transformation-skip-body-buffering.yaml"},
			outputFile: "traffic-policy/transformation-skip-body-buffering.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("TrafficPolicy transformation set metadata", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/transformation-set-metadata.yaml"},
			outputFile: "traffic-policy/transformation-set-metadata.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("Load balancer with hash policies", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"loadbalancer/hash-policies.yaml"},
			outputFile: "loadbalancer/hash-policies.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with buffer attached to gateway", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/buffer-gateway.yaml"},
			outputFile: "traffic-policy/buffer-gateway.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with buffer attached to route", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/buffer-route.yaml"},
			outputFile: "traffic-policy/buffer-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with buffer filter stage", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/buffer-filter-stage.yaml"},
			outputFile: "traffic-policy/buffer-filter-stage.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("TrafficPolicy with HTTP upgrades attached to route", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/http-upgrade-route.yaml"},
			outputFile: "traffic-policy/http-upgrade-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with stat prefix attached to route", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/stat-prefix.yaml"},
			outputFile: "traffic-policy/stat-prefix.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with internal redirect attached to route", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/internal-redirect-route.yaml"},
			outputFile: "traffic-policy/internal-redirect-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy internal redirect targeting Gateway with route override", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/internal-redirect-gateway.yaml"},
			outputFile: "traffic-policy/internal-redirect-gateway.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with fault injection attached to route", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/fault-injection-route.yaml"},
			outputFile: "traffic-policy/fault-injection-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with fault injection attached to gateway", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/fault-injection-gateway.yaml"},
			outputFile: "traffic-policy/fault-injection-gateway.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with fault injection disable overriding gateway policy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/fault-injection-disable.yaml"},
			outputFile: "traffic-policy/fault-injection-disable.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with header modifiers attached to gateway", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/header-modifiers-gateway.yaml"},
			outputFile: "traffic-policy/header-modifiers-gateway.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with header modifiers attached to routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/header-modifiers-route.yaml"},
			outputFile: "traffic-policy/header-modifiers-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with header modifiers attached to routes listenerset and gateway", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/header-modifiers-all.yaml"},
			outputFile: "traffic-policy/header-modifiers-all.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})
	t.Run("TrafficPolicy with header modifiers from secret (same namespace)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/header-modifiers-from-secret.yaml"},
			outputFile: "traffic-policy/header-modifiers-from-secret.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with header modifiers from secret (cross namespace with ReferenceGrant)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/header-modifiers-from-secret-cross-namespace.yaml"},
			outputFile: "traffic-policy/header-modifiers-from-secret-cross-namespace.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with header modifiers from secret (cross namespace, no ReferenceGrant)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/header-modifiers-from-secret-cross-namespace-no-refgrant.yaml"},
			outputFile: "traffic-policy/header-modifiers-from-secret-cross-namespace-no-refgrant.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with header modifiers from secret (policy and secret in different namespace from Gateway)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/header-modifiers-from-secret-policy-cross-namespace.yaml"},
			outputFile: "traffic-policy/header-modifiers-from-secret-policy-cross-namespace.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with header modifiers from secret (key/name defaulting)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/header-modifiers-from-secret-key-defaulting.yaml"},
			outputFile: "traffic-policy/header-modifiers-from-secret-key-defaulting.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with header modifiers from secret (all keys)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/header-modifiers-from-secret-all-keys.yaml"},
			outputFile: "traffic-policy/header-modifiers-from-secret-all-keys.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with compression Policy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/compression-route.yaml"},
			outputFile: "traffic-policy/compression-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})
	t.Run("TrafficPolicy with decompression Policy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/decompression-route.yaml"},
			outputFile: "traffic-policy/decompression-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with multi-codec request decompression", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/decompression-multi-codec-route.yaml"},
			outputFile: "traffic-policy/decompression-multi-codec-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with request decompression disabled", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/decompression-disable-route.yaml"},
			outputFile: "traffic-policy/decompression-disable-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with gRPC-Web enabled on the Gateway and disabled on a route", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/grpc-web.yaml"},
			outputFile: "traffic-policy/grpc-web.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with brotli compression Policy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/brotli-compression-route.yaml"},
			outputFile: "traffic-policy/brotli-compression-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with zstd compression Policy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/zstd-compression-route.yaml"},
			outputFile: "traffic-policy/zstd-compression-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with multi-codec compression negotiation", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/compression-negotiation-route.yaml"},
			outputFile: "traffic-policy/compression-negotiation-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy compression codec conflict resolves by precedence", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/compression-codec-conflict.yaml"},
			outputFile: "traffic-policy/compression-codec-conflict.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with compression disabled", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/compression-disable-route.yaml"},
			outputFile: "traffic-policy/compression-disable-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with url rewrite", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/url-rewrite.yaml"},
			outputFile: "traffic-policy/url-rewrite.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with route tracing sampling overrides", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/route-tracing-sampling.yaml"},
			outputFile: "traffic-policy/route-tracing-sampling.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with route tracing disabled", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/route-tracing-disable.yaml"},
			outputFile: "traffic-policy/route-tracing-disable.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with route tracing custom tags", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/route-tracing-custom-tags.yaml"},
			outputFile: "traffic-policy/route-tracing-custom-tags.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tcp route attached through two parentRefs does not conflict with itself", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tcp-routing/duplicate-parentref.yaml"},
			outputFile: "tcp-routing/duplicate-parentref.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tcp route accepted only on the parentRefs attached to the listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tcp-routing/unmatched-parentref.yaml"},
			outputFile: "tcp-routing/unmatched-parentref.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tcp gateway with basic routing", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tcp-routing/basic.yaml"},
			outputFile: "tcp-routing/basic-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tcproute with missing backend reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tcp-routing/missing-backend.yaml"},
			outputFile: "tcp-routing/missing-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tcproute with invalid backend reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tcp-routing/invalid-backend.yaml"},
			outputFile: "tcp-routing/invalid-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tcproute referencing an HTTP-only backend kind reports InvalidKind", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tcp-routing/unsupported-backend-kind.yaml"},
			outputFile: "tcp-routing/unsupported-backend-kind.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tcproute referencing an unrestricted backend kind resolves", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tcp-routing/static-backend.yaml"},
			outputFile: "tcp-routing/static-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tcp gateway with multiple backend services", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tcp-routing/multi-backend.yaml"},
			outputFile: "tcp-routing/multi-backend-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-tcp-gateway",
			},
		})
	})

	t.Run("tls gateway with tcproute", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tcp-routing/tls.yaml"},
			outputFile: "tcp-routing/tls.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tls gateway serving multiple certificates with tcproute", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tcp-routing/tls-multiple-certificates.yaml"},
			outputFile: "tcp-routing/tls-multiple-certificates.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tls route accepted only on the parentRefs attached to the listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/unmatched-parentref.yaml"},
			outputFile: "tls-routing/unmatched-parentref.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tls gateway with basic routing", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/basic.yaml"},
			outputFile: "tls-routing/basic-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tlsroute narrower than its listener under a wildcard https listener on the same port", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/tlsroute-narrower-than-listener-under-https-wildcard.yaml"},
			outputFile: "tls-routing/tlsroute-narrower-than-listener-under-https-wildcard.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tls listeners of a port sharing an SNI domain give it to the more specific listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/sni-shared-across-listeners.yaml"},
			outputFile: "tls-routing/sni-shared-across-listeners.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tlsroute does not take the SNI domain of a more specific https listener on the port", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/sni-shared-with-https-listener.yaml"},
			outputFile: "tls-routing/sni-shared-with-https-listener.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tls listeners whose filter chains all lose their SNI domains report the port as not programmed", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/sni-lost-leaves-port-empty.yaml"},
			outputFile: "tls-routing/sni-lost-leaves-port-empty.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tlsroute that repeats a hostname matches it once", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/tlsroute-repeated-hostname.yaml"},
			outputFile: "tls-routing/tlsroute-repeated-hostname.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tls listener whose filter chains all lose their SNI domains still reports an invalid certificate", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/sni-lost-listener-invalid-cert.yaml"},
			outputFile: "tls-routing/sni-lost-listener-invalid-cert.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tlsroute with missing backend reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/missing-backend.yaml"},
			outputFile: "tls-routing/missing-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tlsroute with invalid backend reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/invalid-backend.yaml"},
			outputFile: "tls-routing/invalid-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tlsroute referencing an HTTP-only backend kind reports InvalidKind", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/unsupported-backend-kind.yaml"},
			outputFile: "tls-routing/unsupported-backend-kind.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tlsroute referencing an unrestricted backend kind resolves", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/static-backend.yaml"},
			outputFile: "tls-routing/static-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tls gateway with multiple backend services", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/multi-backend.yaml"},
			outputFile: "tls-routing/multi-backend-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tlsroutes with the same hostname intersection resolve by route hostname specificity", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/hostname-intersection-precedence.yaml"},
			outputFile: "tls-routing/hostname-intersection-precedence.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tlsroute losing its SNI domain through two parentRefs is conflicted on both", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/hostname-intersection-precedence-duplicate-parentref.yaml"},
			outputFile: "tls-routing/hostname-intersection-precedence-duplicate-parentref.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("tls gateway with TLSRoute and TLS termination", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"tls-routing/tls-terminate.yaml"},
			outputFile: "tls-routing/tls-terminate-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("grpc gateway with basic routing", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"grpc-routing/basic.yaml"},
			outputFile: "grpc-routing/basic-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("grpcroute with missing backend reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"grpc-routing/missing-backend.yaml"},
			outputFile: "grpc-routing/missing-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("grpcroute with invalid backend reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"grpc-routing/invalid-backend.yaml"},
			outputFile: "grpc-routing/invalid-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("grpc gateway with multiple backend services", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"grpc-routing/multi-backend.yaml"},
			outputFile: "grpc-routing/multi-backend-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-grpc-gateway",
			},
		})
	})

	t.Run("grpc route with https listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"grpc-routing/https-listener.yaml"},
			outputFile: "grpc-routing/https-listener.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Basic service backend", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backends/basic.yaml"},
			outputFile: "backends/basic.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
			// the fixture routes to a backend of the fake plugin-contributed kind
			extraConfig: translatortest.ExtraConfig{RegisterTestBackendPlugin: true},
		})
	})

	t.Run("AWS Lambda backend", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backends/aws_lambda.yaml"},
			outputFile: "backends/aws_lambda.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("AWS Lambda backend with AssumeRole auth", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backends/aws_lambda_assume_role.yaml"},
			outputFile: "backends/aws_lambda_assume_role.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("AWS Lambda backend with AssumeRole auth in strict mode", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backends/aws_lambda_assume_role.yaml"},
			outputFile: "backends/aws_lambda_assume_role_strict.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.ValidationMode = apisettings.ValidationStrict
		})
	})

	// The EC2 instances this case discovers are installed by TestMain.
	t.Run("AWS EC2 backend", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backends/aws_ec2.yaml"},
			outputFile: "backends/aws_ec2.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.EnableAwsEc2Discovery = true
		})
	})

	t.Run("GCP backend", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backends/gcp_backend.yaml"},
			outputFile: "backends/gcp_backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Priority groups backend", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backends/priority_groups.yaml"},
			outputFile: "backends/priority_groups.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	// The golden deliberately emits NO cluster for the invalid Backend, even
	// though the route still names it. That is what makes the rest of the
	// fixture work: route replacement already puts
	// clusterNotFoundResponseCode: INTERNAL_SERVER_ERROR on the route, and that
	// only fires when the cluster is genuinely absent. Emitting an endpointless
	// STATIC cluster instead — as translation did before backends were split
	// into a shared base and per-client overlays — left the cluster present, so
	// the declared 500 was dead config and a request got 503 (no healthy
	// upstream) from an empty cluster. The name is still carried in the errored
	// set, so publication treats it as failed-closed rather than as a missing
	// reference to wait for.
	t.Run("Priority groups backend with non-static member reports error", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backends/priority_groups_aws_error.yaml"},
			outputFile: "backends/priority_groups_aws_error.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("DFP Backend with TLS", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"dfp/tls.yaml"},
			outputFile: "dfp/tls.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("DFP Backend with simple", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"dfp/simple.yaml"},
			outputFile: "dfp/simple.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend TLS Policy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendtlspolicy/tls.yaml"},
			outputFile: "backendtlspolicy/tls.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend TLS Policy with TLS extension options", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendtlspolicy/tls-options.yaml"},
			outputFile: "backendtlspolicy/tls-options.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend TLS Policy with sectionName", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendtlspolicy/tls-section-name.yaml"},
			outputFile: "backendtlspolicy/tls-section-name.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend TLS Policy with terminated TLSRoute", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{
				"tls-routing/tls-terminate.yaml",
				"backendtlspolicy/tlsroute-terminated.yaml",
			},
			outputFile: "backendtlspolicy/tlsroute-terminated.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend TLS Policy with terminated TLSRoute invalid CA", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{
				"tls-routing/tls-terminate.yaml",
				"backendtlspolicy/tlsroute-terminated-invalid.yaml",
			},
			outputFile: "backendtlspolicy/tlsroute-terminated-invalid.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend TLS Policy with SAN", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendtlspolicy/tls-san.yaml"},
			outputFile: "backendtlspolicy/tls-san.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend TLS Policy on unrouted targets", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendtlspolicy/unrouted.yaml"},
			outputFile: "backendtlspolicy/unrouted.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend TLS Policy conflict resolution", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendtlspolicy/conflict-resolution.yaml"},
			outputFile: "backendtlspolicy/conflict-resolution.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend TLS Policy with Gateway backend client certificate", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendtlspolicy/gateway-client-certificate.yaml"},
			outputFile: "backendtlspolicy/gateway-client-certificate.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Proxy with no routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"edge-cases/no_route.yaml"},
			outputFile: "no_route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Direct response", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"directresponse/manifest.yaml"},
			outputFile: "directresponse.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("DirectResponse with missing reference reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"directresponse/missing-ref.yaml"},
			outputFile: "directresponse/missing-ref.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("DirectResponse with overlapping filters reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"directresponse/overlapping-filters.yaml"},
			outputFile: "directresponse/overlapping-filters.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("DirectResponse with invalid backendRef filter reports correctly", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"directresponse/invalid-backendref-filter.yaml"},
			outputFile: "directresponse/invalid-backendref-filter.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("DirectResponse with text body format", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"directresponse/body-format-text.yaml"},
			outputFile: "directresponse/body-format-text.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("DirectResponse with JSON body format", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"directresponse/body-format-json.yaml"},
			outputFile: "directresponse/body-format-json.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("DirectResponse with content type in body format", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"directresponse/body-format-content-type.yaml"},
			outputFile: "directresponse/body-format-content-type.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("attach xRoute source metadata to Envoy routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"route-source-metadata/basic.yaml"},
			outputFile: "route-source-metadata/basic.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.EnableRouteSourceMetadata = true
		})
	})

	t.Run("attach xRoute source metadata to direct response routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"route-source-metadata/direct-response.yaml"},
			outputFile: "route-source-metadata/direct-response.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.EnableRouteSourceMetadata = true
		})
	})

	t.Run("HTTPRoutes with builtin timeout and retry", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"httproute-timeout-retry/builtin.yaml"},
			outputFile: "httproute-timeout-retry-proxy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy timeout and retry", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/timeout-retry.yaml"},
			outputFile: "traffic-policy/timeout-retry.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy HTTPS retry", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/https-retry.yaml"},
			outputFile: "traffic-policy/https-retry.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy HTTP retry", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/http-retry.yaml"},
			outputFile: "traffic-policy/http-retry.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy listener retry fans out to routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/listener-retry.yaml"},
			outputFile: "traffic-policy/listener-retry.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy timeout attached to GRPCRoute", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/grpcroute-timeout.yaml"},
			outputFile: "traffic-policy/grpcroute-timeout.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy timeout targeting Gateway", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/timeout-gateway.yaml"},
			outputFile: "traffic-policy/timeout-gateway.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy timeout targeting whole Gateway (HTTP and HTTPS listeners)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/timeout-gateway-whole.yaml"},
			outputFile: "traffic-policy/timeout-gateway-whole.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy timeout targeting Gateway HTTP listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/timeout-gateway-http-listener.yaml"},
			outputFile: "traffic-policy/timeout-gateway-http-listener.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy timeout targeting Gateway HTTPS listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/timeout-gateway-https-listener.yaml"},
			outputFile: "traffic-policy/timeout-gateway-https-listener.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("http gateway with session persistence (cookie)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"session-persistence/cookie.yaml"},
			outputFile: "session-persistence/cookie.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("http gateway with session persistence (header)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"session-persistence/header.yaml"},
			outputFile: "session-persistence/header.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("http gateway with BackendConfigPolicy session persistence (cookie)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"session-persistence/backendconfigpolicy-cookie.yaml"},
			outputFile: "session-persistence/backendconfigpolicy-cookie.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("http gateway with BackendConfigPolicy session persistence (header)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"session-persistence/backendconfigpolicy-header.yaml"},
			outputFile: "session-persistence/backendconfigpolicy-header.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("http gateway with BackendConfigPolicy session persistence (generated cookie name)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"session-persistence/backendconfigpolicy-generated-name.yaml"},
			outputFile: "session-persistence/backendconfigpolicy-generated-name.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("http gateway with BackendConfigPolicy session persistence (traffic split)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"session-persistence/backendconfigpolicy-split.yaml"},
			outputFile: "session-persistence/backendconfigpolicy-split.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("http gateway with BackendConfigPolicy session persistence (precedence over route rule)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"session-persistence/backendconfigpolicy-precedence.yaml"},
			outputFile: "session-persistence/backendconfigpolicy-precedence.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("http gateway with BackendConfigPolicy session persistence (partially valid)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"session-persistence/backendconfigpolicy-partially-valid.yaml"},
			outputFile: "session-persistence/backendconfigpolicy-partially-valid.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with upgrades", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"https-listener-pol/upgrades.yaml"},
			outputFile: "https-listener-pol/upgrades.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with healthCheck", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/route-and-pol.yaml"},
			outputFile: "listener-policy-http/route-and-pol.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with idleTimeout", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/idle-timeout.yaml"},
			outputFile: "listener-policy-http/idle-timeout.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with http2ProtocolOptions", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/http2-protocol-options.yaml"},
			outputFile: "listener-policy-http/http2-protocol-options.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with tcpKeepalive", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/tcp-keepalive.yaml"},
			outputFile: "listener-policy-http/tcp-keepalive.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with preserveHttp1HeaderCase", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/preserve-http1-header-case.yaml"},
			outputFile: "listener-policy-http/preserve-http1-header-case.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with useRemoteAddress absent", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/use-remote-addr-absent.yaml"},
			outputFile: "listener-policy-http/use-remote-addr-absent.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with useRemoteAddress true", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/use-remote-addr-true.yaml"},
			outputFile: "listener-policy-http/use-remote-addr-true.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with useRemoteAddress false", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/use-remote-addr-false.yaml"},
			outputFile: "listener-policy-http/use-remote-addr-false.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with preserveExternalRequestId true", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/preserve-external-request-id.yaml"},
			outputFile: "listener-policy-http/preserve-external-request-id.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with generateRequestId false", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/generate-request-id-false.yaml"},
			outputFile: "listener-policy-http/generate-request-id-false.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with serverName set", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/server-name-set.yaml"},
			outputFile: "listener-policy-http/server-name-set.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with serverName set on specific port", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/server-name-per-port.yaml"},
			outputFile: "listener-policy-http/server-name-per-port.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with skipXFFAppend absent", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/skip-xff-append-absent.yaml"},
			outputFile: "listener-policy-http/skip-xff-append-absent.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with skipXFFAppend true", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/skip-xff-append-true.yaml"},
			outputFile: "listener-policy-http/skip-xff-append-true.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with skipXFFAppend false", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/skip-xff-append-false.yaml"},
			outputFile: "listener-policy-http/skip-xff-append-false.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with xffNumTrustedHops", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/xff-num-trusted-hops.yaml"},
			outputFile: "listener-policy-http/xff-num-trusted-hops.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with xffNumTrustedHops and useRemoteAddress false", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/xff-num-trusted-hops-extension.yaml"},
			outputFile: "listener-policy-http/xff-num-trusted-hops-extension.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with xffTrustedCIDRs", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/xff-trusted-cidrs.yaml"},
			outputFile: "listener-policy-http/xff-trusted-cidrs.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with xffTrustedCIDRs and skipXFFAppend false", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/xff-trusted-cidrs-no-skip-append.yaml"},
			outputFile: "listener-policy-http/xff-trusted-cidrs-no-skip-append.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with acceptHttp10", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/accept-http10.yaml"},
			outputFile: "listener-policy-http/accept-http10.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with normalizePath false", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/normalize-path-false.yaml"},
			outputFile: "listener-policy-http/normalize-path-false.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with mergeSlashes false", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/merge-slashes-false.yaml"},
			outputFile: "listener-policy-http/merge-slashes-false.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with pathWithEscapedSlashesAction", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/path-with-escaped-slashes-action.yaml"},
			outputFile: "listener-policy-http/path-with-escaped-slashes-action.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with defaultHostForHttp10", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/default-host-for-http10.yaml"},
			outputFile: "listener-policy-http/default-host-for-http10.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with defaultHostForHttp10 and no acceptHttp10", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/default-host-for-http10-without-accept-http10.yaml"},
			outputFile: "listener-policy-http/default-host-for-http10-without-accept-http10.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with localReplies", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/local-reply-config.yaml"},
			outputFile: "listener-policy-http/local-reply-config.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy merging", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/merge.yaml"},
			outputFile: "listener-policy-http/merge.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with early header mutations (add/set/remove)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/early-header-mutation.yaml"},
			outputFile: "listener-policy-http/early-header-mutation.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with forwardClientCertDetails (AppendForward)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/forward-client-cert-details.yaml"},
			outputFile: "listener-policy-http/forward-client-cert-details.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with maxRequestHeadersKb", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/max-request-headers-kb.yaml"},
			outputFile: "listener-policy-http/max-request-headers-kb.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with maxRequestsPerConnection", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/max-requests-per-connection.yaml"},
			outputFile: "listener-policy-http/max-requests-per-connection.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with maxRequestsPerConnection set to zero", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/max-requests-per-connection-zero.yaml"},
			outputFile: "listener-policy-http/max-requests-per-connection-zero.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with maxRequestsPerConnection and idleTimeout", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/max-requests-per-connection-with-idle-timeout.yaml"},
			outputFile: "listener-policy-http/max-requests-per-connection-with-idle-timeout.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy maxRequestsPerConnection merge conflict", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/max-requests-per-connection-merge-conflict.yaml"},
			outputFile: "listener-policy-http/max-requests-per-connection-merge-conflict.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with grpcStats statsForAllMethods and enableUpstreamStats", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/grpc-stats.yaml"},
			outputFile: "listener-policy-http/grpc-stats.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with grpcStats methodAllowlist", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/grpc-stats-method-allowlist.yaml"},
			outputFile: "listener-policy-http/grpc-stats-method-allowlist.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with maxHeadersCount", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/max-headers-count.yaml"},
			outputFile: "listener-policy-http/max-headers-count.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with maxHeadersCount and maxRequestsPerConnection", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/max-headers-count-with-max-requests.yaml"},
			outputFile: "listener-policy-http/max-headers-count-with-max-requests.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy maxHeadersCount merge conflict", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/max-headers-count-merge-conflict.yaml"},
			outputFile: "listener-policy-http/max-headers-count-merge-conflict.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with stripHostPortMode AnyPort", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/strip-host-port-any-port.yaml"},
			outputFile: "listener-policy-http/strip-host-port-any-port.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with stripTrailingHostDot", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/strip-trailing-host-dot.yaml"},
			outputFile: "listener-policy-http/strip-trailing-host-dot.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy_proxy100Continue", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/proxy-100-continue.yaml"},
			outputFile: "listener-policy-http/proxy-100-continue.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with stripHostPortMode MatchingPort", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/strip-host-port-matching-port.yaml"},
			outputFile: "listener-policy-http/strip-host-port-matching-port.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with uuidRequestIdConfig explicit false", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/request-id-config-explicit.yaml"},
			outputFile: "listener-policy-http/request-id-config-explicit.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with uuidRequestIdConfig defaults", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/request-id-config-defaults.yaml"},
			outputFile: "listener-policy-http/request-id-config-defaults.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with uuidRequestIdConfig mixed values", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/request-id-config-mixed.yaml"},
			outputFile: "listener-policy-http/request-id-config-mixed.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Service with appProtocol=kubernetes.io/h2c", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backend-protocol/svc-h2c.yaml"},
			outputFile: "backend-protocol/svc-h2c.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with opentelemetry attributes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/opentelemetry.yaml"},
			outputFile: "listener-policy-http/opentelemetry.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with tracing operation and upstreamOperation", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/opentelemetry-operation.yaml"},
			outputFile: "listener-policy-http/opentelemetry-operation.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with opentelemetry http service", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/opentelemetry-http.yaml"},
			outputFile: "listener-policy-http/opentelemetry-http.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with opentelemetry http service and BackendTLSPolicy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/opentelemetry-http-tls.yaml"},
			outputFile: "listener-policy-http/opentelemetry-http-tls.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with opentelemetry http service and BackendConfigPolicy TLS", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/opentelemetry-http-backendconfigpolicy-tls.yaml"},
			outputFile: "listener-policy-http/opentelemetry-http-backendconfigpolicy-tls.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with runtime filter", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy-http/runtime-filter.yaml"},
			outputFile: "listener-policy-http/runtime-filter.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Service with appProtocol=kubernetes.io/ws", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backend-protocol/svc-ws.yaml"},
			outputFile: "backend-protocol/svc-ws.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Service with appProtocol=anything", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backend-protocol/svc-default.yaml"},
			outputFile: "backend-protocol/svc-default.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Static Backend with appProtocol=kubernetes.io/h2c", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backend-protocol/backend-h2c.yaml"},
			outputFile: "backend-protocol/backend-h2c.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Static Backend with appProtocol=kubernetes.io/ws", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backend-protocol/backend-ws.yaml"},
			outputFile: "backend-protocol/backend-ws.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Static Backend with no appProtocol", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backend-protocol/backend-default.yaml"},
			outputFile: "backend-protocol/backend-default.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with LB Config", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/lb-config.yaml"},
			outputFile: "backendconfigpolicy/lb-config.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with LB UseHostnameForHashing", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/lb-usehostnameforhashing.yaml"},
			outputFile: "backendconfigpolicy/lb-usehostnameforhashing.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with DNS settings", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/dns.yaml"},
			outputFile: "backendconfigpolicy/dns.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	// dns.lookupFamily overrides the cluster-wide KGW_DNS_LOOKUP_FAMILY, which is
	// what lets a single-stack cluster reach the other family for one backend.
	t.Run("Backend Config Policy with DNS lookup family", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/dns-lookup-family.yaml"},
			outputFile: "backendconfigpolicy/dns-lookup-family.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with Health Check", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/healthcheck.yaml"},
			outputFile: "backendconfigpolicy/healthcheck.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with Health Check on Static Backend", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/healthcheck-static-backend.yaml"},
			outputFile: "backendconfigpolicy/healthcheck-static-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with OutlierDetection", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/outlierdetection.yaml"},
			outputFile: "backendconfigpolicy/outlierdetection.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with Common HTTP Protocol - HTTP backend", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/commonhttpprotocol-httpbackend.yaml"},
			outputFile: "backendconfigpolicy/commonhttpprotocol-httpbackend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with Common HTTP Protocol - HTTP2 backend", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/commonhttpprotocol-http2backend.yaml"},
			outputFile: "backendconfigpolicy/commonhttpprotocol-http2backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with HTTP2 Protocol Options", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/http2.yaml"},
			outputFile: "backendconfigpolicy/http2.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with TLS and SAN verification", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/tls-san.yaml"},
			outputFile: "backendconfigpolicy/tls-san.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with TLS and insecure skip verify", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/tls-insecureskipverify.yaml"},
			outputFile: "backendconfigpolicy/tls-insecureskipverify.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with simple TLS", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/simple-tls.yaml"},
			outputFile: "backendconfigpolicy/simple-tls.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with TLS secret in another namespace allowed by ReferenceGrant", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/tls-cross-namespace-secret.yaml"},
			outputFile: "backendconfigpolicy/tls-cross-namespace-secret.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with system ca TLS", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/tls-system-ca.yaml"},
			outputFile: "backendconfigpolicy/tls-system-ca.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with system ca TLS checks dynamic forward proxy backends against the request host", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/tls-system-ca-dfp.yaml"},
			outputFile: "backendconfigpolicy/tls-system-ca-dfp.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with per-host and per-request SNI", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/tls-auto-sni.yaml"},
			outputFile: "backendconfigpolicy/tls-auto-sni.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy HTTP protocol options on dynamic forward proxy backends", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/dfp-http-options.yaml"},
			outputFile: "backendconfigpolicy/dfp-http-options.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with system ca TLS in strict mode", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/tls-system-ca.yaml"},
			outputFile: "backendconfigpolicy/tls-system-ca.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.ValidationMode = apisettings.ValidationStrict
		})
	})

	t.Run("Backend Config Policy with Circuit Breakers minimal", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/circuitbreakers-minimal.yaml"},
			outputFile: "backendconfigpolicy/circuitbreakers-minimal.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with Circuit Breakers full", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/circuitbreakers-full.yaml"},
			outputFile: "backendconfigpolicy/circuitbreakers-full.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with Circuit Breakers track remaining", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/circuitbreakers-track-remaining.yaml"},
			outputFile: "backendconfigpolicy/circuitbreakers-track-remaining.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with upstream proxy protocol V1", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/upstream-proxy-protocol-v1.yaml"},
			outputFile: "backendconfigpolicy/upstream-proxy-protocol-v1.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with upstream proxy protocol V2", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/upstream-proxy-protocol-v2.yaml"},
			outputFile: "backendconfigpolicy/upstream-proxy-protocol-v2.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with zone-aware prefer local", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/zone-aware-prefer-local.yaml"},
			outputFile: "backendconfigpolicy/zone-aware-prefer-local.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with upstream proxy protocol and BackendTLSPolicy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/upstream-proxy-protocol-with-backendtlspolicy.yaml"},
			outputFile: "backendconfigpolicy/upstream-proxy-protocol-with-backendtlspolicy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with zone-aware force", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/zone-aware-force.yaml"},
			outputFile: "backendconfigpolicy/zone-aware-force.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy http2 options apply to ALPN negotiated by BackendTLSPolicy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/http2-alpn-with-backendtlspolicy.yaml"},
			outputFile: "backendconfigpolicy/http2-alpn-with-backendtlspolicy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy TLS overridden by BackendTLSPolicy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/tls-overridden-by-backendtlspolicy.yaml"},
			outputFile: "backendconfigpolicy/tls-overridden-by-backendtlspolicy.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Backend Config Policy with tunnel in strict mode", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/tunnel.yaml"},
			outputFile: "backendconfigpolicy/tunnel.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		}, func(s *apisettings.Settings) {
			s.ValidationMode = apisettings.ValidationStrict
		})
	})

	t.Run("Multiple Backend Config Policies merged on same backend", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"backendconfigpolicy/merge-multiple-bcp.yaml"},
			outputFile: "backendconfigpolicy/merge-multiple-bcp.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy with explicit generation", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/generation.yaml"},
			outputFile: "traffic-policy/generation.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("HttpACL Policy at route level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-acl/route-http-acl.yaml"},
			outputFile: "http-acl/route-http-acl.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("HttpACL Policy at httproute level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-acl/httproute-http-acl.yaml"},
			outputFile: "http-acl/httproute-http-acl.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("HttpACL Policy at gateway level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-acl/gateway-http-acl.yaml"},
			outputFile: "http-acl/gateway-http-acl.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("HttpACL Policy with invalid CIDR rejected", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-acl/invalid-cidr.yaml"},
			outputFile: "http-acl/invalid-cidr.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("RBAC Policy at route level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"rbac/route-cel-rbac.yaml"},
			outputFile: "rbac/route-cel-rbac.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("RBAC Policy at route level with Deny action", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"rbac/route-cel-rbac-deny.yaml"},
			outputFile: "rbac/route-cel-rbac-deny.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("RBAC Policy at httproute level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"rbac/httproute-cel-rbac.yaml"},
			outputFile: "rbac/httproute-cel-rbac.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("RBAC Policy at gateway level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"rbac/gateway-cel-rbac.yaml"},
			outputFile: "rbac/gateway-cel-rbac.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("basic listener set", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-sets/basic.yaml"},
			outputFile: "listener-sets/basic.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("listener set and gateway with no allowed listeners", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-sets/no-allowed-lis.yaml"},
			outputFile: "listener-sets/no-allowed-lis.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("listener set and gateway with allowedListeners selector unset", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-sets/allowed-listeners-selector-unset.yaml"},
			outputFile: "listener-sets/allowed-listeners-selector-unset.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("listener set and gateway with an invalid allowedListeners selector", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-sets/allowed-listeners-selector-invalid.yaml"},
			outputFile: "listener-sets/allowed-listeners-selector-invalid.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("listener set accepted with rejected individual listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-sets/accepted-ls-rejected-listener.yaml"},
			outputFile: "listener-sets/accepted-ls-rejected-listener.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("listener set with tls listener and secret in same namespace", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-sets/tls-same-ns.yaml"},
			outputFile: "listener-sets/tls-same-ns.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("listener set with tls listener and secret in different namespace without reference grant", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-sets/tls-missing-reference-grant.yaml"},
			outputFile: "listener-sets/tls-missing-reference-grant.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("listener set with tls listener and secret in different namespace with reference grant", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-sets/tls-valid-reference-grant.yaml"},
			outputFile: "listener-sets/tls-valid-reference-grant.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("listener set with TLS listener with TLS extension options", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-sets/tls-options.yaml"},
			outputFile: "listener-sets/tls-options.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("listener policy isolation across ListenerSets sharing a port", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-sets/shared-port-policy-isolation.yaml"},
			outputFile: "listener-sets/shared-port-policy-isolation.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("route-attached policy ancestor across ListenerSets sharing a port", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-sets/shared-port-route-policy-ancestor.yaml"},
			outputFile: "listener-sets/shared-port-route-policy-ancestor.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("listener policy isolation across listeners on the same Gateway sharing a port", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/shared-port-policy-isolation-same-parent.yaml"},
			outputFile: "traffic-policy/shared-port-policy-isolation-same-parent.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy RateLimit Full Config", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/rate-limit-full-config.yaml"},
			outputFile: "traffic-policy/rate-limit-full-config.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TrafficPolicy RateLimit with cross-namespace GatewayExtension", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/ratelimit-cross-namespace.yaml"},
			outputFile: "traffic-policy/ratelimit-cross-namespace.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TLS listener with no routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/tls-listener-no-routes.yaml"},
			outputFile: "invalid-filter-chains/tls-listener-no-routes.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TCP listener with no routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/tcp-listener-no-routes.yaml"},
			outputFile: "invalid-filter-chains/tcp-listener-no-routes.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("HTTPS listener with invalid secret ref", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/https-listener-invalid-secret-ref.yaml"},
			outputFile: "invalid-filter-chains/https-listener-invalid-secret-ref.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("HTTPS listener with multiple cert refs, one missing", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/https-listener-multi-cert-one-missing.yaml"},
			outputFile: "invalid-filter-chains/https-listener-multi-cert-one-missing.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("HTTPS listener with invalid secret (missing private key)", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/https-listener-invalid-secret.yaml"},
			outputFile: "invalid-filter-chains/https-listener-invalid-secret.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TLS mixed listeners - no routes and with routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/tls-mixed-listeners.yaml"},
			outputFile: "invalid-filter-chains/tls-mixed-listeners.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TCP mixed listeners - no routes and with routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/tcp-mixed-listeners.yaml"},
			outputFile: "invalid-filter-chains/tcp-mixed-listeners.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TLS same port listeners - both with no routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/tls-same-port-both-no-routes.yaml"},
			outputFile: "invalid-filter-chains/tls-same-port-both-no-routes.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TLS same port listeners - mixed routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/tls-same-port-mixed-routes.yaml"},
			outputFile: "invalid-filter-chains/tls-same-port-mixed-routes.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("TLS route with invalid backend", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/tls-route-invalid-backend.yaml"},
			outputFile: "invalid-filter-chains/tls-route-invalid-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("HTTPS mixed listeners - invalid and valid secret refs", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/https-mixed-listeners.yaml"},
			outputFile: "invalid-filter-chains/https-mixed-listeners.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("HTTPS listener with invalid secret ref under a wildcard listener on the same port", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/https-invalid-secret-ref-under-wildcard.yaml"},
			outputFile: "invalid-filter-chains/https-invalid-secret-ref-under-wildcard.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Gateway empty with ListenerSet TCP listener no routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/gateway-empty-listenerset-tcp-no-routes.yaml"},
			outputFile: "invalid-filter-chains/gateway-empty-listenerset-tcp-no-routes.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Gateway empty with ListenerSet TLS listener no routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/gateway-empty-listenerset-tls-no-routes.yaml"},
			outputFile: "invalid-filter-chains/gateway-empty-listenerset-tls-no-routes.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Gateway empty with ListenerSet TLS mixed listeners", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/gateway-empty-listenerset-tls-mixed.yaml"},
			outputFile: "invalid-filter-chains/gateway-empty-listenerset-tls-mixed.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Gateway HTTP listener with ListenerSet TCP listener no routes", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/gateway-http-listenerset-tcp-no-routes.yaml"},
			outputFile: "invalid-filter-chains/gateway-http-listenerset-tcp-no-routes.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Gateway TCP listener no routes with ListenerSet HTTP listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"invalid-filter-chains/gateway-tcp-no-routes-listenerset-http.yaml"},
			outputFile: "invalid-filter-chains/gateway-tcp-no-routes-listenerset-http.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("Gateway with reserved port should be rejected", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"validation/gateway-reserved-port.yaml"},
			outputFile: "validation/gateway-reserved-port.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("XListenerSet with reserved port should be rejected", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"validation/xlistenerset-reserved-port.yaml"},
			outputFile: "validation/xlistenerset-reserved-port.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	// Strict validation uses the Gateway's current bootstrap, read from its generated
	// bootstrap ConfigMap. The merged bootstrap raises the RE2 limit, so a route with a
	// long regex is accepted. A Gateway listener on the merged bootstrap's static
	// listener port is rejected.
	t.Run("bootstrap overlays", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"bootstrap-validation/gateway.yaml"},
			outputFile: "bootstrap-validation/with-overlay.yaml",
			gwNN:       types.NamespacedName{Namespace: "gwtest", Name: "example-gateway"},
		}, func(s *apisettings.Settings) {
			s.ValidationMode = apisettings.ValidationStrict
		})
	})

	// A proxy pod that still runs the bootstrap from before the overlays does not
	// change what the translator validates with. The output is the same as without
	// the pod.
	t.Run("bootstrap overlays during a rollout", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"bootstrap-validation/gateway.yaml", "bootstrap-validation/pods-rolling.yaml"},
			outputFile: "bootstrap-validation/with-overlay.yaml",
			gwNN:       types.NamespacedName{Namespace: "gwtest", Name: "example-gateway"},
		}, func(s *apisettings.Settings) {
			s.ValidationMode = apisettings.ValidationStrict
		})
	})

	// Every validation call for a route configuration with several virtual hosts uses
	// the merged bootstrap. Each long regex is accepted under the raised limit.
	t.Run("bootstrap overlays with several virtual hosts", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"bootstrap-validation/gateway.yaml", "bootstrap-validation/multi-vhost.yaml"},
			outputFile: "bootstrap-validation/multi-vhost.yaml",
			gwNN:       types.NamespacedName{Namespace: "gwtest", Name: "example-gateway"},
		}, func(s *apisettings.Settings) {
			s.ValidationMode = apisettings.ValidationStrict
		})
	})

	// Without overlays, the same route configuration is validated with Envoy's default
	// limits. Each long regex is dropped.
	t.Run("several virtual hosts without bootstrap overlays", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"bootstrap-validation/gateway-without-overlay.yaml", "bootstrap-validation/multi-vhost.yaml"},
			outputFile: "bootstrap-validation/multi-vhost-without-overlay.yaml",
			gwNN:       types.NamespacedName{Namespace: "gwtest", Name: "example-gateway"},
		}, func(s *apisettings.Settings) {
			s.ValidationMode = apisettings.ValidationStrict
		})
	})

	t.Run("HTTP RequestRedirect filter", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-routing/request-redirect.yaml"},
			outputFile: "http-routing/request-redirect.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	// Runs the same inputs through a real Envoy in strict mode. A redirect target is validated
	// by Envoy itself against RedirectAction.path_redirect's own constraint, so if that
	// constraint is ever tightened upstream, the targets in this fixture start failing here
	// instead of silently reaching users as a rejected RouteConfiguration.
	t.Run("HTTP RequestRedirect filter in strict mode", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-routing/request-redirect.yaml"},
			outputFile: "http-routing/request-redirect.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		}, func(s *apisettings.Settings) {
			s.ValidationMode = apisettings.ValidationStrict
		})
	})

	t.Run("HTTP RequestRedirect filter multiple listeners listener-scoped port", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"http-routing/request-redirect-multi-listener.yaml"},
			outputFile: "http-routing/request-redirect-multi-listener.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("ListenerPolicy with proxy protocol on HTTP listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/http-proxy-protocol.yaml"},
			outputFile: "listener-policy/http-proxy-protocol.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with proxy protocol on HTTPS listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/https-proxy-protocol.yaml"},
			outputFile: "listener-policy/https-proxy-protocol.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with proxy protocol on TCP listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/tcp-proxy-protocol.yaml"},
			outputFile: "listener-policy/tcp-proxy-protocol.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-tcp-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with proxy protocol allowing requests without header", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/http-proxy-protocol-allow-no-header.yaml"},
			outputFile: "listener-policy/http-proxy-protocol-allow-no-header.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with per connection buffer limit", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/per-connection-buffer-limit.yaml"},
			outputFile: "listener-policy/per-connection-buffer-limit.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with transport socket connect timeout", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/transport-socket-connect-timeout.yaml"},
			outputFile: "listener-policy/transport-socket-connect-timeout.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with per-listener transport socket connect timeout override", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/transport-socket-connect-timeout-per-listener.yaml"},
			outputFile: "listener-policy/transport-socket-connect-timeout-per-listener.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with access logs on TCP listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/tcp-access-log.yaml"},
			outputFile: "listener-policy/tcp-access-log.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with access logs on TLS terminate and passthrough listeners", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/tls-access-log.yaml"},
			outputFile: "listener-policy/tls-access-log.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy rejects HTTP-only access log filter on TCP listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/tcp-access-log-http-only-filter.yaml"},
			outputFile: "listener-policy/tcp-access-log-http-only-filter.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy and HTTP-only policy targeting a TCP listener", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/tcp-listener-section-policies.yaml"},
			outputFile: "listener-policy/tcp-listener-section-policies.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy per-port entry keeps the gateway-wide transport socket connect timeout", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/transport-socket-connect-timeout-per-port-entry.yaml"},
			outputFile: "listener-policy/transport-socket-connect-timeout-per-port-entry.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with per-listener transport socket connect timeout on TLS listeners", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/transport-socket-connect-timeout-tls-listener.yaml"},
			outputFile: "listener-policy/transport-socket-connect-timeout-tls-listener.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with per port settings", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/per-port.yaml"},
			outputFile: "listener-policy/per-port.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with per-listener mTLS override", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/per-listener-mtls.yaml"},
			outputFile: "listener-policy/per-listener-mtls.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with multiple per-listener mTLS override", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/per-listener-mtls-multiple.yaml"},
			outputFile: "listener-policy/per-listener-mtls-multiple.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with per-listener mTLS override and merging", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/per-listener-mtls-merge.yaml"},
			outputFile: "listener-policy/per-listener-mtls-merge.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with errors and optional per-listener mTLS keeps the Gateway-wide required mTLS", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/per-listener-mtls-errored-optional.yaml"},
			outputFile: "listener-policy/per-listener-mtls-errored-optional.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with errors and required per-listener mTLS is still enforced", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/per-listener-mtls-errored-required.yaml"},
			outputFile: "listener-policy/per-listener-mtls-errored-required.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with errors and optional mTLS for the whole Gateway keeps the required frontend TLS validation", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/gateway-mtls-errored-optional-frontend.yaml"},
			outputFile: "listener-policy/gateway-mtls-errored-optional-frontend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with mTLS for the whole Gateway", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/gateway-mtls.yaml"},
			outputFile: "listener-policy/gateway-mtls.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with mTLS selecting the Gateway by label, including from the global policy namespace", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/gateway-mtls-selectors.yaml"},
			outputFile: "listener-policy/gateway-mtls-selectors.yaml",
			gwNN: types.NamespacedName{
				Namespace: "infra",
				Name:      "example-gateway",
			},
		},
			func(s *apisettings.Settings) {
				s.GlobalPolicyNamespace = "kgateway-system"
			})
	})

	t.Run("ListenerPolicy with mTLS for the whole Gateway overrides frontend TLS validation", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/gateway-mtls-frontend.yaml"},
			outputFile: "listener-policy/gateway-mtls-frontend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with mTLS needs a ReferenceGrant from ListenerPolicy for CA refs to other namespaces", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/gateway-mtls-refgrant.yaml"},
			outputFile: "listener-policy/gateway-mtls-refgrant.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with mTLS replaces a frontend validation whose CA is missing", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/gateway-mtls-frontend-missing-ca.yaml"},
			outputFile: "listener-policy/gateway-mtls-frontend-missing-ca.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy with mTLS replaces a frontend validation with unsupported CA kinds", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/gateway-mtls-frontend-invalid-kind.yaml"},
			outputFile: "listener-policy/gateway-mtls-frontend-invalid-kind.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("ListenerPolicy merge happens in the default and perPort fields", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"listener-policy/deep-merge.yaml"},
			outputFile: "listener-policy/deep-merge.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy at gateway level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/gateway.yaml"},
			outputFile: "jwt/gateway.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy at gateway level selecting listener with sectionName", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/gateway-listener.yaml"},
			outputFile: "jwt/gateway-listener.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy at gateway level using configmap", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/gateway-configmap.yaml"},
			outputFile: "jwt/gateway-configmap.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy targeting listenerset", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/listenerset.yaml"},
			outputFile: "jwt/listenerset.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy at route level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/route.yaml"},
			outputFile: "jwt/route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy with cross-namespace backends", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/cross-namespace.yaml"},
			outputFile: "jwt/cross-namespace.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy with cross-namespace GatewayExtension", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/cross-namespace-extension.yaml"},
			outputFile: "jwt/cross-namespace-extension.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy at httproute level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/httproute.yaml"},
			outputFile: "jwt/httproute.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy at gateway and route level", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/gateway-and-route.yaml"},
			outputFile: "jwt/gateway-and-route.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy and RBAC", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/rbac.yaml"},
			outputFile: "jwt/rbac.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "gw",
			},
		})
	})

	t.Run("JWT Policy at gateway level with disable on route", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/gateway-disable.yaml"},
			outputFile: "jwt/gateway-disable.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy at route level using remote JWKS", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/httproute-remote-jwks.yaml"},
			outputFile: "jwt/httproute-remote-jwks.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy using remote JWKS with async fetch and retry policy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/remote-jwks-async.yaml"},
			outputFile: "jwt/remote-jwks-async.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy using remote JWKS with custom timeout", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/remote-jwks-timeout.yaml"},
			outputFile: "jwt/remote-jwks-timeout.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy with clock skew", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/clock-skew.yaml"},
			outputFile: "jwt/clock-skew.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy with cache", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/cache.yaml"},
			outputFile: "jwt/cache.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy with validation mode AllowMissing", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/gateway-validation-mode.yaml"},
			outputFile: "jwt/gateway-validation-mode.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("JWT Policy with validation mode AllowMissingOrFailed", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"jwt/gateway-validation-mode-allow-missing-or-failed.yaml"},
			outputFile: "jwt/gateway-validation-mode-allow-missing-or-failed.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "example-gateway",
			},
		})
	})

	t.Run("OAuth2 policy", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/oauth2.yaml"},
			outputFile: "traffic-policy/oauth2.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("OAuth2 policy with separate JWKS backend", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/oauth2-jwks-backend.yaml"},
			outputFile: "traffic-policy/oauth2-jwks-backend.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})

	t.Run("OAuth2 policy with remote JWKS fetch options", func(t *testing.T) {
		test(t, translatorTestCase{
			inputFiles: []string{"traffic-policy/oauth2-jwks-remote-options.yaml"},
			outputFile: "traffic-policy/oauth2-jwks-remote-options.yaml",
			gwNN: types.NamespacedName{
				Namespace: "default",
				Name:      "test",
			},
		})
	})
}

// setupStructuralSchemas returns the structural schemas for kgateway's CRDs plus the
// Gateway API's, so fixtures get the same CRD defaulting, pruning and validation an API
// server would apply. TestCase.Run defaults to kgateway's CRDs alone, which leaves
// Gateway API defaults (HTTPCORSFilter.maxAge, for one) unapplied - fine for fixtures
// written against this harness, wrong for the setup fixtures, whose goldens were
// recorded through a real API server.
func setupStructuralSchemas(t *testing.T) map[schema.GroupVersionKind]*apiserverschema.Structural {
	t.Helper()

	schemas, err := testutils.GetStructuralSchemasForAllCharts()
	require.NoError(t, err, "failed to load kgateway CRD schemas")

	gwAPIDir, err := testutils.GetGatewayAPICRDDir()
	require.NoError(t, err, "failed to locate Gateway API CRDs")
	gwAPISchemas, err := testutils.GetStructuralSchemas(gwAPIDir)
	require.NoError(t, err, "failed to load Gateway API CRD schemas")

	maps.Copy(schemas, gwAPISchemas)
	return schemas
}

// TestSetupScenarios covers the fixtures migrated from the envtest-based scenario tests in
// pkg/kgateway/setup. Each fixture YAML under testutils/inputs/setup/<group>/ defines a gateway
// named http-gw-for-test in namespace gwtest; testutils/inputs/setup/common.yaml provides the
// shared pods/nodes the fixtures rely on for endpoints (mirroring setup's testdata/setup_yaml).
func TestSetupScenarios(t *testing.T) {
	ctx := t.Context()
	dir := fsutils.MustGetThisDir()

	structuralSchemas := setupStructuralSchemas(t)

	groups := []struct {
		name        string
		settingOpts []translatortest.SettingsOpts
	}{
		{name: "standard"},
		{name: "experimental", settingOpts: []translatortest.SettingsOpts{func(s *apisettings.Settings) {
			s.EnableExperimentalGatewayAPIFeatures = true
		}}},
		{name: "listenerbind/v4", settingOpts: []translatortest.SettingsOpts{func(s *apisettings.Settings) {
			s.ListenerBindIpv6 = false
		}}},
		{name: "listenerbind/v6", settingOpts: []translatortest.SettingsOpts{func(s *apisettings.Settings) {
			s.ListenerBindIpv6 = true
		}}},
		{name: "autodns", settingOpts: []translatortest.SettingsOpts{func(s *apisettings.Settings) {
			s.DnsLookupFamily = apisettings.DnsLookupFamilyAuto
		}}},
	}

	for _, g := range groups {
		inputs, err := filepath.Glob(filepath.Join(dir, "testutils/inputs/setup", g.name, "*.yaml"))
		require.NoError(t, err)
		require.NotEmpty(t, inputs, "no input files found for group %s", g.name)
		for _, input := range inputs {
			rel, err := filepath.Rel(filepath.Join(dir, "testutils/inputs"), input)
			require.NoError(t, err)
			t.Run(strings.TrimSuffix(filepath.ToSlash(rel), ".yaml"), func(t *testing.T) {
				t.Parallel()
				translatortest.TestTranslationWithExtraPlugins(t, ctx, []string{
					filepath.Join(dir, "testutils/inputs/setup/common.yaml"),
					input,
				}, filepath.Join(dir, "testutils/outputs", rel), types.NamespacedName{
					Namespace: "gwtest",
					Name:      "http-gw-for-test",
				}, translatortest.ExtraConfig{
					IncludeEndpoints:      true,
					GVKToStructuralSchema: structuralSchemas,
				}, g.settingOpts...)
			})
		}
	}
}

func TestGatewayBackendClientCertificateVariantsRemainGatewayScoped(t *testing.T) {
	ctx := t.Context()

	dir := fsutils.MustGetThisDir()

	tc := translatortest.TestCase{
		InputFiles: []string{
			filepath.Join(dir, "testutils/inputs/backendtlspolicy/multi-gateway-client-certificates.yaml"),
		},
	}
	results, err := tc.Run(
		t,
		ctx,
		translatortest.NewScheme(runtime.SchemeBuilder{}),
		translatortest.ExtraConfig{IncludeEndpoints: true},
		func(s *apisettings.Settings) {
			s.EnableExperimentalGatewayAPIFeatures = true
		},
	)
	require.NoError(t, err)
	require.Len(t, results, 2)

	gatewayOne := types.NamespacedName{Namespace: "default", Name: "example-gateway-one"}
	gatewayTwo := types.NamespacedName{Namespace: "default", Name: "example-gateway-two"}

	resultOne, ok := results[gatewayOne]
	require.True(t, ok, "expected first gateway result")
	resultTwo, ok := results[gatewayTwo]
	require.True(t, ok, "expected second gateway result")

	statusOne := resultOne.ReportsMap.BuildGWStatus(*resultOne.Gateways[gatewayOne], map[string]uint{"http": 1})
	statusTwo := resultTwo.ReportsMap.BuildGWStatus(*resultTwo.Gateways[gatewayTwo], map[string]uint{"http": 1})
	require.NotNil(t, statusOne)
	require.NotNil(t, statusTwo)

	resolvedRefsOne := meta.FindStatusCondition(statusOne.Conditions, string(gwv1.GatewayConditionResolvedRefs))
	require.NotNil(t, resolvedRefsOne)
	assert.Equal(t, metav1.ConditionTrue, resolvedRefsOne.Status)

	resolvedRefsTwo := meta.FindStatusCondition(statusTwo.Conditions, string(gwv1.GatewayConditionResolvedRefs))
	require.NotNil(t, resolvedRefsTwo)
	assert.Equal(t, metav1.ConditionTrue, resolvedRefsTwo.Status)

	expectedClusterOne := "kube_default_backend-service_gw_backend_client_cert_default_example-gateway-one_443"
	expectedClusterTwo := "kube_default_backend-service_gw_backend_client_cert_default_example-gateway-two_443"

	assert.Equal(t, expectedClusterOne, requireSingleRouteClusterName(t, resultOne.Proxy.Routes))
	assert.Equal(t, expectedClusterTwo, requireSingleRouteClusterName(t, resultTwo.Proxy.Routes))

	clusterOne := requireClusterByName(t, resultOne.Clusters, expectedClusterOne)
	clusterTwo := requireClusterByName(t, resultTwo.Clusters, expectedClusterTwo)

	assert.Nil(t, findClusterByName(resultOne.Clusters, expectedClusterTwo), "first gateway should not publish second gateway variant")
	assert.Nil(t, findClusterByName(resultTwo.Clusters, expectedClusterOne), "second gateway should not publish first gateway variant")

	assert.Equal(t, "client.example.com", requireGatewayClientCertificateCommonName(t, clusterOne))
	assert.Equal(t, "client2.example.com", requireGatewayClientCertificateCommonName(t, clusterTwo))

	// Each variant is an EDS cluster, so Envoy also needs a CLA under the
	// variant's own name carrying the base Service's endpoints.
	assert.Equal(t, []string{"10.244.1.20:8443"}, claAddressesFor(t, resultOne.Endpoints, expectedClusterOne))
	assert.Equal(t, []string{"10.244.1.20:8443"}, claAddressesFor(t, resultTwo.Endpoints, expectedClusterTwo))
	assert.Nil(t, findCLAByName(resultOne.Endpoints, expectedClusterTwo), "first gateway should not publish endpoints for second gateway variant")
	assert.Nil(t, findCLAByName(resultTwo.Endpoints, expectedClusterOne), "second gateway should not publish endpoints for first gateway variant")
}

func findCLAByName(assignments []*envoyendpointv3.ClusterLoadAssignment, name string) *envoyendpointv3.ClusterLoadAssignment {
	for _, cla := range assignments {
		if cla.GetClusterName() == name {
			return cla
		}
	}
	return nil
}

func claAddressesFor(t *testing.T, assignments []*envoyendpointv3.ClusterLoadAssignment, name string) []string {
	t.Helper()

	cla := findCLAByName(assignments, name)
	require.NotNil(t, cla, "expected a load assignment for cluster %s", name)
	var addresses []string
	for _, locality := range cla.GetEndpoints() {
		for _, lbEndpoint := range locality.GetLbEndpoints() {
			socket := lbEndpoint.GetEndpoint().GetAddress().GetSocketAddress()
			addresses = append(addresses, fmt.Sprintf("%s:%d", socket.GetAddress(), socket.GetPortValue()))
		}
	}
	return addresses
}

// A Gateway without bootstrap overlays validates routes with Envoy's defaults. This
// includes a route that another Gateway's overlays accept. The route attaches to
// both Gateways, and only the Gateway without overlays drops it.
func TestBootstrapOverlaysStayGatewayScoped(t *testing.T) {
	ctx := t.Context()
	dir := fsutils.MustGetThisDir()

	// Translate two Gateways in strict validation mode:
	//   - example-gateway, whose overlays raise RE2's program size limit.
	//   - plain-gateway, which has no overlays.
	tc := translatortest.TestCase{
		InputFiles: []string{
			filepath.Join(dir, "testutils/inputs/bootstrap-validation/gateway.yaml"),
			filepath.Join(dir, "testutils/inputs/bootstrap-validation/second-gateway.yaml"),
		},
	}
	results, err := tc.Run(
		t,
		ctx,
		translatortest.NewScheme(runtime.SchemeBuilder{}),
		translatortest.ExtraConfig{},
		func(s *apisettings.Settings) {
			s.ValidationMode = apisettings.ValidationStrict
		},
	)
	require.NoError(t, err)
	require.Len(t, results, 2)

	// Name the two Gateways, the route attached to both, and the route's regex.
	withOverlay := types.NamespacedName{Namespace: "gwtest", Name: "example-gateway"}
	plain := types.NamespacedName{Namespace: "gwtest", Name: "plain-gateway"}
	route := types.NamespacedName{Namespace: "gwtest", Name: "long-regex-both"}
	const regex = "/both/(abcdefgh){20}"

	// example-gateway serves the route and reports no dropped rule for it.
	withOverlayResult, ok := results[withOverlay]
	require.True(t, ok, "expected a result for example-gateway")
	assert.Contains(t, routeRegexes(withOverlayResult.Proxy.Routes), regex, "example-gateway's overlays accept the regex")
	withOverlayCond := routeParentCondition(t, withOverlayResult, route, withOverlay.Name, conditions.KgatewayConditionProgrammed)
	if withOverlayCond != nil {
		assert.NotEqual(t, metav1.ConditionFalse, withOverlayCond.Status, "example-gateway does not drop the rule: %s", withOverlayCond.Message)
	}

	// plain-gateway drops the route and reports why, for its own parent only.
	plainResult, ok := results[plain]
	require.True(t, ok, "expected a result for plain-gateway")
	assert.NotContains(t, routeRegexes(plainResult.Proxy.Routes), regex, "Envoy's default limit rejects the regex")
	plainCond := routeParentCondition(t, plainResult, route, plain.Name, conditions.KgatewayConditionProgrammed)
	require.NotNil(t, plainCond, "plain-gateway reports the dropped rule")
	assert.Equal(t, metav1.ConditionFalse, plainCond.Status)
	assert.Equal(t, string(reportssdk.RouteRuleDroppedReason), plainCond.Reason)
	assert.Contains(t, plainCond.Message, "max program size of 100")
	assert.Nil(t, routeParentCondition(t, plainResult, route, withOverlay.Name, conditions.KgatewayConditionProgrammed),
		"plain-gateway's report carries no condition for example-gateway's parent")
}

// routeRegexes returns the safe regex of every route match in routes.
func routeRegexes(routes []*envoyroutev3.RouteConfiguration) []string {
	var regexes []string
	for _, routeConfig := range routes {
		for _, virtualHost := range routeConfig.GetVirtualHosts() {
			for _, route := range virtualHost.GetRoutes() {
				if regex := route.GetMatch().GetSafeRegex().GetRegex(); regex != "" {
					regexes = append(regexes, regex)
				}
			}
		}
	}
	return regexes
}

// routeParentCondition returns the condition of type condType that result reports for
// the HTTPRoute route on its parent Gateway parentName, or nil if there is none.
func routeParentCondition(
	t *testing.T,
	result translatortest.ActualTestResult,
	route types.NamespacedName,
	parentName string,
	condType string,
) *metav1.Condition {
	t.Helper()

	// Build the route's status from this Gateway's reports.
	status := result.ReportsMap.BuildRouteStatus(&gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Namespace: route.Namespace, Name: route.Name},
	}, wellknown.DefaultGatewayClassName)
	if status == nil {
		return nil
	}

	// Find the condition on the parent that names parentName.
	for _, parent := range status.Parents {
		if string(parent.ParentRef.Name) == parentName {
			return meta.FindStatusCondition(parent.Conditions, condType)
		}
	}
	return nil
}

func requireSingleRouteClusterName(t *testing.T, routes []*envoyroutev3.RouteConfiguration) string {
	t.Helper()

	clusterNames := make(map[string]struct{})
	for _, routeConfig := range routes {
		for _, virtualHost := range routeConfig.GetVirtualHosts() {
			for _, route := range virtualHost.GetRoutes() {
				switch action := route.GetAction().(type) {
				case *envoyroutev3.Route_Route:
					if action.Route == nil {
						continue
					}
					switch clusterSpecifier := action.Route.GetClusterSpecifier().(type) {
					case *envoyroutev3.RouteAction_Cluster:
						if clusterSpecifier.Cluster != "" {
							clusterNames[clusterSpecifier.Cluster] = struct{}{}
						}
					case *envoyroutev3.RouteAction_WeightedClusters:
						if clusterSpecifier.WeightedClusters == nil {
							continue
						}
						for _, weightedCluster := range clusterSpecifier.WeightedClusters.GetClusters() {
							if weightedCluster.GetName() != "" {
								clusterNames[weightedCluster.GetName()] = struct{}{}
							}
						}
					}
				}
			}
		}
	}

	require.Len(t, clusterNames, 1, "expected exactly one upstream cluster reference")
	for name := range clusterNames {
		return name
	}
	require.FailNow(t, "expected exactly one upstream cluster reference")
	return ""
}

func findClusterByName(clusters []*envoyclusterv3.Cluster, name string) *envoyclusterv3.Cluster {
	for _, cluster := range clusters {
		if cluster.GetName() == name {
			return cluster
		}
	}
	return nil
}

func requireClusterByName(t *testing.T, clusters []*envoyclusterv3.Cluster, name string) *envoyclusterv3.Cluster {
	t.Helper()

	cluster := findClusterByName(clusters, name)
	require.NotNil(t, cluster, "expected cluster %q to be present", name)
	return cluster
}

func requireGatewayClientCertificateCommonName(t *testing.T, cluster *envoyclusterv3.Cluster) string {
	t.Helper()

	require.NotNil(t, cluster)
	require.NotNil(t, cluster.GetTransportSocket(), "expected cluster %q to use upstream TLS", cluster.GetName())

	tlsContext := &envoytlsv3.UpstreamTlsContext{}
	require.NoError(t, cluster.GetTransportSocket().GetTypedConfig().UnmarshalTo(tlsContext))
	require.Len(t, tlsContext.GetCommonTlsContext().GetTlsCertificates(), 1)

	inlineCert := tlsContext.GetCommonTlsContext().GetTlsCertificates()[0].GetCertificateChain().GetInlineString()
	block, _ := pem.Decode([]byte(inlineCert))
	require.NotNil(t, block, "expected cluster %q to contain a PEM client certificate", cluster.GetName())

	certificate, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	return certificate.Subject.CommonName
}

// The listener buffer limit shows that the hook's Gateway transform read the fixture Service.
func TestCommonCollectionsOptions(t *testing.T) {
	const (
		bufferLimit           = uint32(4096)
		globalPolicyNamespace = "policies"
	)

	options := func(ctx context.Context, client apiclient.Client, settings apisettings.Settings) []collections.Option {
		require.Equal(t, globalPolicyNamespace, settings.GlobalPolicyNamespace)
		services := krt.WrapClient(
			kclient.NewFiltered[*corev1.Service](client, kclient.Filter{ObjectFilter: client.ObjectFilter()}),
			krt.WithStop(ctx.Done()),
		)
		return []collections.Option{collections.WithGatewayForEnvoyTransformationFunc(
			func(config *krtcollections.GatewayIndexConfig) func(krt.HandlerContext, *gwv1.Gateway) *ir.Gateway {
				transform := krtcollections.GatewaysForEnvoyTransformationFunc(config)
				return func(kctx krt.HandlerContext, gw *gwv1.Gateway) *ir.Gateway {
					gwIR := transform(kctx, gw)
					if gwIR != nil && krt.FetchOne(kctx, services, krt.FilterKey("default/example-svc")) != nil {
						gwIR.PerConnectionBufferLimitBytes = new(bufferLimit)
					}
					return gwIR
				}
			},
		)}
	}

	results, err := translatortest.TestCase{
		InputFiles: []string{filepath.Join(fsutils.MustGetThisDir(), "testutils/inputs/http-routing/basic.yaml")},
	}.Run(t, t.Context(), translatortest.NewScheme(nil), translatortest.ExtraConfig{CommonCollectionsOptionsFn: options},
		func(s *apisettings.Settings) { s.GlobalPolicyNamespace = globalPolicyNamespace })
	require.NoError(t, err)

	gwNN := types.NamespacedName{Namespace: "default", Name: "example-gateway"}
	require.Contains(t, results, gwNN)
	listeners := results[gwNN].Proxy.Listeners
	require.NotEmpty(t, listeners)
	for _, listener := range listeners {
		require.Equal(t, bufferLimit, listener.GetPerConnectionBufferLimitBytes().GetValue(), listener.GetName())
	}
}

func TestValidation(t *testing.T) {
	type validationTest struct {
		name      string
		category  string
		inputFile string
		minMode   apisettings.ValidationMode
	}

	tt := []validationTest{
		{
			name:      "Path Prefix Invalid",
			category:  "matcher",
			inputFile: "matcher-path-prefix-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "Regex RE2 Unsupported",
			category:  "matcher",
			inputFile: "matcher-regex-re2-unsupported.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "Path Regex Invalid",
			category:  "matcher",
			inputFile: "matcher-path-regex-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "Header Regex Invalid",
			category:  "matcher",
			inputFile: "matcher-header-regex-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "Extension Ref Invalid",
			category:  "policy",
			inputFile: "policy-extension-ref-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "Gateway",
			category:  "attachment",
			inputFile: "gateway-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "Gateway/Listener",
			category:  "attachment",
			inputFile: "gateway-listener-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "XListenerSet",
			category:  "attachment",
			inputFile: "xlistenerset-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "XListenerSet/Listener",
			category:  "attachment",
			inputFile: "xlistenerset-listener-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "HTTPRoute",
			category:  "attachment",
			inputFile: "httproute-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "Multi-Target",
			category:  "attachment",
			inputFile: "multi-target-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "URLRewrite Invalid",
			category:  "builtin",
			inputFile: "urlrewrite-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "Query Regex Invalid",
			category:  "matcher",
			inputFile: "matcher-query-regex-invalid.yaml",
			minMode:   apisettings.ValidationStrict,
		},
		{
			name:      "CSRF Regex Invalid",
			category:  "policy",
			inputFile: "policy-csrf-regex-invalid.yaml",
			minMode:   apisettings.ValidationStrict,
		},
		{
			name:      "Multiple Invalid Policies Conflict",
			category:  "policy",
			inputFile: "policy-multiple-invalid-conflict.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "ExtAuth Extension Ref Invalid",
			category:  "policy",
			inputFile: "policy-extauth-extension-ref-invalid.yaml",
			minMode:   apisettings.ValidationStrict,
		},
		{
			name:      "ExtAuth HTTP PathPrefix Invalid",
			category:  "policy",
			inputFile: "policy-extauth-http-pathprefix-invalid.yaml",
			minMode:   apisettings.ValidationStrict,
		},
		// TODO: rustformation cannot detect this complex invalid template yet
		//       This is because the rust minijinja library is fundamentally different from the
		//       C++ library we use. minijinja treat even registered custom functions as undeclared
		//       variable and also does not distinguish if it's a function or variable when it returns
		//       the list. This is important because when we parse body as json, all the json fields
		//       becomes variables but they are not known at config time. Without knowing if the
		//       undeclared item is a function or not, we cannot effectively detect complex template
		//       with undefined functions at compile time.
		// {
		//  name:      "Transformation Body Template Invalid",
		//	category:  "policy",
		//	inputFile: "policy-transformation-body-template-invalid.yaml",
		//	minMode:   apisettings.ValidationStrict,
		// },
		// {
		// 	name:      "Transformation Header Template Invalid",
		// 	category:  "policy",
		// 	inputFile: "policy-transformation-header-template-invalid.yaml",
		// 	minMode:   apisettings.ValidationStrict,
		// },
		{
			name:      "Transformation Malformed Template Invalid",
			category:  "policy",
			inputFile: "policy-transformation-malformed-template-invalid.yaml",
			minMode:   apisettings.ValidationStrict,
		},
		{
			name:      "Template Structure Invalid",
			category:  "policy",
			inputFile: "policy-template-structure-invalid.yaml",
			minMode:   apisettings.ValidationStrict,
		},
		{
			name:      "Header Template Invalid",
			category:  "policy",
			inputFile: "policy-header-template-invalid.yaml",
			minMode:   apisettings.ValidationStrict,
		},
		{
			name:      "Request Header Modifier Invalid",
			category:  "builtin",
			inputFile: "request-header-modifier-invalid.yaml",
			minMode:   apisettings.ValidationStrict,
		},
		{
			name:      "Response Header Modifier Invalid",
			category:  "builtin",
			inputFile: "response-header-modifier-invalid.yaml",
			minMode:   apisettings.ValidationStrict,
		},
		{
			name:      "Gateway/Listener/Merge",
			category:  "attachment",
			inputFile: "gateway-listener-merge-invalid.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "BackendConfigPolicy Missing Secret",
			category:  "backendconfigpolicy",
			inputFile: "invalid-missing-secret.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "BackendConfigPolicy Cross-Namespace Secret Without ReferenceGrant",
			category:  "backendconfigpolicy",
			inputFile: "invalid-cross-namespace-secret-no-refgrant.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "BackendConfigPolicy Invalid Cipher Suites",
			category:  "backendconfigpolicy",
			inputFile: "invalid-cipher-suites.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "BackendConfigPolicy TLS Files On Proxy Only",
			category:  "backendconfigpolicy",
			inputFile: "tlsfiles-proxy-only.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "BackendConfigPolicy Invalid Tunnel",
			category:  "backendconfigpolicy",
			inputFile: "invalid-tunnel.yaml",
			minMode:   apisettings.ValidationStandard,
		},
		{
			name:      "Route delegation is not rejected",
			category:  "delegation",
			inputFile: "route-delegation.yaml",
			minMode:   apisettings.ValidationStrict,
		},
	}

	runTest := func(t *testing.T, test validationTest, mode apisettings.ValidationMode) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dir := fsutils.MustGetThisDir()

		inputFile := filepath.Join(dir, "testutils/inputs/route-replacement", test.category, test.inputFile)
		baseOutputName := strings.Replace(test.inputFile, ".yaml", "-out.yaml", 1)
		modeDir := strings.ToLower(string(mode))
		outputFile := filepath.Join(dir, "testutils/outputs/route-replacement", modeDir, test.category, baseOutputName)

		gwNN := types.NamespacedName{
			Namespace: "gwtest",
			Name:      "example-gateway",
		}

		settingOpts := func(s *apisettings.Settings) {
			s.ValidationMode = mode
			s.EnableExperimentalGatewayAPIFeatures = true
			s.EnableAuthMetadata = true
		}
		translatortest.TestTranslation(t, ctx, []string{inputFile}, outputFile, gwNN, settingOpts)
	}

	for _, mode := range []apisettings.ValidationMode{apisettings.ValidationStandard, apisettings.ValidationStrict} {
		t.Run(strings.ToLower(string(mode)), func(t *testing.T) {
			for _, test := range tt {
				// Skip tests that require a higher mode
				if test.minMode == apisettings.ValidationStrict && mode == apisettings.ValidationStandard {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s", test.category, test.name), func(t *testing.T) {
					t.Parallel()
					runTest(t, test, mode)
				})
			}
		})
	}
}

func TestRouteDelegation(t *testing.T) {
	test := func(t *testing.T, inputFile string) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dir := fsutils.MustGetThisDir()

		inputFiles := []string{
			filepath.Join(dir, "testutils/inputs/delegation/common.yaml"),
			filepath.Join(dir, "testutils/inputs/delegation", inputFile),
		}
		outputFile := filepath.Join(dir, "testutils/outputs/delegation", inputFile)
		gwNN := types.NamespacedName{
			Namespace: "infra",
			Name:      "example-gateway",
		}
		settingOpt := func(s *apisettings.Settings) {
			s.EnableExperimentalGatewayAPIFeatures = true
			s.EnableAuthMetadata = true
		}
		translatortest.TestTranslation(t, ctx, inputFiles, outputFile, gwNN, settingOpt)
	}
	t.Run("Basic config", func(t *testing.T) {
		test(t, "basic.yaml")
	})

	t.Run("Child matches parent via parentRefs", func(t *testing.T) {
		test(t, "basic_parentref_match.yaml")
	})

	t.Run("BackendConfigPolicy overrides inherited session persistence", func(t *testing.T) {
		test(t, "session_persistence_inheritance.yaml")
	})

	t.Run("Child matches same-namespace parent via parentRefs without namespace", func(t *testing.T) {
		test(t, "basic_parentref_match_same_namespace.yaml")
	})

	t.Run("Child doesn't match parent via parentRefs", func(t *testing.T) {
		test(t, "basic_parentref_mismatch.yaml")
	})

	t.Run("Children using parentRefs and inherit-parent-matcher", func(t *testing.T) {
		test(t, "inherit_parentref.yaml")
	})

	t.Run("Parent delegates to multiple chidren", func(t *testing.T) {
		test(t, "multiple_children.yaml")
	})

	t.Run("Parent rule delegates to multiple backendRefs", func(t *testing.T) {
		test(t, "multiple_delegates_per_rule.yaml")
	})

	t.Run("Child is invalid as it is delegatee and specifies hostnames", func(t *testing.T) {
		test(t, "basic_invalid_hostname.yaml")
	})

	t.Run("Multi-level recursive delegation", func(t *testing.T) {
		test(t, "recursive.yaml")
	})

	t.Run("Cyclic child route", func(t *testing.T) {
		test(t, "cyclic1.yaml")
	})

	t.Run("Multi-level cyclic child route", func(t *testing.T) {
		test(t, "cyclic2.yaml")
	})

	t.Run("Child rule matcher", func(t *testing.T) {
		test(t, "child_rule_matcher.yaml")
	})

	t.Run("URL Rewrite inherit-parent-matcher", func(t *testing.T) {
		test(t, "url_rewrite_inherit_parent_matcher.yaml")
	})

	t.Run("Child with multiple parents", func(t *testing.T) {
		test(t, "multiple_parents.yaml")
	})

	t.Run("Child can be an invalid delegatee but valid standalone", func(t *testing.T) {
		test(t, "invalid_child_valid_standalone.yaml")
	})

	t.Run("Relative paths", func(t *testing.T) {
		test(t, "relative_paths.yaml")
	})

	t.Run("Nested absolute and relative path inheritance", func(t *testing.T) {
		test(t, "nested_absolute_relative.yaml")
	})

	t.Run("Child route matcher does not match parent", func(t *testing.T) {
		test(t, "discard_invalid_child_matches.yaml")
	})

	t.Run("Multi-level multiple parents delegation", func(t *testing.T) {
		test(t, "multi_level_multiple_parents.yaml")
	})

	t.Run("TrafficPolicy only on child", func(t *testing.T) {
		test(t, "traffic_policy.yaml")
	})

	t.Run("TrafficPolicy with policy applied to output route", func(t *testing.T) {
		test(t, "traffic_policy_route_policy.yaml")
	})

	t.Run("TrafficPolicy inheritance from parent", func(t *testing.T) {
		test(t, "traffic_policy_inheritance.yaml")
	})

	t.Run("TrafficPolicy ignore child override on conflict", func(t *testing.T) {
		test(t, "traffic_policy_inheritance_child_override_ignore.yaml")
	})

	t.Run("TrafficPolicy merge child override on no conflict", func(t *testing.T) {
		test(t, "traffic_policy_inheritance_child_override_ok.yaml")
	})

	t.Run("TrafficPolicy multi level inheritance with child override disabled", func(t *testing.T) {
		test(t, "traffic_policy_multi_level_inheritance_override_disabled.yaml")
	})

	t.Run("TrafficPolicy multi level inheritance with child override enabled", func(t *testing.T) {
		test(t, "traffic_policy_multi_level_inheritance_override_enabled.yaml")
	})

	t.Run("TrafficPolicy filter override merge", func(t *testing.T) {
		test(t, "traffic_policy_filter_override_merge.yaml")
	})

	t.Run("Built-in rule inheritance", func(t *testing.T) {
		test(t, "builtin_rule_inheritance.yaml")
	})

	t.Run("Label based delegation", func(t *testing.T) {
		test(t, "label_based.yaml")
	})

	t.Run("Unresolved child reference", func(t *testing.T) {
		test(t, "unresolved_ref.yaml")
	})

	t.Run("Policy deep merge", func(t *testing.T) {
		test(t, "policy_deep_merge.yaml")
	})
}

func TestDiscoveryNamespaceSelector(t *testing.T) {
	test := func(t *testing.T, cfgJSON string, inputFile string, outputFile string) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dir := fsutils.MustGetThisDir()

		inputFiles := []string{
			filepath.Join(dir, "testutils/inputs/discovery-namespace-selector", inputFile),
		}
		expectedOutputFile := filepath.Join(dir, "testutils/outputs/discovery-namespace-selector", outputFile)
		gwNN := types.NamespacedName{
			Namespace: "infra",
			Name:      "example-gateway",
		}
		settingOpts := []translatortest.SettingsOpts{
			func(s *apisettings.Settings) {
				s.DiscoveryNamespaceSelectors = cfgJSON
				s.EnableExperimentalGatewayAPIFeatures = true
				s.EnableAuthMetadata = true
			},
		}

		translatortest.TestTranslation(t, ctx, inputFiles, expectedOutputFile, gwNN, settingOpts...)
	}
	t.Run("Select all resources", func(t *testing.T) {
		test(t, `[
  {
    "matchExpressions": [
      {
        "key": "kubernetes.io/metadata.name",
        "operator": "In",
        "values": [
          "infra"
        ]
      }
    ]
  },
	{
		"matchLabels": {
			"app": "a"
		}
	}
]`, "base.yaml", "base_select_all.yaml")
	})

	t.Run("Select all resources; AND matchExpressions and matchLabels", func(t *testing.T) {
		test(t, `[
  {
    "matchExpressions": [
      {
        "key": "kubernetes.io/metadata.name",
        "operator": "In",
        "values": [
          "infra"
        ]
      }
    ]
  },
	{
    "matchExpressions": [
      {
        "key": "kubernetes.io/metadata.name",
        "operator": "In",
        "values": [
          "a"
        ]
      }
    ],
		"matchLabels": {
			"app": "a"
		}
	}
]`, "base.yaml", "base_select_all.yaml")
	})

	t.Run("Select only namespace infra", func(t *testing.T) {
		test(t, `[
  {
    "matchExpressions": [
      {
        "key": "kubernetes.io/metadata.name",
        "operator": "In",
        "values": [
          "infra"
        ]
      }
    ]
  }
]`, "base.yaml", "base_select_infra.yaml")
	})
}
