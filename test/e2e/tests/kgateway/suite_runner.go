//go:build e2e

package kgateway

import (
	"github.com/kgateway-dev/kgateway/v2/test/e2e"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/accesslog"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/admin_server"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/apikeyauth"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/auto_host_rewrite"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/backendconfigpolicy"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/backends"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/backendtls"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/basicauth"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/basicrouting"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/bootstrapoverlays"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/compression"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/cors"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/csrf"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/deployer"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/dfp"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/directresponse"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/dualstack"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/ec2"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/extauth"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/extproc"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/faultinjection"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/frontendtls"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/grpcweb"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/header_modifiers"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/http_acl"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/internalredirect"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/jwt"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/lambda"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/leaderelection"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/listener_isolation"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/listener_policy"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/loadtesting"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/oauth"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/path_matching"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/policyselector"
	global_rate_limit "github.com/kgateway-dev/kgateway/v2/test/e2e/features/rate_limit/global"
	local_rate_limit "github.com/kgateway-dev/kgateway/v2/test/e2e/features/rate_limit/local"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/rbac"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/route_delegation"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/services/grpcroute"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/services/httproute"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/services/tcproute"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/services/tlsroute"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/session_persistence"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/timeoutretry"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/tracing"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/trafficpolicystatus"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/transformation"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/websocket"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/xds_starvation"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/xds_warming"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/features/xdsidentityrace"
)

// SuiteRunner returns the suite runner for the TestKgateway scenario.
func SuiteRunner() e2e.SuiteRunner {
	kubeGatewaySuiteRunner := e2e.NewSuiteRunner(false)

	kubeGatewaySuiteRunner.Register("Deployer", deployer.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("BootstrapOverlays", bootstrapoverlays.NewTestingSuite)

	// Slow tests not yet migrated to use the more modern testing approach
	kubeGatewaySuiteRunner.Register("ListenerPolicy", listener_policy.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("Lambda", lambda.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("EC2", ec2.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("RouteDelegation", route_delegation.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("SessionPersistence", session_persistence.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("TCPRouteServices", tcproute.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("TLSRouteServices", tlsroute.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("GRPCRouteServices", grpcroute.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("Transforms", transformation.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("ExtProc", extproc.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("Tracing", tracing.NewTestingSuite)
	// kubeGatewaySuiteRunner.Register("RouteProbe", loadtesting.NewRouteProbeSuite)
	// kubeGatewaySuiteRunner.Register("RouteChange", loadtesting.NewRouteChangeSuite)
	kubeGatewaySuiteRunner.Register("LeaderElection", leaderelection.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("HeaderModifiers", header_modifiers.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("FrontendTLS", frontendtls.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("ListenerIsolation", listener_isolation.NewTestingSuite)

	// Fast tests
	kubeGatewaySuiteRunner.Register("AccessLog", accesslog.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("ExtAuth", extauth.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("Backends", backends.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("BackendTLSPolicies", backendtls.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("BasicRouting", basicrouting.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("DynamicForwardProxy", dfp.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("HTTPRouteServices", httproute.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("LocalRateLimit", local_rate_limit.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("GlobalRateLimit", global_rate_limit.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("PolicySelector", policyselector.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("TrafficPolicyStatus", trafficpolicystatus.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("Cors", cors.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("Compression", compression.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("FaultInjection", faultinjection.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("BackendConfigPolicy", backendconfigpolicy.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("CSRF", csrf.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("GRPCWeb", grpcweb.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("AutoHostRewrite", auto_host_rewrite.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("AttachedRoutes", loadtesting.NewAttachedRoutesSuite)
	// StrictChurn mutates the controller deployment (strict validation, a
	// mid-test restart), so it is hard-gated behind KGW_ENABLE_STRICT_CHURN
	// in its SetupSuite and skips otherwise — broad -run regexes (e.g. the
	// nightly e2e lane's unanchored ^TestKgateway) cannot run it implicitly.
	// The nightly load-test lane invokes `make run-load-tests-strict-churn`
	// explicitly after its shared suites.
	kubeGatewaySuiteRunner.Register("StrictChurn", loadtesting.NewStrictChurnSuite)
	// XdsCost and XdsFleet are StrictChurn's measurement siblings: they price
	// what each kind of change costs the controller rather than asserting
	// liveness. Both mutate the controller deployment, so both are hard-gated
	// (KGW_ENABLE_XDS_COST / KGW_ENABLE_XDS_FLEET) and run via make targets.
	kubeGatewaySuiteRunner.Register("XdsCost", loadtesting.NewXdsCostSuite)
	kubeGatewaySuiteRunner.Register("XdsFleet", loadtesting.NewXdsFleetSuite)
	kubeGatewaySuiteRunner.Register("DirectResponse", directresponse.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("DualStack", dualstack.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("PathMatching", path_matching.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("TimeoutRetry", timeoutretry.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("InternalRedirect", internalredirect.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("RBAC", rbac.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("HttpACL", http_acl.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("APIKeyAuth", apikeyauth.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("AdminServer", admin_server.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("JWT", jwt.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("BasicAuth", basicauth.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("OAuth", oauth.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("WebSocket", websocket.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("XdsStarvation", xds_starvation.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("XdsWarming", xds_warming.NewTestingSuite)
	kubeGatewaySuiteRunner.Register("XdsIdentityRace", xdsidentityrace.NewTestingSuite)

	return kubeGatewaySuiteRunner
}
