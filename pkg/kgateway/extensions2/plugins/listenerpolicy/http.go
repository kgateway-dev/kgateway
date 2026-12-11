package listenerpolicy

import (
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"time"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	envoytracev3 "github.com/envoyproxy/go-control-plane/envoy/config/trace/v3"
	grpcstatsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/grpc_stats/v3"
	healthcheckv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/health_check/v3"
	envoy_hcm "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	envoy_header_mutationv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/http/early_header_mutation/header_mutation/v3"
	envoyxffv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/http/original_ip_detection/xff/v3"
	envoyuuidv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/request_id/uuid/v3"
	envoymatcherv3 "github.com/envoyproxy/go-control-plane/envoy/type/matcher/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"istio.io/istio/pkg/kube/krt"
	"k8s.io/utils/ptr"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/pluginutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/cmputils"
)

const (
	minHTTP2WindowSizeBytes int64 = 65535
	maxHTTP2WindowSizeBytes int64 = 2147483647
)

type HttpListenerPolicyIr struct {
	upgradeConfigs               []*envoy_hcm.HttpConnectionManager_UpgradeConfig
	useRemoteAddress             *bool
	xffNumTrustedHops            *uint32
	xffConfig                    *envoyxffv3.XffConfig
	skipXffAppend                *bool
	serverHeaderTransformation   *envoy_hcm.HttpConnectionManager_ServerHeaderTransformation
	serverName                   *string
	streamIdleTimeout            *time.Duration
	idleTimeout                  *time.Duration
	maxConnectionDuration        *time.Duration
	http2ProtocolOptions         *envoycorev3.Http2ProtocolOptions
	healthCheckPolicy            *healthcheckv3.HealthCheck
	grpcStats                    *grpcstatsv3.FilterConfig
	preserveHttp1HeaderCase      *bool
	preserveExternalRequestId    *bool
	generateRequestId            *bool
	normalizePath                *bool
	mergeSlashes                 *bool
	pathWithEscapedSlashesAction *envoy_hcm.HttpConnectionManager_PathWithEscapedSlashesAction
	proxy100Continue             *bool
	// For a better UX, we set the default serviceName for access logs to the envoy cluster name (`<gateway-name>.<gateway-namespace>`).
	// Since the gateway name can only be determined during translation, the access log configs and policies
	// are stored so that during translation, the default serviceName is set if not already provided
	// and the final config is then marshalled.
	accessLogConfig   []proto.Message
	accessLogPolicies []kgateway.AccessLog
	// For a better UX, the default serviceName for tracing is set to the envoy cluster name (`<gateway-name>.<gateway-namespace>`).
	// Since the gateway name can only be determined during translation, the tracing config is split into the provider
	// and the actual config. During translation, the default serviceName is set if not already provided
	// and the final config is then marshalled.
	tracingProvider               *envoytracev3.OpenTelemetryConfig
	tracingConfig                 *envoy_hcm.HttpConnectionManager_Tracing
	localReplyConfig              *envoy_hcm.LocalReplyConfig
	acceptHttp10                  *bool
	defaultHostForHttp10          *string
	earlyHeaderMutationExtensions []*envoycorev3.TypedExtensionConfig
	maxRequestHeadersKb           *uint32
	maxRequestsPerConnection      *uint32
	maxHeadersCount               *uint32
	uuidRequestIdConfig           *envoyuuidv3.UuidRequestIdConfig
	forwardClientCertMode         *envoy_hcm.HttpConnectionManager_ForwardClientCertDetails
	setCurrentClientCertDetails   *envoy_hcm.HttpConnectionManager_SetCurrentClientCertDetails
	stripHostPortMode             *kgateway.StripHostPortMode
	stripTrailingHostDot          *bool
}

