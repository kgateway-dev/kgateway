package listenerpolicy

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoylistenerv3 "github.com/envoyproxy/go-control-plane/envoy/config/listener/v3"
	proxy_protocol "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/listener/proxy_protocol/v3"
	envoy_hcm "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	preserve_case_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/http/header_formatters/preserve_case/v3"
	"github.com/envoyproxy/go-control-plane/pkg/wellknown"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"istio.io/istio/pkg/kube/kclient"
	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/backendconfigpolicy"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/pluginutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	kgwwellknown "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/logging"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/filters"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/policy"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	pluginsdkutils "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/cmputils"
)

var logger = logging.New("plugin/listenerpolicy")

type ListenerPolicyIR struct {
	ct            time.Time
	defaultPolicy listenerPolicy
	perPortPolicy map[uint32]listenerPolicy
}

type listenerPolicy struct {
	proxyProtocol                 *anypb.Any
	tcpKeepalive                  *envoycorev3.TcpKeepalive
	perConnectionBufferLimitBytes *uint32
	transportSocketConnectTimeout *durationpb.Duration
	// only for default policy
	clientCertificateValidation *ir.ClientCertificateValidationIR
	// +noKrtEquals
	http *HttpListenerPolicyIr
	tcp  *tcpListenerPolicyIR
}

func newListenerPolicy(
	krtctx krt.HandlerContext, commoncol *collections.CommonCollections,
	objSrc ir.ObjectSource, i *kgateway.ListenerConfig,
) (listenerPolicy, []error) {
	if i == nil {
		return listenerPolicy{}, nil
	}
	var perConnectionBufferLimitBytes *uint32
	if i.PerConnectionBufferLimitBytes != nil {
		perConnectionBufferLimitBytes = new(uint32(*i.PerConnectionBufferLimitBytes)) //nolint:gosec // G115: kubebuilder validation ensures 0 <= value <= 2147483647, safe for uint32
	}
	var tsct *durationpb.Duration
	if i.TransportSocketConnectTimeout != nil {
		tsct = durationpb.New(i.TransportSocketConnectTimeout.Duration)
	}
	http, errs := NewHttpListenerPolicy(krtctx, commoncol, i.HTTPSettings, objSrc)
	tcp, tcpErrs := newTcpListenerPolicy(krtctx, commoncol, i.TCPSettings, objSrc)
	errs = append(errs, tcpErrs...)

	return listenerPolicy{
		proxyProtocol:                 convertProxyProtocolConfig(objSrc, i.ProxyProtocol),
		tcpKeepalive:                  backendconfigpolicy.TranslateTCPKeepalive(i.TCPKeepalive),
		perConnectionBufferLimitBytes: perConnectionBufferLimitBytes,
		transportSocketConnectTimeout: tsct,
		http:                          http,
		tcp:                           tcp,
	}, errs
}

func newDefaultListenerPolicy(
	krtctx krt.HandlerContext, commoncol *collections.CommonCollections,
	objSrc ir.ObjectSource, i *kgateway.ListenerDefaultConfig,
) (listenerPolicy, []error) {
	if i == nil {
		return listenerPolicy{}, nil
	}

	listenerPolicy, errs := newListenerPolicy(krtctx, commoncol, objSrc, &i.ListenerConfig)

	listenerPolicy.clientCertificateValidation = convertClientCertificateValidationConfig(objSrc, i.ClientCertificateValidation)

	return listenerPolicy, errs
}

func (d *ListenerPolicyIR) CreationTime() time.Time {
	return d.ct
}

func (d *ListenerPolicyIR) Equals(in any) bool {
	d2, ok := in.(*ListenerPolicyIR)
	if !ok {
		return false
	}

	if d.ct != d2.ct {
		return false
	}
	if !d.defaultPolicy.Equals(d2.defaultPolicy) {
		return false
	}
	if !maps.EqualFunc(d.perPortPolicy, d2.perPortPolicy, func(a, b listenerPolicy) bool {
		return a.Equals(b)
	}) {
		return false
	}
	return true
}

