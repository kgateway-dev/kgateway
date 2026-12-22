package backendconfigpolicy

import (
	"context"
	"fmt"
	"hash"
	"hash/fnv"
	"slices"
	"time"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoyendpointv3 "github.com/envoyproxy/go-control-plane/envoy/config/endpoint/v3"
	envoycommondnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/common/dns/v3"
	envoydnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/dns/v3"
	envoyproxyprotocolv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/proxy_protocol/v3"
	envoyrawbufferv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/raw_buffer/v3"
	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	envoywellknown "github.com/envoyproxy/go-control-plane/pkg/wellknown"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"istio.io/istio/pkg/kube/kclient"
	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/endpoints"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/pluginutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/logging"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	pluginsdkutils "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/cmputils"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
)

const (
	PreserveCasePlugin = "envoy.http.stateful_header_formatters.preserve_case"
)

type BackendConfigPolicyIR struct {
	ct                            time.Time
	connectTimeout                *durationpb.Duration
	perConnectionBufferLimitBytes *uint32
	tcpKeepalive                  *envoycorev3.TcpKeepalive
	commonHttpProtocolOptions     *envoycorev3.HttpProtocolOptions
	http1ProtocolOptions          *envoycorev3.Http1ProtocolOptions
	http2ProtocolOptions          *envoycorev3.Http2ProtocolOptions
	tlsConfig                     *envoytlsv3.UpstreamTlsContext
	loadBalancerConfig            *LoadBalancerConfigIR
	healthCheck                   *envoycorev3.HealthCheck
	outlierDetection              *envoyclusterv3.OutlierDetection
	circuitBreakers               *envoyclusterv3.CircuitBreakers
	dnsRefreshRate                *durationpb.Duration
	dnsJitter                     *durationpb.Duration
	respectDnsTtl                 *bool
	dnsLookupFamily               *envoycommondnsv3.DnsLookupFamily
	upstreamProxyProtocol         *envoycorev3.ProxyProtocolConfig
	tunnel                        *tunnelIR
	sessionPersistence            *sessionPersistenceIR
}

var logger = logging.New("plugin/backendconfigpolicy")

var _ ir.PolicyIR = &BackendConfigPolicyIR{}

func (d *BackendConfigPolicyIR) CreationTime() time.Time {
	return d.ct
}

func (d *BackendConfigPolicyIR) Equals(other any) bool {
	d2, ok := other.(*BackendConfigPolicyIR)
	if !ok {
		return false
	}

	if !d.ct.Equal(d2.ct) {
		return false
	}

	if !proto.Equal(d.connectTimeout, d2.connectTimeout) {
		return false
	}

	if !cmputils.PointerValsEqual(d.perConnectionBufferLimitBytes, d2.perConnectionBufferLimitBytes) {
		return false
	}

	if !proto.Equal(d.tcpKeepalive, d2.tcpKeepalive) {
		return false
	}

	if !proto.Equal(d.commonHttpProtocolOptions, d2.commonHttpProtocolOptions) {
		return false
	}

	if !proto.Equal(d.http1ProtocolOptions, d2.http1ProtocolOptions) {
		return false
	}

	if !proto.Equal(d.http2ProtocolOptions, d2.http2ProtocolOptions) {
		return false
	}

	if !proto.Equal(d.tlsConfig, d2.tlsConfig) {
		return false
	}

	if !cmputils.CompareWithNils(d.loadBalancerConfig, d2.loadBalancerConfig, func(a, b *LoadBalancerConfigIR) bool {
		return a.Equals(b)
	}) {
		return false
	}

	if !proto.Equal(d.healthCheck, d2.healthCheck) {
		return false
	}

	if !proto.Equal(d.outlierDetection, d2.outlierDetection) {
		return false
	}

	if !proto.Equal(d.circuitBreakers, d2.circuitBreakers) {
		return false
	}

	if !proto.Equal(d.dnsRefreshRate, d2.dnsRefreshRate) {
		return false
	}

	if !proto.Equal(d.dnsJitter, d2.dnsJitter) {
		return false
	}
	if !cmputils.PointerValsEqual(d.respectDnsTtl, d2.respectDnsTtl) {
		return false
	}
	if !cmputils.PointerValsEqual(d.dnsLookupFamily, d2.dnsLookupFamily) {
		return false
	}
	if !proto.Equal(d.upstreamProxyProtocol, d2.upstreamProxyProtocol) {
		return false
	}
	if !d.tunnel.Equals(d2.tunnel) {
		return false
	}
	if !d.sessionPersistence.Equals(d2.sessionPersistence) {
		return false
	}
	return true
}