func (d *HttpListenerPolicyIr) Equals(in any) bool {
	d2, ok := in.(*HttpListenerPolicyIr)
	if !ok {
		return false
	}

	// Check the AccessLog slice
	if !slices.EqualFunc(d.accessLogConfig, d2.accessLogConfig, func(log proto.Message, log2 proto.Message) bool {
		return proto.Equal(log, log2)
	}) {
		return false
	}
	if !slices.EqualFunc(d.accessLogPolicies, d2.accessLogPolicies, func(log kgateway.AccessLog, log2 kgateway.AccessLog) bool {
		return reflect.DeepEqual(log, log2) //nolint:krtequals // AccessLog is a deep API type with no protos: DeepEqual can only err toward a needless recompute, while a hand-written comparison would miss fields added later
	}) {
		return false
	}

	// Check tracing
	if !proto.Equal(d.tracingProvider, d2.tracingProvider) {
		return false
	}
	if !proto.Equal(d.tracingConfig, d2.tracingConfig) {
		return false
	}

	// Check local reply
	if !proto.Equal(d.localReplyConfig, d2.localReplyConfig) {
		return false
	}

	// Check upgrade configs
	if !slices.EqualFunc(d.upgradeConfigs, d2.upgradeConfigs, func(cfg, cfg2 *envoy_hcm.HttpConnectionManager_UpgradeConfig) bool {
		return proto.Equal(cfg, cfg2)
	}) {
		return false
	}

	// Check useRemoteAddress
	if !cmputils.PointerValsEqual(d.useRemoteAddress, d2.useRemoteAddress) {
		return false
	}

	if !cmputils.PointerValsEqual(d.preserveExternalRequestId, d2.preserveExternalRequestId) {
		return false
	}

	if !cmputils.PointerValsEqual(d.generateRequestId, d2.generateRequestId) {
		return false
	}

	if !cmputils.PointerValsEqual(d.normalizePath, d2.normalizePath) {
		return false
	}

	if !cmputils.PointerValsEqual(d.mergeSlashes, d2.mergeSlashes) {
		return false
	}

	if !cmputils.PointerValsEqual(d.pathWithEscapedSlashesAction, d2.pathWithEscapedSlashesAction) {
		return false
	}

	// Check xffNumTrustedHops
	if !cmputils.PointerValsEqual(d.xffNumTrustedHops, d2.xffNumTrustedHops) {
		return false
	}

	if !cmputils.PointerValsEqual(d.proxy100Continue, d2.proxy100Continue) {
		return false
	}

	// Check xffConfig
	if !proto.Equal(d.xffConfig, d2.xffConfig) {
		return false
	}

	// Check skipXffAppend
	if !cmputils.PointerValsEqual(d.skipXffAppend, d2.skipXffAppend) {
		return false
	}

	// Check serverHeaderTransformation
	if !cmputils.PointerValsEqual(d.serverHeaderTransformation, d2.serverHeaderTransformation) {
		return false
	}

	// Check serverName
	if !cmputils.PointerValsEqual(d.serverName, d2.serverName) {
		return false
	}

	// Check streamIdleTimeout
	if !cmputils.PointerValsEqual(d.streamIdleTimeout, d2.streamIdleTimeout) {
		return false
	}

	// Check idleTimeout
	if !cmputils.PointerValsEqual(d.idleTimeout, d2.idleTimeout) {
		return false
	}

	if !cmputils.PointerValsEqual(d.maxConnectionDuration, d2.maxConnectionDuration) {
		return false
	}

	if !proto.Equal(d.http2ProtocolOptions, d2.http2ProtocolOptions) {
		return false
	}

	// Check healthCheckPolicy
	if d.healthCheckPolicy == nil && d2.healthCheckPolicy != nil {
		return false
	}
	if d.healthCheckPolicy != nil && d2.healthCheckPolicy == nil {
		return false
	}
	if d.healthCheckPolicy != nil && d2.healthCheckPolicy != nil && !proto.Equal(d.healthCheckPolicy, d2.healthCheckPolicy) {
		return false
	}

	// Check healthCheckPolicy
	if !proto.Equal(d.healthCheckPolicy, d2.healthCheckPolicy) {
		return false
	}

	// Check grpcStats
	if (d.grpcStats == nil) != (d2.grpcStats == nil) {
		return false
	}
	if d.grpcStats != nil && !proto.Equal(d.grpcStats, d2.grpcStats) {
		return false
	}

	if !cmputils.PointerValsEqual(d.preserveHttp1HeaderCase, d2.preserveHttp1HeaderCase) {
		return false
	}

	if !cmputils.PointerValsEqual(d.acceptHttp10, d2.acceptHttp10) {
		return false
	}

	if !cmputils.PointerValsEqual(d.defaultHostForHttp10, d2.defaultHostForHttp10) {
		return false
	}

	if !slices.EqualFunc(d.earlyHeaderMutationExtensions, d2.earlyHeaderMutationExtensions, func(a, b *envoycorev3.TypedExtensionConfig) bool {
		return proto.Equal(a, b)
	}) {
		return false
	}

	if !cmputils.PointerValsEqual(d.maxRequestHeadersKb, d2.maxRequestHeadersKb) {
		return false
	}

	if !cmputils.PointerValsEqual(d.maxRequestsPerConnection, d2.maxRequestsPerConnection) {
		return false
	}

	if !cmputils.PointerValsEqual(d.maxHeadersCount, d2.maxHeadersCount) {
		return false
	}

	if !proto.Equal(d.uuidRequestIdConfig, d2.uuidRequestIdConfig) {
		return false
	}

	if !cmputils.PointerValsEqual(d.forwardClientCertMode, d2.forwardClientCertMode) {
		return false
	}

	if !proto.Equal(d.setCurrentClientCertDetails, d2.setCurrentClientCertDetails) {
		return false
	}

	if !cmputils.PointerValsEqual(d.stripHostPortMode, d2.stripHostPortMode) {
		return false
	}

	if !cmputils.PointerValsEqual(d.stripTrailingHostDot, d2.stripTrailingHostDot) {
		return false
	}

	return true
}