// GetClientCertificateValidation returns the ClientCertificateValidation of the ListenerPolicy.
func (d *ListenerPolicyIR) GetClientCertificateValidation() *ir.ClientCertificateValidationIR {
	if d == nil {
		return nil
	}

	return d.defaultPolicy.clientCertificateValidation
}

// FilterChainResolution is what a ListenerPolicy that targets a Gateway listener by sectionName
// configures on that listener's Envoy filter chain, and what it does not.
type FilterChainResolution struct {
	// Policy is the part of the policy the filter chain applies, or nil when it applies nothing.
	Policy ir.PolicyIR
	// NotApplied names the settings of the policy that are not applied, in field order.
	NotApplied []string
	// PortWide names those of them that Envoy takes on its listener, which serves a whole port.
	// They belong in a policy that targets the Gateway.
	PortWide []string
	// SharedFilterChain is set for an HTTP listener: the HTTP listeners on a port share one filter
	// chain, so nothing of the policy is applied.
	SharedFilterChain bool
}

// listenerPolicySetting is one setting of a ListenerPolicy, as far as the scope of a policy that
// targets one listener by sectionName is concerned.
type listenerPolicySetting struct {
	name string
	// portWide is set for a setting Envoy takes on its listener, which serves a whole port.
	portWide bool
	// usable reports whether the filter chain of a listener of protocol applies the setting.
	// terminatesTLS says whether the listener terminates TLS.
	usable func(protocol gwv1.ProtocolType, terminatesTLS bool) bool
	isSet  func(*listenerPolicy) bool
	clear  func(*listenerPolicy)
}

func never(gwv1.ProtocolType, bool) bool { return false }

func onProtocols(protocols ...gwv1.ProtocolType) func(gwv1.ProtocolType, bool) bool {
	return func(protocol gwv1.ProtocolType, _ bool) bool { return slices.Contains(protocols, protocol) }
}

// listenerPolicySettings lists every setting of a ListenerPolicy. ResolveForFilterChain decides
// from it alone what a filter chain applies, so a new setting needs a row here.
var listenerPolicySettings = []listenerPolicySetting{
	{
		name: "proxyProtocol", portWide: true, usable: never,
		isSet: func(p *listenerPolicy) bool { return p.proxyProtocol != nil },
		clear: func(p *listenerPolicy) { p.proxyProtocol = nil },
	},
	{
		name: "tcpKeepalive", portWide: true, usable: never,
		isSet: func(p *listenerPolicy) bool { return p.tcpKeepalive != nil },
		clear: func(p *listenerPolicy) { p.tcpKeepalive = nil },
	},
	{
		name: "perConnectionBufferLimitBytes", portWide: true, usable: never,
		isSet: func(p *listenerPolicy) bool { return p.perConnectionBufferLimitBytes != nil },
		clear: func(p *listenerPolicy) { p.perConnectionBufferLimitBytes = nil },
	},
	{
		name: "httpSettings", usable: onProtocols(gwv1.HTTPSProtocolType),
		isSet: func(p *listenerPolicy) bool { return p.http != nil },
		clear: func(p *listenerPolicy) { p.http = nil },
	},
	{
		name: "tcpSettings", usable: onProtocols(gwv1.TLSProtocolType, gwv1.TCPProtocolType),
		isSet: func(p *listenerPolicy) bool { return p.tcp != nil },
		clear: func(p *listenerPolicy) { p.tcp = nil },
	},
	{
		name: "transportSocketConnectTimeout", usable: onProtocols(gwv1.HTTPSProtocolType, gwv1.TLSProtocolType, gwv1.TCPProtocolType),
		isSet: func(p *listenerPolicy) bool { return p.transportSocketConnectTimeout != nil },
		clear: func(p *listenerPolicy) { p.transportSocketConnectTimeout = nil },
	},
	{
		// Client certificate validation configures the TLS context of a listener that terminates TLS.
		name: "clientCertificateValidation",
		usable: func(protocol gwv1.ProtocolType, terminatesTLS bool) bool {
			return terminatesTLS && (protocol == gwv1.HTTPSProtocolType || protocol == gwv1.TLSProtocolType)
		},
		isSet: func(p *listenerPolicy) bool { return p.clientCertificateValidation != nil },
		clear: func(p *listenerPolicy) { p.clientCertificateValidation = nil },
	},
}