func (d *BackendConfigPolicyIR) PolicyHash() uint64 {
	if d == nil {
		return 0
	}
	h := fnv.New64a()
	utils.HashUint64(h, uint64(d.ct.UnixNano()))
	hashOptionalProto(h, d.connectTimeout != nil, d.connectTimeout)
	hashOptionalUint32(h, d.perConnectionBufferLimitBytes)
	hashOptionalProto(h, d.tcpKeepalive != nil, d.tcpKeepalive)
	hashOptionalProto(h, d.commonHttpProtocolOptions != nil, d.commonHttpProtocolOptions)
	hashOptionalProto(h, d.http1ProtocolOptions != nil, d.http1ProtocolOptions)
	hashOptionalProto(h, d.http2ProtocolOptions != nil, d.http2ProtocolOptions)
	hashOptionalProto(h, d.tlsConfig != nil, d.tlsConfig)
	if d.loadBalancerConfig != nil {
		h.Write([]byte{1})
		lb := d.loadBalancerConfig
		hashOptionalProto(h, lb.commonLbConfig != nil, lb.commonLbConfig)
		hashOptionalProto(h, lb.loadBalancingPolicy != nil, lb.loadBalancingPolicy)
		hashBool(h, lb.useHostnameForHashing)
		hashBool(h, lb.hasZoneAware)
		hashOptionalUint32(h, lb.zoneAwareForceMinEndpoints)
	} else {
		h.Write([]byte{0})
	}
	hashOptionalProto(h, d.healthCheck != nil, d.healthCheck)
	hashOptionalProto(h, d.outlierDetection != nil, d.outlierDetection)
	hashOptionalProto(h, d.circuitBreakers != nil, d.circuitBreakers)
	hashOptionalProto(h, d.dnsRefreshRate != nil, d.dnsRefreshRate)
	hashOptionalProto(h, d.dnsJitter != nil, d.dnsJitter)
	hashOptionalBool(h, d.respectDnsTtl)
	if d.dnsLookupFamily != nil {
		h.Write([]byte{1})
		utils.HashUint64(h, uint64(*d.dnsLookupFamily))
	} else {
		h.Write([]byte{0})
	}
	hashOptionalProto(h, d.upstreamProxyProtocol != nil, d.upstreamProxyProtocol)
	if d.tunnel != nil {
		h.Write([]byte{1})
		utils.HashStringField(h, d.tunnel.source.Group)
		utils.HashStringField(h, d.tunnel.source.Kind)
		utils.HashStringField(h, d.tunnel.source.Namespace)
		utils.HashStringField(h, d.tunnel.source.Name)
		hashOptionalStringPointer(h, d.tunnel.proxy.Group)
		hashOptionalStringPointer(h, d.tunnel.proxy.Kind)
		hashOptionalStringPointer(h, d.tunnel.proxy.Namespace)
		utils.HashStringField(h, string(d.tunnel.proxy.Name))
		if d.tunnel.proxy.Port != nil {
			h.Write([]byte{1})
			utils.HashUint64(h, uint64(*d.tunnel.proxy.Port))
		} else {
			h.Write([]byte{0})
		}
		utils.HashUint64(h, uint64(len(d.tunnel.headers)))
		for _, header := range d.tunnel.headers {
			utils.HashStringField(h, string(header.Name))
			utils.HashStringField(h, header.Value)
		}
	} else {
		h.Write([]byte{0})
	}
	if d.sessionPersistence != nil {
		h.Write([]byte{1})
		sp := d.sessionPersistence
		hashOptionalProto(h, sp.perRoute != nil, sp.perRoute)
		hashOptionalProto(h, sp.cookieState != nil, sp.cookieState)
		hashBool(h, sp.absoluteTimeoutIgnored)
	} else {
		h.Write([]byte{0})
	}
	return h.Sum64()
}

func hashOptionalProto(h hash.Hash, present bool, msg proto.Message) {
	if !present {
		h.Write([]byte{0})
		return
	}
	h.Write([]byte{1})
	utils.HashProtoWithHasher(h, msg)
}

func hashBool(h hash.Hash, value bool) {
	if value {
		h.Write([]byte{1})
		return
	}
	h.Write([]byte{0})
}