func NewHttpListenerPolicy(krtctx krt.HandlerContext, commoncol *collections.CommonCollections, h *kgateway.HTTPSettings, objSrc ir.ObjectSource) (*HttpListenerPolicyIr, []error) {
	if h == nil {
		return nil, nil
	}
	errs := []error{}
	accessLog, err := convertAccessLogConfig(h.AccessLog, hcmAccessLog, commoncol, krtctx, objSrc)
	if err != nil {
		logger.Error("error translating access log", "error", err)
		errs = append(errs, err)
	}

	tracingProvider, tracingConfig, err := convertTracingConfig(h, commoncol, krtctx, objSrc)
	if err != nil {
		logger.Error("error translating tracing", "error", err)
		errs = append(errs, err)
	}

	localReplyConfig, err := convertLocalReplyConfig(h, commoncol, krtctx, objSrc)
	if err != nil {
		logger.Error("error translating local reply config", "error", err)
		errs = append(errs, err)
	}

	upgradeConfigs := convertUpgradeConfig(h)
	serverHeaderTransformation := convertServerHeaderTransformation(h.ServerHeaderTransformation)
	pathWithEscapedSlashesAction := convertPathWithEscapedSlashesAction(h.PathWithEscapedSlashesAction)
	serverName := h.ServerName

	// Convert streamIdleTimeout from metav1.Duration to time.Duration
	var streamIdleTimeout *time.Duration
	if h.StreamIdleTimeout != nil {
		duration := h.StreamIdleTimeout.Duration
		streamIdleTimeout = &duration
	}

	var idleTimeout *time.Duration
	if h.IdleTimeout != nil {
		duration := h.IdleTimeout.Duration
		idleTimeout = &duration
	}

	var maxConnectionDuration *time.Duration
	if h.MaxConnectionDuration != nil {
		duration := h.MaxConnectionDuration.Duration
		maxConnectionDuration = &duration
	}

	var http2ProtocolOptions *envoycorev3.Http2ProtocolOptions
	if h.Http2ProtocolOptions != nil {
		http2ProtocolOptionsErrs := validateHTTP2ProtocolOptions(h.Http2ProtocolOptions)
		for _, err := range http2ProtocolOptionsErrs {
			logger.Error("error translating http2 protocol options", "error", err)
			errs = append(errs, err)
		}
		if len(http2ProtocolOptionsErrs) == 0 {
			http2ProtocolOptions = translateHttp2ProtocolOptions(h.Http2ProtocolOptions)
		}
	}

	healthCheckPolicy := convertHealthCheckPolicy(h)
	grpcStats := convertGrpcStats(h)

	var xffNumTrustedHops *uint32
	if h.XffNumTrustedHops != nil {
		xffNumTrustedHops = new(uint32(*h.XffNumTrustedHops)) // nolint:gosec // G115: kubebuilder validation ensures safe for uint32
	}

	var xffConfig *envoyxffv3.XffConfig
	// Envoy will create a default XFF Original IP Detection extension and completely ignore skipXffAppend when useRemoteAddress is false.
	// So we explicitly create the configuration here that will be able to use the configured skipXffAppend.
	if h.UseRemoteAddress != nil && !*h.UseRemoteAddress {
		xffConfig = &envoyxffv3.XffConfig{}
	}

	if xffNumTrustedHops != nil && xffConfig != nil {
		xffConfig.XffNumTrustedHops = *xffNumTrustedHops
		// Set to nil so it doesn't get added to Envoy config anymore
		xffNumTrustedHops = nil
	}

	// xffConfig should always be non-nil here since xffTrustedCIDRs may only be set if useRemoteAddress is false, but check regardless
	if xffConfig != nil && len(h.XffTrustedCIDRs) > 0 {
		var ranges []*envoycorev3.CidrRange
		for _, cidr := range h.XffTrustedCIDRs {
			ip, ipNet, err := net.ParseCIDR(string(cidr))
			if err != nil {
				logger.Error("error parsing CIDR for XFF trust", "error", err)
				errs = append(errs, err)
				continue
			}
			maskSize, _ := ipNet.Mask.Size()
			ranges = append(ranges, &envoycorev3.CidrRange{
				AddressPrefix: ip.String(),
				PrefixLen:     &wrapperspb.UInt32Value{Value: uint32(maskSize)}, // nolint:gosec // prefixLen is validated by net.ParseCIDR
			})
		}
		xffConfig.XffTrustedCidrs = &envoyxffv3.XffTrustedCidrs{Cidrs: ranges}
	}

	if xffConfig != nil && h.SkipXffAppend != nil {
		xffConfig.SkipXffAppend = &wrapperspb.BoolValue{Value: *h.SkipXffAppend}
	}

	var maxRequestHeadersKb *uint32
	if h.MaxRequestHeadersKb != nil {
		maxRequestHeadersKb = new(uint32(*h.MaxRequestHeadersKb)) // nolint:gosec // G115: kubebuilder validation ensures safe for uint32
	}

	var maxRequestsPerConnection *uint32
	if h.MaxRequestsPerConnection != nil && *h.MaxRequestsPerConnection > 0 {
		maxRequestsPerConnection = new(uint32(*h.MaxRequestsPerConnection)) // nolint:gosec // G115: kubebuilder validation ensures safe for uint32
	}

	var maxHeadersCount *uint32
	if h.MaxHeadersCount != nil {
		maxHeadersCount = new(uint32(*h.MaxHeadersCount)) // nolint:gosec // G115: kubebuilder validation ensures value >= 1, safe for uint32
	}

	var uuidRequestIdConfig *envoyuuidv3.UuidRequestIdConfig
	if h.UuidRequestIdConfig != nil {
		uuidRequestIdConfig = &envoyuuidv3.UuidRequestIdConfig{
			PackTraceReason:              wrapperspb.Bool(ptr.Deref(h.UuidRequestIdConfig.PackTraceReason, true)),
			UseRequestIdForTraceSampling: wrapperspb.Bool(ptr.Deref(h.UuidRequestIdConfig.UseRequestIDForTraceSampling, true)),
		}
	}

	var forwardClientCertMode *envoy_hcm.HttpConnectionManager_ForwardClientCertDetails
	var setCurrentClientCertDetails *envoy_hcm.HttpConnectionManager_SetCurrentClientCertDetails
	if fccd := h.ForwardClientCertDetails; fccd != nil {
		if fccd.Mode != nil {
			switch *fccd.Mode {
			case kgateway.ForwardClientCertModeSanitize:
				forwardClientCertMode = new(envoy_hcm.HttpConnectionManager_SANITIZE)
			case kgateway.ForwardClientCertModeForwardOnly:
				forwardClientCertMode = new(envoy_hcm.HttpConnectionManager_FORWARD_ONLY)
			case kgateway.ForwardClientCertModeAppendForward:
				forwardClientCertMode = new(envoy_hcm.HttpConnectionManager_APPEND_FORWARD)
			case kgateway.ForwardClientCertModeSanitizeSet:
				forwardClientCertMode = new(envoy_hcm.HttpConnectionManager_SANITIZE_SET)
			case kgateway.ForwardClientCertModeAlwaysForwardOnly:
				forwardClientCertMode = new(envoy_hcm.HttpConnectionManager_ALWAYS_FORWARD_ONLY)
			}
		}
		if d := fccd.Details; d != nil {
			setCurrentClientCertDetails = &envoy_hcm.HttpConnectionManager_SetCurrentClientCertDetails{
				Cert:  ptr.Deref(d.Cert, false),
				Chain: ptr.Deref(d.Chain, false),
				Dns:   ptr.Deref(d.DNS, false),
				Uri:   ptr.Deref(d.URI, false),
			}
			if d.Subject != nil {
				setCurrentClientCertDetails.Subject = wrapperspb.Bool(*d.Subject)
			}
			// If Details is set but Mode is not, default to SANITIZE_SET so the
			// configuration has effect (Envoy's default SANITIZE strips XFCC).
			if forwardClientCertMode == nil {
				forwardClientCertMode = new(envoy_hcm.HttpConnectionManager_SANITIZE_SET)
			}
		}
	}

	return &HttpListenerPolicyIr{
		accessLogConfig:               accessLog,
		accessLogPolicies:             h.AccessLog,
		tracingProvider:               tracingProvider,
		tracingConfig:                 tracingConfig,
		localReplyConfig:              localReplyConfig,
		upgradeConfigs:                upgradeConfigs,
		useRemoteAddress:              h.UseRemoteAddress,
		preserveExternalRequestId:     h.PreserveExternalRequestId,
		generateRequestId:             h.GenerateRequestId,
		normalizePath:                 h.NormalizePath,
		mergeSlashes:                  h.MergeSlashes,
		pathWithEscapedSlashesAction:  pathWithEscapedSlashesAction,
		proxy100Continue:              h.Proxy100Continue,
		xffNumTrustedHops:             xffNumTrustedHops,
		xffConfig:                     xffConfig,
		skipXffAppend:                 h.SkipXffAppend,
		serverHeaderTransformation:    serverHeaderTransformation,
		serverName:                    serverName,
		streamIdleTimeout:             streamIdleTimeout,
		idleTimeout:                   idleTimeout,
		maxConnectionDuration:         maxConnectionDuration,
		http2ProtocolOptions:          http2ProtocolOptions,
		healthCheckPolicy:             healthCheckPolicy,
		grpcStats:                     grpcStats,
		preserveHttp1HeaderCase:       h.PreserveHttp1HeaderCase,
		acceptHttp10:                  h.AcceptHttp10,
		defaultHostForHttp10:          h.DefaultHostForHttp10,
		earlyHeaderMutationExtensions: convertHeaderMutations(h.EarlyRequestHeaderModifier),
		maxRequestHeadersKb:           maxRequestHeadersKb,
		maxRequestsPerConnection:      maxRequestsPerConnection,
		maxHeadersCount:               maxHeadersCount,
		uuidRequestIdConfig:           uuidRequestIdConfig,
		forwardClientCertMode:         forwardClientCertMode,
		setCurrentClientCertDetails:   setCurrentClientCertDetails,
		stripHostPortMode:             h.StripHostPortMode,
		stripTrailingHostDot:          h.StripTrailingHostDot,
	}, errs
}