// ResolveForFilterChain resolves the policy for the filter chain of a listener of protocol on port
// that it targets by sectionName. That filter chain applies the settings it can use, and only them:
// not the settings that configure a whole port, not those for the filter chains of other
// protocols, and not client certificate validation on a listener that does not terminate TLS. The
// HTTP listeners on a port share one filter chain, so an HTTP listener applies nothing.
// terminatesTLS says whether the listener terminates TLS.
func (d *ListenerPolicyIR) ResolveForFilterChain(protocol gwv1.ProtocolType, port uint32, terminatesTLS bool) FilterChainResolution {
	var res FilterChainResolution
	if d == nil {
		return res
	}
	if protocol == gwv1.HTTPProtocolType {
		res.SharedFilterChain = true
		return res
	}
	cfg := d.forPort(port)
	// Client certificate validation is only set in the default, and applies on every port.
	cfg.clientCertificateValidation = d.defaultPolicy.clientCertificateValidation
	applied := false
	for _, setting := range listenerPolicySettings {
		switch {
		case !setting.isSet(&cfg):
		case setting.usable(protocol, terminatesTLS):
			applied = true
		default:
			res.NotApplied = append(res.NotApplied, setting.name)
			if setting.portWide {
				res.PortWide = append(res.PortWide, setting.name)
			}
		}
	}
	switch {
	case !applied:
	case len(res.NotApplied) == 0:
		res.Policy = d
	default:
		res.Policy = d.only(protocol, terminatesTLS)
	}
	return res
}

// only returns the policy without the settings a filter chain of protocol does not apply.
func (d *ListenerPolicyIR) only(protocol gwv1.ProtocolType, terminatesTLS bool) *ListenerPolicyIR {
	strip := func(pol listenerPolicy) listenerPolicy {
		for _, setting := range listenerPolicySettings {
			if !setting.usable(protocol, terminatesTLS) {
				setting.clear(&pol)
			}
		}
		return pol
	}
	out := &ListenerPolicyIR{ct: d.ct, defaultPolicy: strip(d.defaultPolicy)}
	if d.perPortPolicy != nil {
		out.perPortPolicy = make(map[uint32]listenerPolicy, len(d.perPortPolicy))
		for port, pol := range d.perPortPolicy {
			out.perPortPolicy[port] = strip(pol)
		}
	}
	return out
}

// forPort returns the configuration that applies to a listener on port: the policy's entry for
// the port if it has one, which replaces the default, and the default otherwise.
func (d *ListenerPolicyIR) forPort(port uint32) listenerPolicy {
	if pol, ok := d.perPortPolicy[port]; ok {
		return pol
	}
	return d.defaultPolicy
}

// clone returns a copy of d that can be merged into without changing d. Merging assigns
// fields, except for httpSettings, whose fields are merged into the struct in place.
func (d listenerPolicy) clone() listenerPolicy {
	if d.http != nil {
		http := *d.http
		d.http = &http
	}
	return d
}

func (d listenerPolicy) Equals(d2 listenerPolicy) bool {
	if !proto.Equal(d.proxyProtocol, d2.proxyProtocol) {
		return false
	}

	if !proto.Equal(d.tcpKeepalive, d2.tcpKeepalive) {
		return false
	}

	if !cmputils.PointerValsEqual(d.perConnectionBufferLimitBytes, d2.perConnectionBufferLimitBytes) {
		return false
	}

	if !proto.Equal(d.transportSocketConnectTimeout, d2.transportSocketConnectTimeout) {
		return false
	}

	if (d.clientCertificateValidation == nil) != (d2.clientCertificateValidation == nil) {
		return false
	}
	if d.clientCertificateValidation != nil && !d.clientCertificateValidation.Equals(d2.clientCertificateValidation) {
		return false
	}

	if (d.http == nil) != (d2.http == nil) {
		return false
	}
	if d.http != nil && !d.http.Equals(d2.http) {
		return false
	}

	if !d.tcp.Equals(d2.tcp) {
		return false
	}

	return true
}

