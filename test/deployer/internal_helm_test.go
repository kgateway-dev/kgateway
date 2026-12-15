package deployer

// This test suite validates helm chart rendering and post-processing with
// overlays (strategic-merge-patch) for managed Gateway deployments.
//
// # Test Client and Server-Side Apply Semantics
//
// These tests use an envtest API server by default and can use the fast fake
// client when USE_ENVTEST=false. The fake client preserves null values in CRD
// fields marked with x-kubernetes-preserve-unknown-fields, matching the behavior
// we need to cover for resources submitted through `kubectl apply --server-side`
// and other server-side apply clients. This differs from regular client-side
// `kubectl apply`, which strips null values before sending them to the API
// server.
//
// This means tests here accurately reflect what happens when users apply
// GatewayParameters with `kubectl apply --server-side`, helm 4 in default
// `--server-side` mode, Argo CD with ServerSideApply set to true, etc. If a
// user uses regular `kubectl apply` with null values in overlay fields, the
// nulls will be stripped and the strategic merge patch won't see them. That's
// why our API docs say to prefer using `$patch: delete` instead of null values
// when removing fields. See the API documentation for
// KubernetesResourceOverlay.Spec for details.

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient/envtest"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	pkgdeployer "github.com/kgateway-dev/kgateway/v2/pkg/deployer"
	"github.com/kgateway-dev/kgateway/v2/pkg/deployer/strategicpatch"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/schemes"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/envutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/fsutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/version"
	"github.com/kgateway-dev/kgateway/v2/test/envtestutil"
	"github.com/kgateway-dev/kgateway/v2/test/testutils"
)

var sharedEnvTest *envtestutil.SharedEnv

// getEnvTestConfig returns nil only when USE_ENVTEST=false.
func getEnvTestConfig(t *testing.T) *rest.Config {
	t.Helper()

	if !envutils.IsEnvTruthyOrDefault("USE_ENVTEST", true) {
		return nil
	}

	if sharedEnvTest == nil {
		gitRoot := testutils.GitRootDirectory()
		crdDirs := []string{
			filepath.Join(gitRoot, testutils.CRDPath),
		}

		gwapiDir, err := testutils.GetGatewayAPICRDDir()
		require.NoError(t, err, "failed to get Gateway API CRD directory")
		crdDirs = append(crdDirs, gwapiDir)

		sharedEnvTest, err = envtestutil.NewSharedEnv(crdDirs)
		require.NoError(t, err, "failed to create envtest environment")

		env := sharedEnvTest
		t.Cleanup(func() {
			if err := env.Stop(); err != nil {
				t.Logf("warning: failed to stop envtest: %v", err)
			}
			if sharedEnvTest == env {
				sharedEnvTest = nil
			}
		})
	}

	cfg, err := sharedEnvTest.Start()
	require.NoError(t, err, "failed to start envtest")
	return cfg
}

func mockVersion(t *testing.T) {
	// Save the original version and restore it after the test
	// This ensures the test uses a fixed version (1.0.0-ci1) regardless of
	// what VERSION was set when compiling the test binary
	originalVersion := version.Version
	version.Version = "1.0.0-ci1"
	t.Cleanup(func() {
		version.Version = originalVersion
	})
}