func convertUpgradeConfig(policy *kgateway.HTTPSettings) []*envoy_hcm.HttpConnectionManager_UpgradeConfig {
	if policy.UpgradeConfig == nil {
		return nil
	}

	configs := make([]*envoy_hcm.HttpConnectionManager_UpgradeConfig, 0, len(policy.UpgradeConfig.EnabledUpgrades))
	for _, upgradeType := range policy.UpgradeConfig.EnabledUpgrades {
		configs = append(configs, &envoy_hcm.HttpConnectionManager_UpgradeConfig{
			UpgradeType: upgradeType,
		})
	}
	return configs
}

func convertServerHeaderTransformation(transformation *kgateway.ServerHeaderTransformation) *envoy_hcm.HttpConnectionManager_ServerHeaderTransformation {
	if transformation == nil {
		return nil
	}

	switch *transformation {
	case kgateway.OverwriteServerHeaderTransformation:
		val := envoy_hcm.HttpConnectionManager_OVERWRITE
		return &val
	case kgateway.AppendIfAbsentServerHeaderTransformation:
		val := envoy_hcm.HttpConnectionManager_APPEND_IF_ABSENT
		return &val
	case kgateway.PassThroughServerHeaderTransformation:
		val := envoy_hcm.HttpConnectionManager_PASS_THROUGH
		return &val
	default:
		return nil
	}
}