var _ ir.PolicyIR = &ListenerPolicyIR{}

type listenerPolicyPluginGwPass struct {
	ir.UnimplementedProxyTranslationPass
	reporter reporter.Reporter
}

var (
	_ ir.ProxyTranslationPass  = &listenerPolicyPluginGwPass{}
	_ ir.PolicyHttpFiltersPass = &listenerPolicyPluginGwPass{}
)

func newListenerPolicyIR(
	krtctx krt.HandlerContext,
	commoncol *collections.CommonCollections,
	ct time.Time,
	spec *kgateway.ListenerPolicySpec,
	objSrc ir.ObjectSource,
) (*ListenerPolicyIR, []error) {
	if spec == nil {
		return nil, nil
	}
	errs := []error{}
	perPort := map[uint32]listenerPolicy{}
	for _, portConfig := range spec.PerPort {
		pol, errs2 := newListenerPolicy(krtctx, commoncol, objSrc, &portConfig.Listener)
		perPort[uint32(portConfig.Port)] = pol //nolint:gosec // G115: we have CEL validation that this is at least 1.
		errs = append(errs, errs2...)
	}

	defaultPolicy, errs2 := newDefaultListenerPolicy(krtctx, commoncol, objSrc, spec.Default)
	errs = append(errs, errs2...)

	return &ListenerPolicyIR{
		ct:            ct,
		defaultPolicy: defaultPolicy,
		perPortPolicy: perPort,
	}, errs
}

func NewPlugin(ctx context.Context, commoncol *collections.CommonCollections) sdk.Plugin {
	cli := kclient.NewFilteredDelayed[*kgateway.ListenerPolicy](
		commoncol.Client,
		kgwwellknown.ListenerPolicyGVR,
		kclient.Filter{ObjectFilter: commoncol.Client.ObjectFilter()},
	)
	col := krt.WrapClient(cli, commoncol.KrtOpts.ToOptions("ListenerPolicy")...)
	gk := kgwwellknown.ListenerPolicyGVK.GroupKind()

	policyCol := krt.NewCollection(col, func(krtctx krt.HandlerContext, i *kgateway.ListenerPolicy) *ir.PolicyWrapper {
		objSrc := ir.ObjectSource{
			Group:     gk.Group,
			Kind:      gk.Kind,
			Namespace: i.Namespace,
			Name:      i.Name,
		}

		polIr, errs := newListenerPolicyIR(krtctx, commoncol, i.CreationTimestamp.Time, &i.Spec, objSrc)
		pol := &ir.PolicyWrapper{
			ObjectSource: objSrc,
			Policy:       i,
			PolicyIR:     polIr,
			TargetRefs:   pluginsdkutils.TargetRefsToPolicyRefsWithSectionName(i.Spec.TargetRefs, i.Spec.TargetSelectors),
			Errors:       errs,
		}

		return pol
	}, commoncol.KrtOpts.ToOptions("ListenerPolicyWrapper")...)
	return sdk.Plugin{
		ExtraHasSynced: col.HasSynced,
		ContributesPolicies: map[schema.GroupKind]sdk.PolicyPlugin{
			kgwwellknown.ListenerPolicyGVK.GroupKind(): {
				NewGatewayTranslationPass: NewGatewayTranslationPass,
				Policies:                  policyCol,
				RegisterPolicyStatus: pluginutils.RegisterPolicyStatus(
					kgwwellknown.ListenerPolicyGVK,
					col,
					cli,
					commoncol.ControllerName,
					func(o *kgateway.ListenerPolicy) gwv1.PolicyStatus { return o.Status },
					func(om metav1.ObjectMeta, st gwv1.PolicyStatus) *kgateway.ListenerPolicy {
						return &kgateway.ListenerPolicy{ObjectMeta: om, Status: st}
					},
				),
				MergePolicies: func(pols []ir.PolicyAtt) ir.PolicyAtt {
					return policy.MergePolicies(pols, MergePolicies, "" /*no merge settings*/)
				},
			},
		},
	}
}