func hashOptionalBool(h hash.Hash, value *bool) {
	if value == nil {
		h.Write([]byte{0})
		return
	}
	h.Write([]byte{1})
	hashBool(h, *value)
}

func hashOptionalUint32(h hash.Hash, value *uint32) {
	if value == nil {
		h.Write([]byte{0})
		return
	}
	h.Write([]byte{1})
	utils.HashUint64(h, uint64(*value))
}

func hashOptionalStringPointer[T ~string](h hash.Hash, value *T) {
	if value == nil {
		h.Write([]byte{0})
		return
	}
	h.Write([]byte{1})
	utils.HashStringField(h, string(*value))
}

func NewPlugin(ctx context.Context, commoncol *collections.CommonCollections, v validator.Validator) sdk.Plugin {
	cli := kclient.NewFilteredDelayed[*kgateway.BackendConfigPolicy](
		commoncol.Client,
		wellknown.BackendConfigPolicyGVR,
		kclient.Filter{ObjectFilter: commoncol.Client.ObjectFilter()},
	)
	// Expose only redacted policy copies in KRT diagnostics.
	rawOpts := commoncol.KrtOpts
	rawOpts.Debugger = nil
	col := krt.WrapClient(cli, rawOpts.ToOptions("BackendConfigPolicy")...)
	gk := wellknown.BackendConfigPolicyGVK.GroupKind()

	backendConfigPolicyCol := krt.NewCollection(col, func(krtctx krt.HandlerContext, b *kgateway.BackendConfigPolicy) *ir.PolicyWrapper {
		policyIR, errs := translate(commoncol, krtctx, b)
		if err := validateXDS(ctx, policyIR, v, commoncol.Settings.ValidationMode); err != nil {
			errs = append(errs, err)
		}

		pol := &ir.PolicyWrapper{
			ObjectSource: ir.ObjectSource{
				Group:     gk.Group,
				Kind:      gk.Kind,
				Namespace: b.Namespace,
				Name:      b.Name,
			},
			Policy:     redactPolicyCredentials(b),
			PolicyIR:   policyIR,
			TargetRefs: pluginsdkutils.TargetRefsToPolicyRefs(b.Spec.TargetRefs, b.Spec.TargetSelectors),
			Errors:     errs,
		}

		return pol
	})

	endpointPlugin := &backendConfigEndpointPlugin{}

	return sdk.Plugin{
		ContributesPolicies: map[schema.GroupKind]sdk.PolicyPlugin{
			wellknown.BackendConfigPolicyGVK.GroupKind(): {
				Name:                        "BackendConfigPolicy",
				Policies:                    backendConfigPolicyCol,
				NewGatewayTranslationPass:   newGatewayTranslationPass,
				ProcessBackend:              processBackend,
				ProcessBaseClusterResources: newTunnelHook(commoncol),
				PerClientEditEndpoints:      endpointPlugin.processEndpoints,
				// processEndpoints reads only the BackendConfigPolicies attached
				// to the backend, so a backend with none attached can have its
				// inline CLA built once on the shared base.
				PerClientEndpointsMayApply: sdk.AttachedPolicyEndpointsMayApply(wellknown.BackendConfigPolicyGVK.GroupKind()),
				MergePolicies:              mergePolicies,
				RegisterPolicyStatus: pluginutils.RegisterPolicyStatus(
					wellknown.BackendConfigPolicyGVK,
					col,
					cli,
					commoncol.ControllerName,
					func(o *kgateway.BackendConfigPolicy) gwv1.PolicyStatus { return o.Status },
					func(om metav1.ObjectMeta, st gwv1.PolicyStatus) *kgateway.BackendConfigPolicy {
						return &kgateway.BackendConfigPolicy{ObjectMeta: om, Status: st}
					},
				),
			},
		},
	}
}

// sortForMerge sorts policies by precedence weight (desc), creation time
// (asc), ref string. The ref string is the tie-breaker when two policies
// share a creation timestamp.
func sortForMerge(pols []ir.PolicyAtt) []ir.PolicyAtt {
	out := slices.Clone(pols)
	slices.SortStableFunc(out, func(a, b ir.PolicyAtt) int {
		if a.PrecedenceWeight != b.PrecedenceWeight {
			if a.PrecedenceWeight > b.PrecedenceWeight {
				return -1
			}
			return 1
		}
		return ir.ComparePoliciesByCreationTimeAndRef(a, b)
	})
	return out
}