func convertPathWithEscapedSlashesAction(action *kgateway.PathWithEscapedSlashesAction) *envoy_hcm.HttpConnectionManager_PathWithEscapedSlashesAction {
	if action == nil {
		return nil
	}

	switch *action {
	case kgateway.PathWithEscapedSlashesActionKeepUnchanged:
		return new(envoy_hcm.HttpConnectionManager_KEEP_UNCHANGED)
	case kgateway.PathWithEscapedSlashesActionRejectRequest:
		return new(envoy_hcm.HttpConnectionManager_REJECT_REQUEST)
	case kgateway.PathWithEscapedSlashesActionUnescapeAndRedirect:
		return new(envoy_hcm.HttpConnectionManager_UNESCAPE_AND_REDIRECT)
	case kgateway.PathWithEscapedSlashesActionUnescapeAndForward:
		return new(envoy_hcm.HttpConnectionManager_UNESCAPE_AND_FORWARD)
	default:
		return nil
	}
}

func translateHttp2ProtocolOptions(http2ProtocolOptions *kgateway.ListenerHTTP2ProtocolOptions) *envoycorev3.Http2ProtocolOptions {
	out := &envoycorev3.Http2ProtocolOptions{}
	if http2ProtocolOptions.MaxConcurrentStreams != nil {
		out.MaxConcurrentStreams = &wrapperspb.UInt32Value{Value: uint32(*http2ProtocolOptions.MaxConcurrentStreams)} //nolint:gosec // G115: API type constrains value to non-negative int32, safe for uint32
	}
	if http2ProtocolOptions.InitialStreamWindowSize != nil {
		out.InitialStreamWindowSize = &wrapperspb.UInt32Value{Value: uint32(http2ProtocolOptions.InitialStreamWindowSize.Value())} //nolint:gosec // G115: plugin validation ensures 65535-2147483647 range, safe for uint32
	}
	if http2ProtocolOptions.InitialConnectionWindowSize != nil {
		out.InitialConnectionWindowSize = &wrapperspb.UInt32Value{Value: uint32(http2ProtocolOptions.InitialConnectionWindowSize.Value())} //nolint:gosec // G115: plugin validation ensures 65535-2147483647 range, safe for uint32
	}
	if http2ProtocolOptions.AllowConnect != nil {
		out.AllowConnect = *http2ProtocolOptions.AllowConnect
	}
	return out
}