func TestRenderHelmChart(t *testing.T) {
	mockVersion(t)

	// Create temporary CA certificate file for TLS tests
	caCertContent := `-----BEGIN CERTIFICATE-----
MIICljCCAX4CCQCKSGhvPtMNGzANBgkqhkiG9w0BAQsFADANMQswCQYDVQQGEwJV
UzAeFw0yNDA3MDEwMDAwMDBaFw0yNTA3MDEwMDAwMDBaMA0xCzAJBgNVBAYTAlVT
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEA1234567890ABCDEFGHIj
klmnopqrstuvwxyz1234567890ABCDEFGHIJKLMNOPQRSTUVWXYZ1234567890ab
cdefghijklmnopqrstuvwxyz1234567890ABCDEFGHIJKLMNOPQRSTUVWXYZ123456
7890abcdefghijklmnopqrstuvwxyz1234567890ABCDEFGHIJKLMNOPQRSTUVWXYZ
1234567890abcdefghijklmnopqrstuvwxyz1234567890ABCDEFGHIJKLMNOPQRSTU
VWXYZ1234567890abcdefghijklmnopqrstuvwxyz1234567890ABCDEFGHIJKLMNO
PQRSTUVWXYZ1234567890abcdefghijklmnopqrstuvwxyz1234567890ABCDEFGHI
JKLMNOPQRSTUVWXYZ1234567890abcdefghijklmnopqrstuvwxyz1234567890ABC
DEFGHIJKLMNOPQRSTUVWXYZ1234567890abcdefghijklmnopqrstuvwxyz123456
wIDAQABMA0GCSqGSIb3DQEBCwUAA4IBAQBtestcertdata
-----END CERTIFICATE-----`
	tmpDir := t.TempDir()
	caCertPath := tmpDir + "/ca.crt"
	err := os.WriteFile(caCertPath, []byte(caCertContent), 0o600)
	require.NoError(t, err)

	// TLS override function for tests that need TLS enabled
	tlsOverride := func(caCertPath string) func(inputs *pkgdeployer.Inputs) pkgdeployer.HelmValuesGenerator {
		return func(inputs *pkgdeployer.Inputs) pkgdeployer.HelmValuesGenerator {
			inputs.ControlPlane.XdsTLS = true
			inputs.ControlPlane.XdsTlsCaPath = caCertPath
			return nil
		}
	}

	// Istio override function for tests that need Istio auto mTLS enabled
	istioOverride := func(inputs *pkgdeployer.Inputs) pkgdeployer.HelmValuesGenerator {
		inputs.IstioAutoMtlsEnabled = true
		return nil
	}

	// Bind override for the KGW_LISTENER_BIND_IPV6=false deployment mode
	bindIpv4Override := func(inputs *pkgdeployer.Inputs) pkgdeployer.HelmValuesGenerator {
		inputs.CommonCollections.Settings.ListenerBindIpv6 = false
		return nil
	}

	// Delta override for the KGW_XDS_DELTA=true deployment mode
	xdsDeltaOverride := func(inputs *pkgdeployer.Inputs) pkgdeployer.HelmValuesGenerator {
		inputs.CommonCollections.Settings.XdsDelta = true
		return nil
	}

	tests := []HelmTestCase{
		{
			Name:      "basic gateway with default gatewayclass and no gwparams",
			InputFile: "base-gateway",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "cluster_manager:",
					"envoy bootstrap should configure cluster_manager")
				assert.Contains(t, outputYaml, "local_cluster_name:",
					"envoy bootstrap should set local_cluster_name for zone-aware routing")
				assert.Contains(t, outputYaml, "type: EDS",
					"envoy bootstrap local cluster should use EDS for multi-zone locality distribution")
				assert.Contains(t, outputYaml, "eds_cluster_config:",
					"envoy bootstrap local cluster should request endpoints over ADS")
				assert.NotContains(t, outputYaml, "overload_manager:",
					"envoy bootstrap should not configure a downstream connection limit unless opted in")
				assert.Contains(t, outputYaml, "api_type: GRPC",
					"envoy bootstrap should use SotW ADS unless XdsDelta is set")
				// The readiness and stats listeners must bind the same family as the
				// translated data-plane listeners. An IPv4 wildcard is unreachable on
				// the pod address in an IPv6-only cluster, so the kubelet probe never
				// succeeds and the proxy never goes Ready.
				assert.Contains(t, outputYaml, `address: "::"`,
					"the proxy's own listeners should bind the IPv6 wildcard by default")
				assert.Contains(t, outputYaml, "ipv4_compat: true",
					"the IPv6 wildcard bind should still accept IPv4 clients")
				assert.NotContains(t, outputYaml, "address: 0.0.0.0",
					"no listener should bind the IPv4 wildcard when ListenerBindIpv6 is set")
			},
		},
		{
			// Same gateway, but with KGW_LISTENER_BIND_IPV6=false: the bootstrap
			// listeners follow the setting back to IPv4 rather than pinning a family.
			Name:                        "gateway with ipv6 listener bind disabled",
			InputFile:                   "envoy-bind-ipv4-only",
			HelmValuesGeneratorOverride: bindIpv4Override,
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "address: 0.0.0.0",
					"the proxy's own listeners should bind the IPv4 wildcard when ListenerBindIpv6 is disabled")
				assert.NotContains(t, outputYaml, `address: "::"`,
					"no listener should bind the IPv6 wildcard when ListenerBindIpv6 is disabled")
				assert.NotContains(t, outputYaml, "ipv4_compat",
					"ipv4_compat is only valid on an IPv6 bind address")
			},
		},
		{
			// KGW_XDS_DELTA=true switches the bootstrap's ADS to delta; the
			// default above stays SotW.
			Name:                        "gateway with delta xds",
			InputFile:                   "envoy-xds-delta",
			HelmValuesGeneratorOverride: xdsDeltaOverride,
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "api_type: DELTA_GRPC",
					"the bootstrap should use delta ADS when XdsDelta is set")
			},
		},
		{
			// Pinning the envoy image by digest without specifying a tag must
			// drop the inherited default tag. The rendered image is
			// `repo@digest`, not `repo:tag@digest`.
			Name:      "envoy image pinned by digest erases inherited default tag",
			InputFile: "envoy-image-digest-erases-tag",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				digest := "sha256:0000000000000000000000000000000000000000000000000000000000000000"
				assert.Contains(t, outputYaml, "image: ghcr.io/envoy-wrapper@"+digest,
					"envoy image should render as repo@digest with no tag")
				assert.NotContains(t, outputYaml, "envoy-wrapper:v2.1.0-dev@",
					"the inherited default tag must not appear when the user pins by digest only")
			},
		},
		{
			Name:      "gateway with replicas GWP via GWC",
			InputFile: "gwc-with-replicas",
		},
		{
			Name:      "gateway with zero replicas GWP via GWC",
			InputFile: "gwc-with-replicas-zero",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "replicas: 0",
					"replicas: 0 should be rendered in the deployment")
				assert.NotContains(t, outputYaml, "replicas: null",
					"replicas: null should never appear in the output")
			},
		},
		{
			// This test case cares about SSA vs. client-side apply because it
			// uses a null value. It'd be nice to test it both ways.
			Name:      "gateway with null replicas GWP via GWC",
			InputFile: "gwc-with-replicas-null",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.NotContains(t, outputYaml, "replicas: null",
					"replicas: null should never appear in the output")
				assert.NotRegexp(t, `(?m)^\s*replicas:`, outputYaml,
					"replicas field should be omitted entirely when set to null")
			},
		},
		{
			Name:      "gateway with priorityClassName",
			InputFile: "priority-class-name",
		},
		{
			Name:      "gwparams with omitDefaultSecurityContext via GWC",
			InputFile: "omit-default-security-context",
			Validate:  NoSecurityContextValidator(),
		},
		{
			Name:      "gwparams with omitDefaultSecurityContext via GW",
			InputFile: "omit-default-security-context-via-gw",
			Validate:  NoSecurityContextValidator(),
		},
		{
			Name:      "gwparams with stats matcher inclusion",
			InputFile: "stats-matcher-inclusion",
		},
		{
			Name:      "gwparams with stats matcher exclusion",
			InputFile: "stats-matcher-exclusion",
		},
		{
			Name:      "gwparams with stats values that need YAML quoting",
			InputFile: "stats-yaml-escaping",
		},
		{
			Name:      "envoy-infrastructure",
			InputFile: "envoy-infrastructure",
		},
		{
			Name:      "envoy dns resolver params",
			InputFile: "envoy-dns-resolver",
		},
		{
			Name:      "envoy dns resolver disable",
			InputFile: "envoy-dns-resolver-zero",
		},
		{
			Name:      "envoy max downstream connections override",
			InputFile: "envoy-max-downstream-connections",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "envoy.resource_monitors.global_downstream_max_connections",
					"bootstrap should configure the global downstream max connections resource monitor")
				// Helm values hold numbers as float64, which a bare {{ . }} prints in
				// exponent form (1e+06) from one million up.
				assert.Contains(t, outputYaml, "max_active_downstream_connections: 1000000",
					"maxDownstreamConnections from GatewayParameters should be rendered as an integer")
			},
		},
		{
			// GatewayParameters picks Delta for one gateway while the control
			// plane's default stays SotW.
			Name:      "envoy xds transport delta from gatewayparameters",
			InputFile: "envoy-xds-transport-delta",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "api_type: DELTA_GRPC",
					"xdsTransport Delta should override the SotW default")
			},
		},
		{
			// GatewayParameters keeps one gateway on SotW while the control
			// plane's default is Delta.
			Name:                        "envoy xds transport sotw from gatewayparameters",
			InputFile:                   "envoy-xds-transport-sotw",
			HelmValuesGeneratorOverride: xdsDeltaOverride,
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "api_type: GRPC",
					"xdsTransport SotW should override the KGW_XDS_DELTA default")
			},
		},
		{
			Name:      "envoy readiness listener proxy protocol",
			InputFile: "envoy-readiness-listener-proxy-protocol",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "envoy.filters.listener.proxy_protocol",
					"readiness listener should include the proxy_protocol listener filter when enableReadinessProbeProxyProtocol is enabled")
				assert.Contains(t, outputYaml, "allow_requests_without_proxy_protocol: true",
					"proxy_protocol filter on the readiness listener must allow requests without PROXY headers so kubelet probes still succeed")
				assert.Equal(t, 1, strings.Count(outputYaml, "envoy.filters.listener.proxy_protocol"),
					"enableReadinessProbeProxyProtocol must wrap only the readiness listener")
			},
		},
		{
			Name:      "envoy JSON log",
			InputFile: "envoy-log-json",
		},
		{
			Name:      "envoy text log",
			InputFile: "envoy-log-text",
		},
		{
			// The GW parametersRef merges with the GWC parametersRef.
			// GWC has replicas:2, GW has omitDefaultSecurityContext:true.
			// Both settings should appear in the output.
			Name:      "both GWC and GW have parametersRef",
			InputFile: "both-gwc-and-gw-have-params",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "replicas: 2",
					"replicas from GatewayClass params should be preserved when Gateway has omitDefaultSecurityContext")
				assert.NotContains(t, outputYaml, "securityContext",
					"securityContext should be omitted due to Gateway's omitDefaultSecurityContext:true")
			},
		},
		{
			// Like the above, but swap the actual parameters to test the test:
			Name:      "both GWC and GW have parametersRef reversed",
			InputFile: "both-gwc-and-gw-have-params-reversed",
		},
		{
			// GatewayClass extraArgs should be rendered before Gateway extraArgs,
			// so a last-wins flag semantic would favor the Gateway-level value.
			Name:      "both GWC and GW have envoy extraArgs",
			InputFile: "both-gwc-and-gw-have-envoy-extra-args",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()

				gwcIdx := strings.Index(outputYaml, "- --disable-test-feature")
				gwIdx := strings.Index(outputYaml, "- --enable-test-feature")

				assert.NotEqual(t, -1, gwcIdx,
					"GatewayClass envoy extra arg should be present in the rendered Deployment")
				assert.NotEqual(t, -1, gwIdx,
					"Gateway envoy extra arg should be present in the rendered Deployment")
				assert.Less(t, gwcIdx, gwIdx,
					"GatewayClass extraArgs should be rendered before Gateway extraArgs so Gateway can win with last-arg semantics")
			},
		},
		{
			// Envoy rejects a repeated flag, so drain flags in extraArgs must
			// replace the chart defaults rather than be appended after them.
			Name:      "envoy drain args override",
			InputFile: "envoy-drain-args-override",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()

				assert.Equal(t, 1, strings.Count(outputYaml, "- --drain-time-s"),
					"--drain-time-s should be rendered once")
				assert.Equal(t, 1, strings.Count(outputYaml, "- --drain-strategy"),
					"--drain-strategy should be rendered once")
				assert.Contains(t, outputYaml, "- gradual",
					"the extraArgs drain strategy should win")
				assert.NotContains(t, outputYaml, "- immediate",
					"the default drain strategy should be omitted")
			},
		},
		{
			// GWC params set replicas:2 AND runAsGroup:5555 on envoy container.
			// GW params set omitDefaultSecurityContext:true with a custom envoy
			// securityContext (NET_BIND_SERVICE + drop ALL).
			//
			// The old SecurityContext=nil hack would wipe the GWC's runAsGroup
			// along with the defaults. The proper fix regenerates defaults
			// without security context, so the GWC's runAsGroup survives the
			// merge with the GW's custom securityContext.
			Name:      "openshift two params securityContext",
			InputFile: "openshift-two-params-security-context",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				// GWC replicas should be preserved
				assert.Contains(t, outputYaml, "replicas: 2",
					"replicas from GatewayClass params should be preserved")

				// GWC's runAsGroup:5555 must survive
				assert.Contains(t, outputYaml, "runAsGroup: 5555",
					"runAsGroup from GatewayClass params should be preserved through the merge")

				// GW's custom securityContext fields must be present
				assert.Contains(t, outputYaml, "allowPrivilegeEscalation: false",
					"envoy securityContext should contain allowPrivilegeEscalation: false")
				assert.Contains(t, outputYaml, "readOnlyRootFilesystem: true",
					"envoy securityContext should contain readOnlyRootFilesystem: true")
				assert.Contains(t, outputYaml, "runAsNonRoot: true",
					"envoy securityContext should contain runAsNonRoot: true")
				assert.Contains(t, outputYaml, "NET_BIND_SERVICE",
					"envoy securityContext should contain NET_BIND_SERVICE capability")

				// "ALL" should appear exactly once (not duplicated from default merge)
				allCount := strings.Count(outputYaml, "- ALL")
				assert.Equal(t, 1, allCount,
					"capabilities.drop should contain 'ALL' exactly once, got %d", allCount)

				// Must NOT contain default runAsUser:10101
				assert.NotContains(t, outputYaml, "runAsUser",
					"securityContext should NOT contain runAsUser when omitDefaultSecurityContext is true")

				// Pod-level securityContext should have user-supplied sysctls
				assert.Contains(t, outputYaml, "net.ipv4.ip_unprivileged_port_start",
					"pod securityContext should contain the user-supplied sysctl")
			},
		},
		{
			Name:      "gateway with static IP address",
			InputFile: "loadbalancer-static-ip",
		},
		{
			Name:      "gateway with loadBalancerClass",
			InputFile: "loadbalancer-class",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "loadBalancerClass: service.k8s.aws/nlb",
					"loadBalancerClass should be set on the Service")
				assert.Contains(t, outputYaml, "type: LoadBalancer",
					"Service type should be LoadBalancer")
			},
		},
		{
			Name:      "gateway with loadBalancerSourceRanges",
			InputFile: "loadbalancer-source-ranges-api",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "loadBalancerSourceRanges:",
					"loadBalancerSourceRanges should be set on the Service")
				assert.Contains(t, outputYaml, "- 10.0.0.0/8",
					"first CIDR range should be present")
				assert.Contains(t, outputYaml, "- 192.168.0.0/16",
					"second CIDR range should be present")
				assert.Contains(t, outputYaml, "type: LoadBalancer",
					"Service type should be LoadBalancer")
			},
		},
		{
			// Without these fields the only way to get a dual-stack proxy Service
			// was a serviceOverlay patch.
			Name:      "gateway with service ipFamilies and ipFamilyPolicy",
			InputFile: "service-ip-families",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "ipFamilyPolicy: RequireDualStack",
					"ipFamilyPolicy should be set on the Service")
				// Order matters: ipFamilies[0] picks the primary family, so the
				// list has to reach the Service in the order it was written.
				assert.Contains(t, outputYaml, "ipFamilies:\n  - IPv6\n  - IPv4",
					"ipFamilies should be set on the Service in the configured order")
			},
		},
		{
			Name:      "gateway with loadBalancerSourceRanges via overlay",
			InputFile: "loadbalancer-source-ranges",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "loadBalancerSourceRanges:",
					"loadBalancerSourceRanges should be set on the Service via overlay")
				assert.Contains(t, outputYaml, "- 10.0.0.0/8",
					"first CIDR range should be present")
				assert.Contains(t, outputYaml, "- 192.168.0.0/16",
					"second CIDR range should be present")
			},
		},
		// Envoy (kgateway) overlay test cases
		{
			Name:      "envoy with PodDisruptionBudget overlay",
			InputFile: "envoy-pdb-overlay",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "kind: PodDisruptionBudget",
					"PDB should be created when podDisruptionBudget overlay is specified")
				assert.Contains(t, outputYaml, "pdb-label: from-overlay",
					"PDB should have label from overlay")
				assert.Contains(t, outputYaml, "pdb-annotation: from-overlay",
					"PDB should have annotation from overlay")
				assert.Contains(t, outputYaml, "minAvailable: 1",
					"PDB should have minAvailable from overlay spec")
			},
		},
		{
			Name:      "envoy with HorizontalPodAutoscaler overlay",
			InputFile: "envoy-hpa-overlay",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "kind: HorizontalPodAutoscaler",
					"HPA should be created when horizontalPodAutoscaler overlay is specified")
				assert.Contains(t, outputYaml, "hpa-label: from-overlay",
					"HPA should have label from overlay")
				assert.Contains(t, outputYaml, "hpa-annotation: from-overlay",
					"HPA should have annotation from overlay")
				assert.Contains(t, outputYaml, "minReplicas: 2",
					"HPA should have minReplicas from overlay spec")
				assert.Contains(t, outputYaml, "maxReplicas: 10",
					"HPA should have maxReplicas from overlay spec")
				assert.Contains(t, outputYaml, "averageUtilization: 80",
					"HPA should have CPU utilization target from overlay spec")
			},
		},
		{
			Name:      "envoy with VerticalPodAutoscaler overlay",
			InputFile: "envoy-vpa-overlay",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "kind: VerticalPodAutoscaler",
					"VPA should be created when verticalPodAutoscaler overlay is specified")
				assert.Contains(t, outputYaml, "vpa-label: from-overlay",
					"VPA should have label from overlay")
				assert.Contains(t, outputYaml, "vpa-annotation: from-overlay",
					"VPA should have annotation from overlay")
				assert.Contains(t, outputYaml, "updateMode: Auto",
					"VPA should have updateMode from overlay spec")
				assert.Contains(t, outputYaml, "containerName: envoy",
					"VPA should have containerName from overlay spec")
			},
		},
		{
			Name:      "envoy strategic-merge-patch tests",
			InputFile: "envoy-strategic-merge-patch",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				// Deployment overlay metadata applied
				assert.Contains(t, outputYaml, "deployment-overlay-annotation: from-overlay",
					"deployment annotation from overlay should be present")
				assert.Contains(t, outputYaml, "deployment-overlay-label1: from-overlay",
					"deployment label from overlay should be present")

				// Service overlay metadata applied
				assert.Contains(t, outputYaml, "service-overlay-annotation: from-overlay",
					"service annotation from overlay should be present")

				// ServiceAccount overlay metadata applied
				assert.Contains(t, outputYaml, "sa-overlay-annotation: from-overlay",
					"serviceaccount annotation from overlay should be present")
				assert.Contains(t, outputYaml, "sa-overlay-label: from-overlay",
					"serviceaccount label from overlay should be present")

				// $patch: replace on volumes - only custom-config volume in volumes list
				assert.Contains(t, outputYaml, "name: my-custom-config",
					"custom configmap from $patch: replace should be present")
			},
		},
		{
			Name:      "envoy both GWC and GW have overlays",
			InputFile: "envoy-both-gwc-and-gw-have-overlays",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				// GWC annotations/labels should be present
				assert.Contains(t, outputYaml, "gwc-annotation: from-gatewayclass",
					"GWC annotation should be present")
				assert.Contains(t, outputYaml, "gwc-label: from-gatewayclass",
					"GWC label should be present")

				// GW annotations/labels should be present
				assert.Contains(t, outputYaml, "gw-annotation: from-gateway",
					"GW annotation should be present")
				assert.Contains(t, outputYaml, "gw-label: from-gateway",
					"GW label should be present")

				// Shared annotation/label should be from Gateway (applied second, overrides GWC)
				assert.Contains(t, outputYaml, "shared-annotation: from-gateway",
					"shared annotation should be from Gateway (overrides GWC)")
				assert.Contains(t, outputYaml, "shared-label: from-gateway",
					"shared label should be from Gateway (overrides GWC)")

				// PDB from GWC should be present
				assert.Contains(t, outputYaml, "kind: PodDisruptionBudget",
					"PDB from GWC should be created")
				assert.Contains(t, outputYaml, "pdb-source: gatewayclass",
					"PDB should have label from GWC overlay")

				// HPA from GW should be present
				assert.Contains(t, outputYaml, "kind: HorizontalPodAutoscaler",
					"HPA from GW should be created")
				assert.Contains(t, outputYaml, "hpa-source: gateway",
					"HPA should have label from GW overlay")
			},
		},
		{
			Name:      "envoy with PDB and autoscalers (HPA, VPA)",
			InputFile: "envoy-all-autoscalers",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "kind: PodDisruptionBudget",
					"PDB should be created")
				assert.Contains(t, outputYaml, "kind: HorizontalPodAutoscaler",
					"HPA should be created")
				assert.Contains(t, outputYaml, "kind: VerticalPodAutoscaler",
					"VPA should be created")
				assert.Contains(t, outputYaml, "resource-type: pdb",
					"PDB should have resource-type label")
				assert.Contains(t, outputYaml, "resource-type: hpa",
					"HPA should have resource-type label")
				assert.Contains(t, outputYaml, "resource-type: vpa",
					"VPA should have resource-type label")
			},
		},
		{
			// This test proves the documented overlay ordering:
			// 1. GatewayClass overlay is applied first
			// 2. Gateway overlay is applied second (overrides GatewayClass values)
			// Both metadata (labels/annotations) and spec fields demonstrate this ordering.
			Name:      "envoy overlay ordering - GWC first then GW",
			InputFile: "envoy-overlay-ordering",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()

				// Test 1: Metadata ordering
				// The shared "overlay-source" label/annotation should be "from-gateway" (GW wins)
				assert.Contains(t, outputYaml, "overlay-source: from-gateway",
					"shared label/annotation should be from Gateway (applied second, overrides GWC)")
				assert.NotContains(t, outputYaml, "overlay-source: from-gatewayclass",
					"GatewayClass value should be overridden by Gateway")

				// Both GWC-only and GW-only values should be present (merged)
				assert.Contains(t, outputYaml, "gwc-only-annotation: present",
					"GWC-only annotation should be preserved")
				assert.Contains(t, outputYaml, "gwc-only-label: present",
					"GWC-only label should be preserved")
				assert.Contains(t, outputYaml, "gw-only-annotation: present",
					"GW-only annotation should be present")
				assert.Contains(t, outputYaml, "gw-only-label: present",
					"GW-only label should be present")

				// Test 2: Spec ordering
				// GWC sets terminationGracePeriodSeconds: 29
				// GW sets terminationGracePeriodSeconds: 59
				// GW should win (applied second)
				assert.Contains(t, outputYaml, "terminationGracePeriodSeconds: 59",
					"terminationGracePeriodSeconds should be 59 from Gateway (overrides GWC's 29)")
				assert.NotContains(t, outputYaml, "terminationGracePeriodSeconds: 29",
					"GWC's terminationGracePeriodSeconds: 29 should be overridden")

				// Service overlay ordering - GW should win
				assert.Contains(t, outputYaml, "overlay-source: from-gateway",
					"service annotation should be from Gateway")
			},
		},
		{
			// This test demonstrates:
			// 1. Configs vs Overlays precedence: overlays are applied AFTER configs
			//    - GWC config: replicas: 2
			//    - GWC overlay: replicas: 5
			//    - Result: replicas: 5 (overlay wins)
			// 2. GatewayClass GWP vs Gateway GWP merging:
			//    - GWC config: service.type: ClusterIP
			//    - GW config: service.type: LoadBalancer
			//    - Result: LoadBalancer (Gateway GWP wins)
			// 3. Overlay merging between GWC and GW:
			//    - shared-annotation: GW wins with "from-gateway"
			//    - unique annotations from both are preserved
			Name:      "envoy configs applied first then overlays on top",
			InputFile: "envoy-configs-and-overlays",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()

				// 1. Overlays override configs within the same GWP
				// GWC config sets replicas: 2, GWC overlay sets replicas: 5
				assert.Contains(t, outputYaml, "replicas: 5",
					"overlay replicas: 5 should override config replicas: 2")
				assert.NotContains(t, outputYaml, "replicas: 2",
					"config replicas: 2 should be overridden by overlay")

				// 2. Gateway GWP configs override GatewayClass GWP configs
				// GWC config: ClusterIP, GW config: LoadBalancer
				assert.Contains(t, outputYaml, "type: LoadBalancer",
					"Gateway GWP service.type should override GatewayClass GWP")

				// 3a. Deployment overlay merging - shared annotations: GW wins
				assert.Contains(t, outputYaml, "shared-annotation: from-gateway",
					"Gateway overlay should win for shared-annotation")
				assert.NotContains(t, outputYaml, "shared-annotation: from-gatewayclass",
					"GatewayClass value for shared-annotation should be overridden")

				// 3b. Deployment overlay merging - unique annotations preserved
				assert.Contains(t, outputYaml, "gwc-only-annotation: from-gatewayclass",
					"GatewayClass-only annotation should be preserved")
				assert.Contains(t, outputYaml, "gw-only-annotation: from-gateway",
					"Gateway-only annotation should be present")

				// 3c. Same for labels
				assert.Contains(t, outputYaml, "shared-label: from-gateway",
					"Gateway overlay should win for shared-label")
				assert.Contains(t, outputYaml, "gwc-only-label: from-gatewayclass",
					"GatewayClass-only label should be preserved")
				assert.Contains(t, outputYaml, "gw-only-label: from-gateway",
					"Gateway-only label should be present")

				// 4. Service overlay merging
				assert.Contains(t, outputYaml, "shared-service-annotation: from-gateway",
					"Gateway service overlay should win for shared annotation")
				assert.Contains(t, outputYaml, "gwc-service-annotation: from-gatewayclass",
					"GatewayClass service annotation should be preserved")
				assert.Contains(t, outputYaml, "gw-service-annotation: from-gateway",
					"Gateway service annotation should be present")
			},
		},
		{
			// This test demonstrates the recommended approach for adding sidecars:
			// - Use sdsContainer for TLS certificate handling (built-in SDS, requires Istio)
			// - Use deploymentOverlay for other custom sidecars
			Name:                        "envoy with SDS container and custom sidecar via overlay",
			InputFile:                   "envoy-sds-and-custom-sidecar",
			HelmValuesGeneratorOverride: istioOverride,
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()

				// SDS container should be present with custom image (requires Istio enabled)
				assert.Contains(t, outputYaml, "name: sds",
					"SDS container should be present when Istio is enabled")
				assert.Contains(t, outputYaml, "ghcr.io/kgateway-dev/sds:v1.0.0",
					"SDS container should use custom image")

				// Custom sidecar added via overlay should be present
				assert.Contains(t, outputYaml, "name: my-sidecar",
					"custom sidecar from overlay should be present")
				assert.Contains(t, outputYaml, "image: my-sidecar:latest",
					"custom sidecar should use specified image")

				// Main proxy container should still be present
				assert.Contains(t, outputYaml, "name: kgateway-proxy",
					"main proxy container should be present")

				// Istio proxy container should also be present
				assert.Contains(t, outputYaml, "name: istio-proxy",
					"istio-proxy container should be present when Istio is enabled")
			},
		},
		// TLS test cases
		{
			Name:                        "basic gateway with TLS enabled",
			InputFile:                   "base-gateway-tls",
			HelmValuesGeneratorOverride: tlsOverride(caCertPath),
		},
		{
			Name:                        "gateway with istio enabled",
			InputFile:                   "istio-enabled",
			HelmValuesGeneratorOverride: istioOverride,
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				assert.Contains(t, outputYaml, "name: sds",
					"sds container should be present when istio is enabled")
				assert.Contains(t, outputYaml, "name: istio-proxy",
					"istio-proxy container should be present when istio is enabled")
				assert.Contains(t, outputYaml, "ISTIO_MTLS_SDS_ENABLED",
					"ISTIO_MTLS_SDS_ENABLED env var should be present")
				assert.Contains(t, outputYaml, "name: istio-certs",
					"istio-certs volume should be present")
			},
		},
		{
			Name:      "gateway with name exactly 63 characters",
			InputFile: "long-gateway-name-exactly-63-chars",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				gwName := "very-long-gateway-name-that-is-exactly-sixty-three-characterslo"
				safeName := kubeutils.SafeGatewayLabelValue(gwName)
				// Go SafeGatewayLabelValue must match helm's safeLabelValue
				assert.Contains(t, outputYaml,
					wellknown.GatewayNameLabel+": "+safeName,
					"SafeGatewayLabelValue(%q) = %q should match the %s label in helm output",
					gwName, safeName, wellknown.GatewayNameLabel)
				// Full name annotation preserves original name
				assert.Contains(t, outputYaml,
					wellknown.GatewayNameAnnotation+": "+gwName,
					"the %s annotation should contain the full gateway name",
					wellknown.GatewayNameAnnotation)
				// 63-char name should NOT be truncated
				assert.Equal(t, gwName, safeName,
					"SafeGatewayLabelValue should return 63-char names unchanged")
			},
		},
		{
			Name:      "gateway with name over 63 characters",
			InputFile: "long-gateway-name-over-63-chars",
			Validate: func(t *testing.T, outputYaml string) {
				t.Helper()
				gwName := "extremely-long-gateway-name-that-exceeds-the-sixty-three-character-limit-imposed-by-kubernetes-dns-naming-requirements"
				safeName := kubeutils.SafeGatewayLabelValue(gwName)
				// Go SafeGatewayLabelValue must match helm's safeLabelValue
				assert.Contains(t, outputYaml,
					wellknown.GatewayNameLabel+": "+safeName,
					"SafeGatewayLabelValue(%q) = %q should match the %s label in helm output",
					gwName, safeName, wellknown.GatewayNameLabel)
				// Full name annotation preserves original name
				assert.Contains(t, outputYaml,
					wellknown.GatewayNameAnnotation+": "+gwName,
					"the %s annotation should contain the full gateway name",
					wellknown.GatewayNameAnnotation)
				// Name >63 chars must be truncated
				assert.NotEqual(t, gwName, safeName,
					"SafeGatewayLabelValue should truncate names longer than 63 characters")
				assert.LessOrEqual(t, len(safeName), 63,
					"SafeGatewayLabelValue output should be at most 63 characters, got %d", len(safeName))
			},
		},
	}

	tester := DeployerTester{
		ControllerName: wellknown.DefaultGatewayControllerName,
		ClassName:      wellknown.DefaultGatewayClassName,
	}

	dir := fsutils.MustGetThisDir()
	scheme := schemes.GatewayScheme()
	crdDir := filepath.Join(testutils.GitRootDirectory(), testutils.CRDPath)

	VerifyAllYAMLFilesReferenced(t, filepath.Join(dir, "testdata"), tests)
	VerifyAllEnvoyBootstrapAreValid(t, filepath.Join(dir, "testdata"))

	envTestCfg := getEnvTestConfig(t)
	useEnvTest := envTestCfg != nil
	if useEnvTest {
		t.Log("Using envtest for API server simulation")
	} else {
		t.Log("Using fake client")
	}

	for _, tt := range tests {
		t.Run(tt.Name, func(t *testing.T) {
			objs := tester.GetObjects(t, tt, scheme, dir, crdDir)
			var client apiclient.Client
			if useEnvTest {
				var err error
				client, err = envtest.NewClient(envTestCfg, objs...)
				require.NoError(t, err, "failed to create envtest client")
			} else {
				client = fake.NewClient(t, objs...)
			}
			tester.RunHelmChartTestWithObjects(t, tt, scheme, dir, objs, client, envTestCfg)
		})
	}
}