// hasBackendTLSPolicy reports whether the backend has a BackendTLSPolicy
// attached. This is used to determine whether BCP's TLS config should be applied,
// as BTP wins for TLS when both are attached to the same backend.
func hasBackendTLSPolicy(backend ir.BackendObjectIR) bool {
	return len(backend.AttachedPolicies.Policies[wellknown.BackendTLSPolicyGVK.GroupKind()]) > 0
}

func processBackend(_ context.Context, polir ir.PolicyIR, backend ir.BackendObjectIR, out *envoyclusterv3.Cluster) {
	pol := polir.(*BackendConfigPolicyIR)
	if pol.sessionPersistence != nil {
		// Session persistence is applied per route (see ApplyForBackendObjectPolicies). Notes about how it
		// behaves for this backend are logged here; the ones that need attention are also reported in the
		// policy status (see PartiallyValidMessages).
		if note, _ := sessionPersistenceBackendNote(backend); note != "" {
			logger.Debug("sessionPersistence behaves differently for this backend", "backend", backend.ResourceName(), "note", note)
		}
	}
	if pol.connectTimeout != nil {
		out.ConnectTimeout = pol.connectTimeout
	}

	if pol.perConnectionBufferLimitBytes != nil {
		out.PerConnectionBufferLimitBytes = &wrapperspb.UInt32Value{Value: *pol.perConnectionBufferLimitBytes} //nolint:gosec // G115: kubebuilder validation ensures 0 <= value <= 4294967295, safe for uint32
	}

	if pol.tcpKeepalive != nil {
		out.UpstreamConnectionOptions = &envoyclusterv3.UpstreamConnectionOptions{
			TcpKeepalive: pol.tcpKeepalive,
		}
	}

	applyCommonHttpProtocolOptions(pol.commonHttpProtocolOptions, backend, out)
	applyHttp1ProtocolOptions(pol.http1ProtocolOptions, backend, out)
	applyHttp2ProtocolOptions(pol.http2ProtocolOptions, backend, out)

	// BackendTLSPolicy (standard Gateway API) wins for TLS when both are attached
	// to the same backend. BCP's TLS config is only applied if there is no attached BackendTLSPolicy.
	tlsAllowed := pol.tlsConfig != nil && !hasBackendTLSPolicy(backend)
	if tlsAllowed {
		typedConfig, err := utils.MessageToAny(pol.tlsConfig)
		if err != nil {
			logger.Error("failed to convert tls config to any", "error", err)
			return
		}
		out.TransportSocket = &envoycorev3.TransportSocket{
			Name: envoywellknown.TransportSocketTls,
			ConfigType: &envoycorev3.TransportSocket_TypedConfig{
				TypedConfig: typedConfig,
			},
		}
	}

	// Apply upstream proxy protocol after TLS so it can wrap the existing
	// transport socket. ProxyProtocolUpstreamTransport requires a non-nil
	// inner transport socket. If TLS is configured it wraps that, otherwise
	// an explicit raw_buffer is provided.
	if pol.upstreamProxyProtocol != nil {
		applyUpstreamProxyProtocol(pol.upstreamProxyProtocol, out)
	}

	applyLoadBalancerConfig(pol.loadBalancerConfig, out)

	if pol.healthCheck != nil {
		out.HealthChecks = []*envoycorev3.HealthCheck{pol.healthCheck}
		// Backend plugins (e.g. the static backend) stamp each endpoint's
		// health_check_config.hostname with the backend's dial address. Per Envoy
		// semantics that endpoint-level hostname overrides the cluster-level
		// http_health_check host (and gRPC authority). When the BackendConfigPolicy
		// explicitly configures a health check host, honor it by clearing the
		// auto-stamped endpoint hostname so the configured value is used.
		if healthCheckHasExplicitHost(pol.healthCheck) {
			clearEndpointHealthCheckHostnames(out.GetLoadAssignment())
		}
	}

	if pol.outlierDetection != nil {
		out.OutlierDetection = pol.outlierDetection
	}

	if pol.circuitBreakers != nil {
		out.CircuitBreakers = pol.circuitBreakers
	}

	applyDnsClusterConfig(pol, out)
}

