package backendconfigpolicy

import (
	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	preserve_case_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/http/header_formatters/preserve_case/v3"
	envoy_upstreams_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/upstreams/http/v3"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	translatorutils "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func translateCommonHttpProtocolOptions(commonHttpProtocolOptions *kgateway.CommonHttpProtocolOptions) *envoycorev3.HttpProtocolOptions {
	out := &envoycorev3.HttpProtocolOptions{}
	if commonHttpProtocolOptions.MaxRequestsPerConnection != nil {
		out.MaxRequestsPerConnection = &wrapperspb.UInt32Value{Value: uint32(*commonHttpProtocolOptions.MaxRequestsPerConnection)} //nolint:gosec // G115: kubebuilder validation ensures 0 <= value <= 4294967295, safe for uint32
	}
	if commonHttpProtocolOptions.IdleTimeout != nil {
		out.IdleTimeout = durationpb.New(commonHttpProtocolOptions.IdleTimeout.Duration)
	}
	if commonHttpProtocolOptions.MaxConnectionDuration != nil {
		out.MaxConnectionDuration = durationpb.New(commonHttpProtocolOptions.MaxConnectionDuration.Duration)
	}

	if commonHttpProtocolOptions.MaxHeadersCount != nil {
		out.MaxHeadersCount = &wrapperspb.UInt32Value{Value: uint32(*commonHttpProtocolOptions.MaxHeadersCount)} //nolint:gosec // G115: kubebuilder validation ensures 1 <= value <= 2147483647, safe for uint32
	}

	if commonHttpProtocolOptions.MaxStreamDuration != nil {
		out.MaxStreamDuration = durationpb.New(commonHttpProtocolOptions.MaxStreamDuration.Duration)
	}

	return out
}

func translateHttp1ProtocolOptions(http1ProtocolOptions *kgateway.Http1ProtocolOptions) (*envoycorev3.Http1ProtocolOptions, error) {
	out := &envoycorev3.Http1ProtocolOptions{}
	if http1ProtocolOptions.EnableTrailers != nil {
		out.EnableTrailers = *http1ProtocolOptions.EnableTrailers
	}

	if http1ProtocolOptions.PreserveHttp1HeaderCase != nil && *http1ProtocolOptions.PreserveHttp1HeaderCase {
		typedConfig, err := utils.MessageToAny(&preserve_case_v3.PreserveCaseFormatterConfig{})
		if err != nil {
			return nil, err
		}
		out.HeaderKeyFormat = &envoycorev3.Http1ProtocolOptions_HeaderKeyFormat{
			HeaderFormat: &envoycorev3.Http1ProtocolOptions_HeaderKeyFormat_StatefulFormatter{
				StatefulFormatter: &envoycorev3.TypedExtensionConfig{
					Name:        PreserveCasePlugin,
					TypedConfig: typedConfig,
				},
			},
		}
	}

	if http1ProtocolOptions.OverrideStreamErrorOnInvalidHttpMessage != nil {
		out.OverrideStreamErrorOnInvalidHttpMessage = &wrapperspb.BoolValue{Value: *http1ProtocolOptions.OverrideStreamErrorOnInvalidHttpMessage}
	}

	return out, nil
}

func translateHttp2ProtocolOptions(http2ProtocolOptions *kgateway.Http2ProtocolOptions) *envoycorev3.Http2ProtocolOptions {
	out := &envoycorev3.Http2ProtocolOptions{}
	if http2ProtocolOptions.MaxConcurrentStreams != nil {
		out.MaxConcurrentStreams = &wrapperspb.UInt32Value{Value: uint32(*http2ProtocolOptions.MaxConcurrentStreams)} //nolint:gosec // G115: kubebuilder validation ensures 0 <= value <= 4294967295, safe for uint32
	}
	if http2ProtocolOptions.InitialStreamWindowSize != nil {
		out.InitialStreamWindowSize = &wrapperspb.UInt32Value{Value: uint32(http2ProtocolOptions.InitialStreamWindowSize.Value())} //nolint:gosec // G115: kubebuilder validation ensures 65535-2147483647 range, safe for uint32
	}
	if http2ProtocolOptions.InitialConnectionWindowSize != nil {
		out.InitialConnectionWindowSize = &wrapperspb.UInt32Value{Value: uint32(http2ProtocolOptions.InitialConnectionWindowSize.Value())} //nolint:gosec // G115: kubebuilder validation ensures 65535-2147483647 range, safe for uint32
	}
	if http2ProtocolOptions.OverrideStreamErrorOnInvalidHttpMessage != nil {
		out.OverrideStreamErrorOnInvalidHttpMessage = &wrapperspb.BoolValue{Value: *http2ProtocolOptions.OverrideStreamErrorOnInvalidHttpMessage}
	}
	if http2ProtocolOptions.ConnectionKeepalive != nil {
		keepalive := &envoycorev3.KeepaliveSettings{
			Timeout: durationpb.New(http2ProtocolOptions.ConnectionKeepalive.Timeout.Duration),
		}
		if http2ProtocolOptions.ConnectionKeepalive.Interval != nil {
			keepalive.Interval = durationpb.New(http2ProtocolOptions.ConnectionKeepalive.Interval.Duration)
		}
		if http2ProtocolOptions.ConnectionKeepalive.ConnectionIdleInterval != nil {
			keepalive.ConnectionIdleInterval = durationpb.New(http2ProtocolOptions.ConnectionKeepalive.ConnectionIdleInterval.Duration)
		}
		out.ConnectionKeepalive = keepalive
	}
	return out
}

const (
	httpProtocolOptionsKey = "envoy.extensions.upstreams.http.v3.HttpProtocolOptions"
	dfpClusterType         = "envoy.clusters.dynamic_forward_proxy"
)

// keepDfpAutoSni sets auto_sni and auto_san_validation on a dynamic forward
// proxy cluster that has typed HTTP protocol options, keeping any override
// header from tls.autoSni. Envoy defaults both to true for such a cluster only
// when it has no typed HTTP protocol options, and rejects the cluster unless
// both are true, so without this any HTTP protocol option set by this policy
// would make Envoy reject the cluster.
func keepDfpAutoSni(backend ir.BackendObjectIR, out *envoyclusterv3.Cluster) {
	if out.GetClusterType().GetName() != dfpClusterType {
		return
	}
	if _, ok := out.GetTypedExtensionProtocolOptions()[httpProtocolOptionsKey]; !ok {
		return
	}
	if err := translatorutils.MutateHttpOptions(out, func(opts *envoy_upstreams_v3.HttpProtocolOptions) {
		if opts.GetUpstreamHttpProtocolOptions() == nil {
			opts.UpstreamHttpProtocolOptions = &envoycorev3.UpstreamHttpProtocolOptions{}
		}
		opts.UpstreamHttpProtocolOptions.AutoSni = true
		opts.UpstreamHttpProtocolOptions.AutoSanValidation = true
	}); err != nil {
		logger.Error("failed to keep auto sni on dynamic forward proxy cluster", "backend", backend.GetName(), "error", err)
	}
}

func applyCommonHttpProtocolOptions(commonHttpProtocolOptions *envoycorev3.HttpProtocolOptions, _ ir.BackendObjectIR, out *envoyclusterv3.Cluster) {
	if commonHttpProtocolOptions == nil {
		return
	}

	if err := translatorutils.MutateHttpOptions(out, func(opts *envoy_upstreams_v3.HttpProtocolOptions) {
		opts.CommonHttpProtocolOptions = commonHttpProtocolOptions
		if opts.GetUpstreamProtocolOptions() == nil {
			// Envoy requires UpstreamProtocolOptions if CommonHttpProtocolOptions is set.
			opts.UpstreamProtocolOptions = &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig_{
				ExplicitHttpConfig: &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig{
					ProtocolConfig: &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig_HttpProtocolOptions{},
				},
			}
		}
	}); err != nil {
		logger.Error("failed to apply common http protocol options", "error", err)
	}
}

// applyUpstreamHttpProtocolOptions sets the upstream HTTP protocol options
// (auto SNI from the request) on the cluster.
func applyUpstreamHttpProtocolOptions(upstreamHttpProtocolOptions *envoycorev3.UpstreamHttpProtocolOptions, backend ir.BackendObjectIR, out *envoyclusterv3.Cluster) {
	if upstreamHttpProtocolOptions == nil {
		return
	}

	if err := translatorutils.MutateHttpOptions(out, func(opts *envoy_upstreams_v3.HttpProtocolOptions) {
		opts.UpstreamHttpProtocolOptions = upstreamHttpProtocolOptions
		if opts.GetUpstreamProtocolOptions() == nil {
			// Envoy requires UpstreamProtocolOptions whenever HttpProtocolOptions is set.
			opts.UpstreamProtocolOptions = &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig_{
				ExplicitHttpConfig: &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig{
					ProtocolConfig: &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig_HttpProtocolOptions{},
				},
			}
		}
	}); err != nil {
		logger.Error("failed to apply upstream http protocol options", "backend", backend.GetName(), "error", err)
	}
}

func applyHttp1ProtocolOptions(http1ProtocolOptions *envoycorev3.Http1ProtocolOptions, backend ir.BackendObjectIR, out *envoyclusterv3.Cluster) {
	if http1ProtocolOptions == nil {
		return
	}

	if backend.AppProtocol == ir.HTTP2AppProtocol {
		logger.Warn("can't apply http1 protocol options to http2 backend", "backend", backend.GetName())
		return
	}

	if err := translatorutils.MutateHttpOptions(out, func(opts *envoy_upstreams_v3.HttpProtocolOptions) {
		opts.UpstreamProtocolOptions = &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig_{
			ExplicitHttpConfig: &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig{
				ProtocolConfig: &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig_HttpProtocolOptions{
					HttpProtocolOptions: http1ProtocolOptions,
				},
			},
		}
	}); err != nil {
		logger.Error("failed to apply http1 protocol options", "backend", backend.GetName(), "error", err)
	}
}

func applyHttp2ProtocolOptions(http2ProtocolOptions *envoycorev3.Http2ProtocolOptions, backend ir.BackendObjectIR, out *envoyclusterv3.Cluster) {
	if http2ProtocolOptions == nil {
		return
	}

	if backend.AppProtocol != ir.HTTP2AppProtocol {
		// A BackendTLSPolicy lets a backend without an app protocol negotiate HTTP/2 via ALPN;
		// the BackendTLSPolicy plugin then applies these options through Http2ProtocolOptions.
		if backend.AppProtocol == ir.DefaultAppProtocol && backendTLSPolicyOwnsTLS(backend) {
			return
		}
		logger.Warn("can't apply http2 protocol options to non-http2 backend", "backend", backend.GetName())
		return
	}

	if err := translatorutils.MutateHttpOptions(out, func(opts *envoy_upstreams_v3.HttpProtocolOptions) {
		opts.UpstreamProtocolOptions = &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig_{
			ExplicitHttpConfig: &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig{
				ProtocolConfig: &envoy_upstreams_v3.HttpProtocolOptions_ExplicitHttpConfig_Http2ProtocolOptions{
					Http2ProtocolOptions: http2ProtocolOptions,
				},
			},
		}
	}); err != nil {
		logger.Error("failed to apply http2 protocol options", "backend", backend.GetName(), "error", err)
	}
}

// Http2ProtocolOptions returns the HTTP/2 protocol options of the BackendConfigPolicies attached to
// backend, or nil when none set them. The BackendTLSPolicy plugin uses them for backends that
// negotiate HTTP/2 via ALPN, since processBackend only applies them to HTTP/2 backends.
// The returned value is shared and must not be modified.
func Http2ProtocolOptions(backend ir.BackendObjectIR) *envoycorev3.Http2ProtocolOptions {
	pols := backend.AttachedPolicies.Policies[wellknown.BackendConfigPolicyGVK.GroupKind()]
	if len(pols) == 0 {
		return nil
	}
	merged := mergePolicies(pols)
	if len(merged.Errors) > 0 {
		return nil
	}
	pol, ok := merged.PolicyIr.(*BackendConfigPolicyIR)
	if !ok || pol == nil {
		return nil
	}
	return pol.http2ProtocolOptions
}