func NewGatewayTranslationPass(tctx ir.GwTranslationCtx, reporter reporter.Reporter) ir.ProxyTranslationPass {
	return &listenerPolicyPluginGwPass{
		reporter: reporter,
	}
}

func (p *listenerPolicyPluginGwPass) Name() string {
	return "listenerpolicy"
}

func (p *listenerPolicyPluginGwPass) getPolicy(policy ir.PolicyIR, port uint32) listenerPolicy {
	pol, ok := policy.(*ListenerPolicyIR)
	if !ok || pol == nil {
		logger.Warn("policy is not listenerPolicy type or is nil", "ok", ok, "pol", pol)
		return listenerPolicy{}
	}

	return pol.forPort(port)
}

func (p *listenerPolicyPluginGwPass) ApplyListenerPlugin(
	pCtx *ir.ListenerContext,
	out *envoylistenerv3.Listener,
) {
	//nolint:sloglint // keep the existing log key; renaming it would break log queries
	logger.Debug("applying to listener", "listener", out.Name, "policyType", fmt.Sprintf("%T", pCtx.Policy))
	cfg := p.getPolicy(pCtx.Policy, pCtx.Port)

	logger.Debug("listenerPolicy found", "proxy_protocol", cfg.proxyProtocol, "per_connection_buffer_limit_bytes", cfg.perConnectionBufferLimitBytes)
	// Add proxy protocol listener filter if configured
	if cfg.proxyProtocol != nil {
		p.applyProxyProtocol(out, cfg.proxyProtocol)
	}
	if cfg.tcpKeepalive != nil {
		out.TcpKeepalive = cfg.tcpKeepalive
	}
	// Set per connection buffer limit if configured
	if cfg.perConnectionBufferLimitBytes != nil {
		out.PerConnectionBufferLimitBytes = &wrapperspb.UInt32Value{Value: *cfg.perConnectionBufferLimitBytes}
	}
}

// ApplyPostListener runs after FilterChains have been built so the plugin can set
// FilterChain level fields like transport_socket_connect_timeout. It is invoked once per
// FilterChain on the listener.
func (p *listenerPolicyPluginGwPass) ApplyPostListener(
	pCtx *ir.ListenerContext,
	out *envoylistenerv3.Listener,
) {
	cfg := p.getPolicy(pCtx.Policy, pCtx.Port)
	if cfg.transportSocketConnectTimeout == nil {
		return
	}
	for _, fc := range out.GetFilterChains() {
		if pCtx.FilterChainName != "" && fc.GetName() != pCtx.FilterChainName {
			continue
		}
		fc.TransportSocketConnectTimeout = cfg.transportSocketConnectTimeout
	}
}