// healthCheckHasExplicitHost reports whether the health check configures a
// cluster-level host (HTTP) or authority (gRPC) that the user expects to be
// used for health check requests.
func healthCheckHasExplicitHost(hc *envoycorev3.HealthCheck) bool {
	if http := hc.GetHttpHealthCheck(); http != nil {
		return http.GetHost() != ""
	}
	if grpc := hc.GetGrpcHealthCheck(); grpc != nil {
		return grpc.GetAuthority() != ""
	}
	return false
}

// clearEndpointHealthCheckHostnames removes the per-endpoint
// health_check_config.hostname override so the cluster-level health check host
// takes effect. Envoy treats a non-empty endpoint hostname as an override of
// the cluster-level configuration.
func clearEndpointHealthCheckHostnames(cla *envoyendpointv3.ClusterLoadAssignment) {
	if cla == nil {
		return
	}
	for _, locality := range cla.GetEndpoints() {
		for _, lbEndpoint := range locality.GetLbEndpoints() {
			if cfg := lbEndpoint.GetEndpoint().GetHealthCheckConfig(); cfg != nil {
				cfg.Hostname = ""
			}
		}
	}
}

func translate(
	commoncol *collections.CommonCollections,
	krtctx krt.HandlerContext,
	pol *kgateway.BackendConfigPolicy,
) (*BackendConfigPolicyIR, []error) {
	var errs []error
	ir := BackendConfigPolicyIR{
		ct: pol.CreationTimestamp.Time,
	}
	if pol.Spec.ConnectTimeout != nil {
		ir.connectTimeout = durationpb.New(pol.Spec.ConnectTimeout.Duration)
	}
	if pol.Spec.PerConnectionBufferLimitBytes != nil {
		bufferSize := uint32(*pol.Spec.PerConnectionBufferLimitBytes) //nolint:gosec // G115: kubebuilder validation ensures 0 <= value <= 4294967295, safe for uint32
		ir.perConnectionBufferLimitBytes = &bufferSize
	}

	if pol.Spec.TCPKeepalive != nil {
		ir.tcpKeepalive = TranslateTCPKeepalive(pol.Spec.TCPKeepalive)
	}

	if pol.Spec.CommonHttpProtocolOptions != nil {
		ir.commonHttpProtocolOptions = translateCommonHttpProtocolOptions(pol.Spec.CommonHttpProtocolOptions)
	}

	if pol.Spec.Http1ProtocolOptions != nil {
		http1ProtocolOptions, err := translateHttp1ProtocolOptions(pol.Spec.Http1ProtocolOptions)
		if err != nil {
			errs = append(errs, err)
		}
		ir.http1ProtocolOptions = http1ProtocolOptions
	}

	if pol.Spec.Http2ProtocolOptions != nil {
		ir.http2ProtocolOptions = translateHttp2ProtocolOptions(pol.Spec.Http2ProtocolOptions)
	}

	if pol.Spec.TLS != nil {
		tlsConfig, err := translateTLSConfig(NewDefaultSecretGetter(commoncol.Secrets, krtctx), pol.Spec.TLS, pol.Namespace)
		if err != nil {
			errs = append(errs, err)
		}
		ir.tlsConfig = tlsConfig
	}

	if pol.Spec.LoadBalancer != nil {
		loadBalancerConfig, err := translateLoadBalancerConfig(pol.Spec.LoadBalancer, pol.Name, pol.Namespace)
		if err != nil {
			errs = append(errs, err)
		}
		ir.loadBalancerConfig = loadBalancerConfig
	}

	if pol.Spec.HealthCheck != nil {
		ir.healthCheck = translateHealthCheck(pol.Spec.HealthCheck)
	}

	if pol.Spec.OutlierDetection != nil {
		ir.outlierDetection = translateOutlierDetection(pol.Spec.OutlierDetection)
	}

	if pol.Spec.CircuitBreakers != nil {
		ir.circuitBreakers = translateCircuitBreakers(pol.Spec.CircuitBreakers)
		if err := ir.circuitBreakers.Validate(); err != nil {
			errs = append(errs, err)
		}
	}

	if pol.Spec.DNS != nil {
		if pol.Spec.DNS.RefreshRate != nil {
			ir.dnsRefreshRate = durationpb.New(pol.Spec.DNS.RefreshRate.Duration)
		}
		if pol.Spec.DNS.Jitter != nil {
			ir.dnsJitter = durationpb.New(pol.Spec.DNS.Jitter.Duration)
		}
		ir.respectDnsTtl = pol.Spec.DNS.RespectTTL
		if pol.Spec.DNS.LookupFamily != nil {
			family, err := toDnsLookupFamily(*pol.Spec.DNS.LookupFamily)
			if err != nil {
				errs = append(errs, err)
			} else {
				ir.dnsLookupFamily = &family
			}
		}
	}
	if pol.Spec.UpstreamProxyProtocol != nil {
		ir.upstreamProxyProtocol = translateUpstreamProxyProtocol(pol.Spec.UpstreamProxyProtocol)
	}
	if pol.Spec.Tunnel != nil {
		tunnel, err := translateTunnel(krtctx, commoncol.Secrets, pol.Namespace, pol.Name, pol.Spec.Tunnel)
		if err != nil {
			errs = append(errs, err)
		}
		ir.tunnel = tunnel
	}
	if pol.Spec.SessionPersistence != nil {
		sp, err := translateSessionPersistence(pol.Spec.SessionPersistence)
		if err != nil {
			errs = append(errs, err)
		}
		if sp != nil {
			sp.absoluteTimeoutIgnored = absoluteTimeoutIgnored(pol.Spec.SessionPersistence)
		}
		ir.sessionPersistence = sp
	}
	return &ir, errs
}