func validateHTTP2ProtocolOptions(http2ProtocolOptions *kgateway.ListenerHTTP2ProtocolOptions) []error {
	if http2ProtocolOptions == nil {
		return nil
	}

	var errs []error
	if http2ProtocolOptions.InitialStreamWindowSize != nil {
		if err := validateHTTP2WindowSize("initialStreamWindowSize", http2ProtocolOptions.InitialStreamWindowSize.Value()); err != nil {
			errs = append(errs, err)
		}
	}
	if http2ProtocolOptions.InitialConnectionWindowSize != nil {
		if err := validateHTTP2WindowSize("initialConnectionWindowSize", http2ProtocolOptions.InitialConnectionWindowSize.Value()); err != nil {
			errs = append(errs, err)
		}
	}

	return errs
}

func validateHTTP2WindowSize(fieldName string, value int64) error {
	if value < minHTTP2WindowSizeBytes || value > maxHTTP2WindowSizeBytes {
		return fmt.Errorf("%s must be between %d and %d bytes (inclusive), got %d", fieldName, minHTTP2WindowSizeBytes, maxHTTP2WindowSizeBytes, value)
	}
	return nil
}

func convertHealthCheckPolicy(policy *kgateway.HTTPSettings) *healthcheckv3.HealthCheck {
	if policy.HealthCheck != nil {
		return &healthcheckv3.HealthCheck{
			PassThroughMode: wrapperspb.Bool(false),
			Headers: []*envoyroutev3.HeaderMatcher{{
				Name: ":path",
				HeaderMatchSpecifier: &envoyroutev3.HeaderMatcher_StringMatch{
					StringMatch: &envoymatcherv3.StringMatcher{
						MatchPattern: &envoymatcherv3.StringMatcher_Exact{
							Exact: policy.HealthCheck.Path,
						},
					},
				},
			}},
		}
	}
	return nil
}