// TestEnvtestRejectsLongLabelValue tests the tests -- it proves that
// the dry-run Create validation in RunHelmChartTest works, that the
// envtest API server actually enforces label-value length (max 63
// characters). Without this guarantee, the dry-run step in
// RunHelmChartTest would silently rubber- stamp malformed helm
// output.
func TestEnvtestRejectsLongLabelValue(t *testing.T) {
	envTestCfg := getEnvTestConfig(t)
	if envTestCfg == nil {
		t.Skip("envtest is required for this test (set USE_ENVTEST=true)")
	}

	scheme := schemes.GatewayScheme()
	ctrlClient, err := ctrlclient.New(envTestCfg, ctrlclient.Options{Scheme: scheme})
	require.NoError(t, err, "failed to create controller-runtime client")

	newDeployment := func(labelValue string) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "envtest-validation-probe",
				Namespace: "default",
				Labels: map[string]string{
					"validation-probe": labelValue,
				},
			},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{
					MatchLabels: map[string]string{"app": "probe"},
				},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{"app": "probe"},
					},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name:  "probe",
							Image: "nginx:latest",
						}},
					},
				},
			},
		}
	}

	// Green: a 63-character label value is the documented maximum, so the API
	// server must accept it. If this fails, our dry-run pipeline is broken or
	// validation rules have shifted under us.
	t.Run("accepts 63-char label value", func(t *testing.T) {
		labelValue := strings.Repeat("a", 63)
		require.Len(t, labelValue, 63)
		err := ctrlClient.Create(t.Context(), newDeployment(labelValue), ctrlclient.DryRunAll)
		assert.NoError(t, err, "envtest API server should accept a 63-character label value")
	})

	// Red: a 253-character label value violates k8s validation. If the API
	// server lets this through, the dry-run hook in RunHelmChartTest cannot be
	// trusted — it would silently approve malformed manifests.
	t.Run("rejects 253-char label value", func(t *testing.T) {
		labelValue := strings.Repeat("a", 253)
		require.Len(t, labelValue, 253)
		err := ctrlClient.Create(t.Context(), newDeployment(labelValue), ctrlclient.DryRunAll)
		require.Error(t, err, "envtest API server must reject a 253-character label value; "+
			"if this passes, the dry-run validation in RunHelmChartTest is not actually validating")
		assert.Contains(t, err.Error(), "must be no more than 63 characters",
			"rejection should cite the 63-character label-value limit")
	})
}