// toDnsLookupFamily maps the API enum onto the Envoy one. The API spells the
// families the way the rest of the Kubernetes API does; the KGW_DNS_LOOKUP_FAMILY
// setting spells them the way Envoy does.
func toDnsLookupFamily(family kgateway.DnsLookupFamily) (envoycommondnsv3.DnsLookupFamily, error) {
	switch family {
	case kgateway.DnsLookupFamilyIPv4Preferred:
		return envoycommondnsv3.DnsLookupFamily_V4_PREFERRED, nil
	case kgateway.DnsLookupFamilyIPv4Only:
		return envoycommondnsv3.DnsLookupFamily_V4_ONLY, nil
	case kgateway.DnsLookupFamilyIPv6Only:
		return envoycommondnsv3.DnsLookupFamily_V6_ONLY, nil
	case kgateway.DnsLookupFamilyIPv6Preferred:
		return envoycommondnsv3.DnsLookupFamily_AUTO, nil
	case kgateway.DnsLookupFamilyAll:
		return envoycommondnsv3.DnsLookupFamily_ALL, nil
	default:
		return envoycommondnsv3.DnsLookupFamily_V4_PREFERRED, fmt.Errorf("unknown DNS lookup family %q", family)
	}
}

func applyDnsClusterConfig(pol *BackendConfigPolicyIR, out *envoyclusterv3.Cluster) {
	if pol.dnsRefreshRate == nil && pol.dnsJitter == nil && pol.respectDnsTtl == nil && pol.dnsLookupFamily == nil {
		return
	}

	clusterType := out.GetClusterType()
	if clusterType == nil || clusterType.GetName() != dnsClusterExtensionName || clusterType.GetTypedConfig() == nil {
		return
	}

	dnsCluster := &envoydnsv3.DnsCluster{}
	if err := clusterType.GetTypedConfig().UnmarshalTo(dnsCluster); err != nil {
		logger.Error("failed to unpack dns cluster config", "cluster", out.GetName(), "error", err)
		return
	}

	if pol.dnsRefreshRate != nil {
		dnsCluster.DnsRefreshRate = pol.dnsRefreshRate
	}
	if pol.dnsJitter != nil {
		dnsCluster.DnsJitter = pol.dnsJitter
	}
	if pol.respectDnsTtl != nil {
		dnsCluster.RespectDnsTtl = *pol.respectDnsTtl
	}
	if pol.dnsLookupFamily != nil {
		// Overrides the cluster-wide default that processDnsLookupFamily already
		// stamped on this cluster before the policies ran.
		dnsCluster.DnsLookupFamily = *pol.dnsLookupFamily
	}

	typedConfig, err := utils.MessageToAny(dnsCluster)
	if err != nil {
		logger.Error("failed to pack dns cluster config", "cluster", out.GetName(), "error", err)
		return
	}
	clusterType.TypedConfig = typedConfig
}

func translateUpstreamProxyProtocol(cfg *kgateway.UpstreamProxyProtocol) *envoycorev3.ProxyProtocolConfig {
	ppConfig := &envoycorev3.ProxyProtocolConfig{}
	if cfg.Version != nil {
		switch *cfg.Version {
		case kgateway.ProxyProtocolVersionV2:
			ppConfig.Version = envoycorev3.ProxyProtocolConfig_V2
		default:
			ppConfig.Version = envoycorev3.ProxyProtocolConfig_V1
		}
	}
	return ppConfig
}