// convertGrpcStats builds the config for Envoy's gRPC statistics HTTP filter
// (envoy.filters.http.grpc_stats). Returns nil when GrpcStats is not configured.
func convertGrpcStats(policy *kgateway.HTTPSettings) *grpcstatsv3.FilterConfig {
	if policy.GrpcStats == nil {
		return nil
	}
	gs := policy.GrpcStats

	cfg := &grpcstatsv3.FilterConfig{}
	if gs.EnableUpstreamStats != nil {
		cfg.EnableUpstreamStats = *gs.EnableUpstreamStats
	}

	switch {
	case gs.StatsForAllMethods != nil:
		cfg.PerMethodStatSpecifier = &grpcstatsv3.FilterConfig_StatsForAllMethods{
			StatsForAllMethods: wrapperspb.Bool(*gs.StatsForAllMethods),
		}
	case len(gs.MethodAllowlist) > 0:
		cfg.PerMethodStatSpecifier = &grpcstatsv3.FilterConfig_IndividualMethodStatsAllowlist{
			IndividualMethodStatsAllowlist: buildGrpcMethodList(gs.MethodAllowlist),
		}
	}

	return cfg
}

// buildGrpcMethodList converts fully-qualified gRPC methods ("/svc/method")
// into an Envoy GrpcMethodList, grouping method names under their service.
func buildGrpcMethodList(methods []string) *envoycorev3.GrpcMethodList {
	// Preserve first-seen service order for deterministic output.
	order := make([]string, 0)
	byService := make(map[string][]string)
	for _, m := range methods {
		trimmed := strings.Trim(m, "/")
		svc, method, ok := strings.Cut(trimmed, "/")
		if !ok || svc == "" {
			continue
		}
		if _, seen := byService[svc]; !seen {
			order = append(order, svc)
		}
		byService[svc] = append(byService[svc], method)
	}

	list := &envoycorev3.GrpcMethodList{}
	for _, svc := range order {
		list.Services = append(list.Services, &envoycorev3.GrpcMethodList_Service{
			Name:        svc,
			MethodNames: byService[svc],
		})
	}
	return list
}

func convertHeaderMutations(spec *gwv1.HTTPHeaderFilter) []*envoycorev3.TypedExtensionConfig {
	mutations := pluginutils.ConvertMutations(spec)
	if len(mutations) == 0 {
		return nil
	}

	policy := &envoy_header_mutationv3.HeaderMutation{
		Mutations: mutations,
	}

	return []*envoycorev3.TypedExtensionConfig{{
		Name:        "envoy.http.early_header_mutation.header_mutation",
		TypedConfig: utils.MustMessageToAny(policy),
	}}
}