// TestDeployerManagedResourcesHaveRBACPermissions verifies that all Kubernetes
// resource types the deployer can create or manage have corresponding RBAC
// permissions in the controller's ClusterRole. This test would have caught the
// missing RBAC rules when PDB, HPA, and VPA support were added to the deployer.
//
// If you add a new field to strategicpatch.ResourceOverlays, you must:
// 1. Add a +kubebuilder:rbac marker in the appropriate doc.go
// 2. Run `make generate-all` to regenerate the ClusterRole
// 3. Update this test's resource lists
func TestDeployerManagedResourcesHaveRBACPermissions(t *testing.T) {
	// Guard: if ResourceOverlays gains new fields, this test must be updated.
	numFields := reflect.TypeFor[strategicpatch.ResourceOverlays]().NumField()
	require.Equal(t, 6, numFields,
		"ResourceOverlays struct field count changed; update this test's resource lists "+
			"and add +kubebuilder:rbac markers in doc.go for any new resource types")

	rootDir := testutils.GitRootDirectory()

	type managedResource struct {
		apiGroup string
		resource string
	}

	// All resource types from ResourceOverlays mapped to their RBAC API group
	// and plural resource name. Each entry corresponds to a field in
	// strategicpatch.ResourceOverlays.
	allOverlayResources := []managedResource{
		{apiGroup: "apps", resource: "deployments"},                          // Deployment
		{apiGroup: "", resource: "services"},                                 // Service
		{apiGroup: "", resource: "serviceaccounts"},                          // ServiceAccount
		{apiGroup: "policy", resource: "poddisruptionbudgets"},               // PodDisruptionBudget
		{apiGroup: "autoscaling", resource: "horizontalpodautoscalers"},      // HorizontalPodAutoscaler
		{apiGroup: "autoscaling.k8s.io", resource: "verticalpodautoscalers"}, // VerticalPodAutoscaler
	}

	// The deployer uses server-side apply (patch) to manage resources, so it
	// needs at minimum: create, delete, get, list, patch, watch. The "update"
	// verb is not strictly required since SSA uses patch, not update.
	requiredVerbs := []string{"create", "delete", "get", "list", "patch", "watch"}

	tests := []struct {
		name      string
		roleFile  string
		resources []managedResource
	}{
		{
			name:      "kgateway",
			roleFile:  filepath.Join(rootDir, "install/helm/kgateway/templates/role.yaml"),
			resources: allOverlayResources, // kgateway supports all overlay types including VPA
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules := parseClusterRoleRules(t, tt.roleFile)

			for _, res := range tt.resources {
				for _, verb := range requiredVerbs {
					found := false
					for _, rule := range rules {
						if slices.Contains(rule.APIGroups, res.apiGroup) &&
							slices.Contains(rule.Resources, res.resource) &&
							slices.Contains(rule.Verbs, verb) {
							found = true
							break
						}
					}
					assert.True(t, found,
						"ClusterRole is missing RBAC permission: apiGroup=%q resource=%q verb=%q; "+
							"add a +kubebuilder:rbac marker in doc.go and run make generate-all",
						res.apiGroup, res.resource, verb)
				}
			}
		})
	}
}

// parseClusterRoleRules reads a Helm-templated ClusterRole YAML file and
// returns its RBAC policy rules.
func parseClusterRoleRules(t *testing.T, rolePath string) []rbacv1.PolicyRule {
	t.Helper()
	data, err := os.ReadFile(rolePath)
	require.NoError(t, err, "failed to read role file: %s", rolePath)

	// Replace Helm template expressions to make it parseable as plain YAML
	// Remove all Helm template expressions {{ ... }}
	re := regexp.MustCompile(`\{\{[^}]*\}\}`)
	yamlStr := re.ReplaceAllString(string(data), "")

	var role rbacv1.ClusterRole
	err = yaml.Unmarshal([]byte(yamlStr), &role)
	require.NoError(t, err, "failed to parse ClusterRole from %s", rolePath)

	return role.Rules
}