// PolicyHttpFilters returns the HTTP filters that the filter chain's policy calls for: the health
// check and gRPC stats filters. They belong to the chain's connection manager, so they come from
// the policy that configures it, and not from the policies of the Envoy listener, which can have
// several filter chains.
func (p *listenerPolicyPluginGwPass) PolicyHttpFilters(hCtx ir.HttpFiltersContext, fc ir.FilterChainCommon, policy ir.PolicyIR) ([]filters.StagedHttpFilter, error) {
	http := p.getPolicy(policy, hCtx.ListenerPort).http
	if http == nil {
		return nil, nil
	}
	var stagedFilters []filters.StagedHttpFilter

	if healthCheckPolicy := http.healthCheckPolicy; healthCheckPolicy != nil {
		// Add the health check filter after the authz filter but before the rate limit filter
		// This allows the health check filter to be secured by authz if needed, but ensures it won't be rate limited
		stagedFilter, err := filters.NewStagedFilter(
			"envoy.filters.http.health_check",
			healthCheckPolicy,
			filters.AfterStage(filters.AuthZStage),
		)
		if err != nil {
			return nil, err
		}
		stagedFilters = append(stagedFilters, stagedFilter)
	}

	if grpcStats := http.grpcStats; grpcStats != nil {
		// Place the gRPC stats filter just before the router so it observes the
		// final request/response and can emit per-method grpc-status metrics.
		stagedFilter, err := filters.NewStagedFilter(
			"envoy.filters.http.grpc_stats",
			grpcStats,
			filters.BeforeStage(filters.RouteStage),
		)
		if err != nil {
			return nil, err
		}
		stagedFilters = append(stagedFilters, stagedFilter)
	}

	return stagedFilters, nil
}