func applyUpstreamProxyProtocol(ppConfig *envoycorev3.ProxyProtocolConfig, out *envoyclusterv3.Cluster) {
	// Get the existing transport socket (could be TLS or nil for raw buffer)
	innerTransportSocket := out.TransportSocket
	if innerTransportSocket == nil {
		rawBufferConfig, err := utils.MessageToAny(&envoyrawbufferv3.RawBuffer{})
		if err != nil {
			logger.Error("failed to convert raw buffer config to any", "error", err)
			return
		}
		innerTransportSocket = &envoycorev3.TransportSocket{
			Name: envoywellknown.TransportSocketRawBuffer,
			ConfigType: &envoycorev3.TransportSocket_TypedConfig{
				TypedConfig: rawBufferConfig,
			},
		}
	}

	ppUpstream := &envoyproxyprotocolv3.ProxyProtocolUpstreamTransport{
		Config:          ppConfig,
		TransportSocket: innerTransportSocket,
	}
	typedConfig, err := utils.MessageToAny(ppUpstream)
	if err != nil {
		logger.Error("failed to convert upstream proxy protocol config to any", "error", err)
		return
	}
	out.TransportSocket = &envoycorev3.TransportSocket{
		Name: wellknown.TransportSocketUpstreamProxyProtocol,
		ConfigType: &envoycorev3.TransportSocket_TypedConfig{
			TypedConfig: typedConfig,
		},
	}
}

func TranslateTCPKeepalive(tcpKeepalive *kgateway.TCPKeepalive) *envoycorev3.TcpKeepalive {
	if tcpKeepalive == nil {
		return nil
	}
	out := &envoycorev3.TcpKeepalive{}
	if tcpKeepalive.KeepAliveProbes != nil {
		out.KeepaliveProbes = &wrapperspb.UInt32Value{Value: uint32(*tcpKeepalive.KeepAliveProbes)} //nolint:gosec // G115: kubebuilder validation ensures 0 <= value <= 4294967295, safe for uint32
	}
	if tcpKeepalive.KeepAliveTime != nil {
		out.KeepaliveTime = &wrapperspb.UInt32Value{Value: uint32(tcpKeepalive.KeepAliveTime.Duration.Seconds())}
	}
	if tcpKeepalive.KeepAliveInterval != nil {
		out.KeepaliveInterval = &wrapperspb.UInt32Value{Value: uint32(tcpKeepalive.KeepAliveInterval.Duration.Seconds())}
	}
	return out
}

// backendConfigEndpointPlugin provides per-client endpoint processing for
// zone-aware routing using the backend's already resolved policy attachments.
type backendConfigEndpointPlugin struct{}

// processEndpoints implements sdk.EndpointEditorPlugin for zone-aware routing.
// BackendConfigPolicy takes precedence over Kubernetes Service traffic distribution.
func (p *backendConfigEndpointPlugin) processEndpoints(
	kctx krt.HandlerContext,
	ctx context.Context,
	ucc ir.UniquelyConnectedClient,
	out endpoints.EndpointInputsEditor,
) uint64 {
	pol, bcpIR := selectZoneAwareBackendConfigPolicy(out.PoliciesFor(wellknown.BackendConfigPolicyGVK.GroupKind()))
	if bcpIR == nil {
		return 0
	}
	// BackendConfigPolicy zoneAware settings take precedence over Service trafficDistribution
	// settings for the same backend.
	out.SetTrafficDistribution(wellknown.TrafficDistributionAny)

	hasher := fnv.New64()
	hasher.Write([]byte(pol.RefString()))
	hasher.Write(fmt.Appendf(nil, "%v", pol.Generation()))
	return hasher.Sum64()
}

func selectZoneAwareBackendConfigPolicy(policies []endpoints.PolicyView) (endpoints.PolicyView, *BackendConfigPolicyIR) {
	for _, pol := range policies {
		bcpIR, ok := pol.PolicyIR().(*BackendConfigPolicyIR)
		if !ok || pol.HasErrors() || bcpIR.loadBalancerConfig == nil || !bcpIR.loadBalancerConfig.hasZoneAware {
			continue
		}
		return pol, bcpIR
	}
	return endpoints.PolicyView{}, nil
}