func (p *listenerPolicyPluginGwPass) ApplyHCM(
	pCtx *ir.HcmContext,
	out *envoy_hcm.HttpConnectionManager,
) error {
	cfg := p.getPolicy(pCtx.Policy, pCtx.ListenerPort)
	policy := cfg.http
	if policy == nil {
		return nil
	}

	// translate access logging configuration
	accessLogs, err := generateAccessLogConfig(pCtx, policy.accessLogPolicies, policy.accessLogConfig)
	if err != nil {
		return err
	}
	out.AccessLog = append(out.GetAccessLog(), accessLogs...)

	// translate tracing configuration
	updateTracingConfig(pCtx, policy.tracingProvider, policy.tracingConfig)
	out.Tracing = policy.tracingConfig

	if policy.localReplyConfig != nil {
		out.LocalReplyConfig = policy.localReplyConfig
	}

	// translate upgrade configuration
	if policy.upgradeConfigs != nil {
		out.UpgradeConfigs = append(out.GetUpgradeConfigs(), policy.upgradeConfigs...)
	}

	// translate useRemoteAddress
	if policy.useRemoteAddress != nil {
		out.UseRemoteAddress = wrapperspb.Bool(*policy.useRemoteAddress)
	}
	if policy.preserveExternalRequestId != nil {
		out.PreserveExternalRequestId = *policy.preserveExternalRequestId
	}
	if policy.generateRequestId != nil {
		out.GenerateRequestId = wrapperspb.Bool(*policy.generateRequestId)
	}
	if policy.normalizePath != nil {
		out.NormalizePath = wrapperspb.Bool(*policy.normalizePath)
	}
	if policy.mergeSlashes != nil {
		out.MergeSlashes = *policy.mergeSlashes
	}
	if policy.pathWithEscapedSlashesAction != nil {
		out.PathWithEscapedSlashesAction = *policy.pathWithEscapedSlashesAction
	}
	if policy.proxy100Continue != nil {
		out.Proxy_100Continue = *policy.proxy100Continue
	}

	// translate xffNumTrustedHops
	if policy.xffNumTrustedHops != nil {
		out.XffNumTrustedHops = *policy.xffNumTrustedHops
	}

	// translate xffConfig (as extension)
	if policy.xffConfig != nil {
		xffConfig, err := utils.MessageToAny(policy.xffConfig)
		if err != nil {
			return err
		}
		out.OriginalIpDetectionExtensions = []*envoycorev3.TypedExtensionConfig{
			{
				Name:        "envoy.http.original_ip_detection.xff",
				TypedConfig: xffConfig,
			},
		}
	}

	// translate skipXffAppend
	if policy.skipXffAppend != nil {
		out.SkipXffAppend = *policy.skipXffAppend
	}

	// translate serverHeaderTransformation
	if policy.serverHeaderTransformation != nil {
		out.ServerHeaderTransformation = *policy.serverHeaderTransformation
	}

	// translate serverName
	if policy.serverName != nil {
		out.ServerName = *policy.serverName
	}

	// translate streamIdleTimeout
	if policy.streamIdleTimeout != nil {
		out.StreamIdleTimeout = durationpb.New(*policy.streamIdleTimeout)
	}
	// early request header modifier
	if len(policy.earlyHeaderMutationExtensions) != 0 {
		out.EarlyHeaderMutationExtensions = append(out.EarlyHeaderMutationExtensions, policy.earlyHeaderMutationExtensions...)
	}

	// translate idleTimeout
	if policy.idleTimeout != nil {
		if out.CommonHttpProtocolOptions == nil {
			out.CommonHttpProtocolOptions = &envoycorev3.HttpProtocolOptions{}
		}
		out.GetCommonHttpProtocolOptions().IdleTimeout = durationpb.New(*policy.idleTimeout)
	}

	if policy.maxConnectionDuration != nil {
		if out.CommonHttpProtocolOptions == nil {
			out.CommonHttpProtocolOptions = &envoycorev3.HttpProtocolOptions{}
		}
		out.GetCommonHttpProtocolOptions().MaxConnectionDuration = durationpb.New(*policy.maxConnectionDuration)
	}

	if policy.maxRequestsPerConnection != nil {
		if out.CommonHttpProtocolOptions == nil {
			out.CommonHttpProtocolOptions = &envoycorev3.HttpProtocolOptions{}
		}
		out.GetCommonHttpProtocolOptions().MaxRequestsPerConnection = wrapperspb.UInt32(*policy.maxRequestsPerConnection)
	}

	if policy.maxHeadersCount != nil {
		if out.CommonHttpProtocolOptions == nil {
			out.CommonHttpProtocolOptions = &envoycorev3.HttpProtocolOptions{}
		}
		out.GetCommonHttpProtocolOptions().MaxHeadersCount = wrapperspb.UInt32(*policy.maxHeadersCount)
	}

	if policy.http2ProtocolOptions != nil {
		out.Http2ProtocolOptions = policy.http2ProtocolOptions
	}

	if policy.preserveHttp1HeaderCase != nil && *policy.preserveHttp1HeaderCase {
		if out.HttpProtocolOptions == nil {
			out.HttpProtocolOptions = &envoycorev3.Http1ProtocolOptions{}
		}
		preservecaseAny, err := utils.MessageToAny(&preserve_case_v3.PreserveCaseFormatterConfig{})
		if err != nil {
			// shouldn't happen
			logger.Error("error translating preserveHttp1HeaderCase", "error", err)
			return nil
		}
		out.GetHttpProtocolOptions().HeaderKeyFormat = &envoycorev3.Http1ProtocolOptions_HeaderKeyFormat{
			HeaderFormat: &envoycorev3.Http1ProtocolOptions_HeaderKeyFormat_StatefulFormatter{
				StatefulFormatter: &envoycorev3.TypedExtensionConfig{
					Name:        "envoy.http.stateful_header_formatters.preserve_case",
					TypedConfig: preservecaseAny,
				},
			},
		}
	}

	if policy.acceptHttp10 != nil && *policy.acceptHttp10 {
		if out.HttpProtocolOptions == nil {
			out.HttpProtocolOptions = &envoycorev3.Http1ProtocolOptions{}
		}
		out.HttpProtocolOptions.AcceptHttp_10 = true
	}

	if policy.defaultHostForHttp10 != nil {
		if out.HttpProtocolOptions == nil {
			out.HttpProtocolOptions = &envoycorev3.Http1ProtocolOptions{}
		}
		out.HttpProtocolOptions.DefaultHostForHttp_10 = *policy.defaultHostForHttp10
	}

	// translate maxRequestHeadersKb
	if policy.maxRequestHeadersKb != nil {
		out.MaxRequestHeadersKb = wrapperspb.UInt32(*policy.maxRequestHeadersKb)
	}

	// translate uuidRequestIdConfig
	if policy.uuidRequestIdConfig != nil {
		requestIdExtensionAny, err := utils.MessageToAny(policy.uuidRequestIdConfig)
		if err != nil {
			logger.Error("error translating uuidRequestIdConfig", "error", err)
			return err
		}
		out.RequestIdExtension = &envoy_hcm.RequestIDExtension{
			TypedConfig: requestIdExtensionAny,
		}
	}

	if policy.forwardClientCertMode != nil {
		out.ForwardClientCertDetails = *policy.forwardClientCertMode
	}
	if policy.setCurrentClientCertDetails != nil {
		out.SetCurrentClientCertDetails = policy.setCurrentClientCertDetails
	}
	if policy.stripHostPortMode != nil {
		switch *policy.stripHostPortMode {
		case kgateway.StripMatchingHostPortMode:
			out.StripMatchingHostPort = true
		case kgateway.StripAnyHostPortMode:
			// strip_any_host_port lives inside a oneof strip_port_mode in the Envoy proto,
			// so Go protobuf requires a wrapper struct rather than a plain bool assignment.
			out.StripPortMode = &envoy_hcm.HttpConnectionManager_StripAnyHostPort{StripAnyHostPort: true}
		}
	}
	if policy.stripTrailingHostDot != nil {
		out.StripTrailingHostDot = *policy.stripTrailingHostDot
	}

	return nil
}

func convertProxyProtocolConfig(objSrc ir.ObjectSource, config *kgateway.ProxyProtocolConfig) *anypb.Any {
	if config == nil {
		return nil
	}
	// Create the proxy protocol configuration
	proxyProtocolConfig := &proxy_protocol.ProxyProtocol{
		StatPrefix: fmt.Sprintf("%s_%s", objSrc.Namespace, objSrc.Name),
	}
	if config.AllowRequestsWithoutProxyProtocol != nil {
		proxyProtocolConfig.AllowRequestsWithoutProxyProtocol = *config.AllowRequestsWithoutProxyProtocol
	}

	// Marshal to Any
	proxyProtocolAny, err := utils.MessageToAny(proxyProtocolConfig)
	if err != nil {
		logger.Error("failed to marshal proxy protocol config",
			"error", err)
	}
	return proxyProtocolAny
}

func convertClientCertificateValidationConfig(_ ir.ObjectSource, config *kgateway.ClientCertificateValidationConfig) *ir.ClientCertificateValidationIR {
	if config == nil {
		return nil
	}

	requireClientCertificate := config.Mode == kgateway.ClientCertificateValidationModeRequire

	return &ir.ClientCertificateValidationIR{
		RequireClientCertificate: requireClientCertificate,
		CACertificateRefs:        config.CACertificateRefs,
	}
}

func (p *listenerPolicyPluginGwPass) applyProxyProtocol(
	out *envoylistenerv3.Listener,
	proxyProtocolAny *anypb.Any,
) {
	// Check if proxy protocol filter already exists (e.g., from sandwich plugin)
	for _, lf := range out.GetListenerFilters() {
		if lf.Name == wellknown.ProxyProtocol {
			logger.Warn("proxy protocol listener filter already exists, skipping",
				"listener", out.Name,
				"note", "this may conflict with waypoint sandwich mode")
			return
		}
	}

	// Create the listener filter
	listenerFilter := &envoylistenerv3.ListenerFilter{
		Name: wellknown.ProxyProtocol,
		ConfigType: &envoylistenerv3.ListenerFilter_TypedConfig{
			TypedConfig: proxyProtocolAny,
		},
	}

	// Prepend the proxy protocol filter to the beginning of the listener filters
	// This ensures it runs before TLS inspector and other filters
	// Given that we currently only have 2 listener filters, this one and tls_inspector, this should be sufficient
	// if we get more listener filters in the future we may need a more robust ordering mechanism
	out.ListenerFilters = append([]*envoylistenerv3.ListenerFilter{listenerFilter}, out.GetListenerFilters()...)

	logger.Debug("added proxy protocol listener filter", "listener", out.Name)
}
