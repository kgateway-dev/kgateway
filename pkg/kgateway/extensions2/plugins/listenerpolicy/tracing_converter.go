package listenerpolicy

import (
	"errors"
	"fmt"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoytracev3 "github.com/envoyproxy/go-control-plane/envoy/config/trace/v3"
	envoy_hcm "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	resource_detectorsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/tracers/opentelemetry/resource_detectors/v3"
	samplersv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/tracers/opentelemetry/samplers/v3"
	metadatav3 "github.com/envoyproxy/go-control-plane/envoy/type/metadata/v3"
	tracingv3 "github.com/envoyproxy/go-control-plane/envoy/type/tracing/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"istio.io/istio/pkg/kube/krt"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

const (
	otelTracerName                  = "envoy.tracers.opentelemetry"
	environmentResourceDetectorName = "envoy.tracers.opentelemetry.resource_detectors.environment"
	alwaysOnSamplerName             = "envoy.tracers.opentelemetry.samplers.always_on"
)

func convertTracingConfig(
	policy *kgateway.HTTPSettings,
	commoncol *collections.CommonCollections,
	krtctx krt.HandlerContext,
	parentSrc ir.ObjectSource,
) (*envoytracev3.OpenTelemetryConfig, *envoy_hcm.HttpConnectionManager_Tracing, error) {
	config := policy.Tracing
	if config == nil {
		return nil, nil, nil
	}

	otelConfig := config.Provider.OpenTelemetry
	var backendRef gwv1.BackendObjectReference
	switch {
	case otelConfig.GrpcService != nil:
		backendRef = otelConfig.GrpcService.BackendRef.BackendObjectReference
	case otelConfig.HttpService != nil:
		backendRef = otelConfig.HttpService.BackendRef.BackendObjectReference
	default:
		return nil, nil, errors.New("either grpcService or httpService must be configured for OpenTelemetry tracing")
	}

	backend, err := commoncol.BackendIndex.GetBackendFromRef(krtctx, parentSrc, backendRef)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrUnresolvedBackendRef, err)
	}

	return translateTracing(config, backend)
}

func translateTracing(
	config *kgateway.Tracing,
	backend *ir.BackendObjectIR,
) (*envoytracev3.OpenTelemetryConfig, *envoy_hcm.HttpConnectionManager_Tracing, error) {
	if config == nil {
		return nil, nil, nil
	}

	provider, err := convertOTelTracingConfig(config.Provider.OpenTelemetry, backend)
	if err != nil {
		return nil, nil, err
	}

	tracingConfig := &envoy_hcm.HttpConnectionManager_Tracing{}
	if config.ClientSampling != nil {
		tracingConfig.ClientSampling = &typev3.Percent{
			Value: float64(*config.ClientSampling),
		}
	}
	if config.RandomSampling != nil {
		tracingConfig.RandomSampling = &typev3.Percent{
			Value: float64(*config.RandomSampling),
		}
	}
	if config.OverallSampling != nil {
		tracingConfig.OverallSampling = &typev3.Percent{
			Value: float64(*config.OverallSampling),
		}
	}
	if config.Verbose != nil {
		tracingConfig.Verbose = *config.Verbose
	}
	if config.MaxPathTagLength != nil {
		tracingConfig.MaxPathTagLength = &wrapperspb.UInt32Value{
			Value: uint32(*config.MaxPathTagLength), // nolint:gosec // G115: kubebuilder validation ensures safe for uint32
		}
	}
	if len(config.Attributes) != 0 {
		tracingConfig.CustomTags = ConvertCustomAttributesToCustomTags(config.Attributes)
	}
	if config.SpawnUpstreamSpan != nil {
		tracingConfig.SpawnUpstreamSpan = &wrapperspb.BoolValue{
			Value: *config.SpawnUpstreamSpan,
		}
	}
	if config.Operation != nil {
		tracingConfig.Operation = *config.Operation
	}
	if config.UpstreamOperation != nil {
		tracingConfig.UpstreamOperation = *config.UpstreamOperation
	}

	return provider, tracingConfig, nil
}

func convertOTelTracingConfig(
	config *kgateway.OpenTelemetryTracingConfig,
	backend *ir.BackendObjectIR,
) (*envoytracev3.OpenTelemetryConfig, error) {
	if config == nil {
		return nil, nil
	}

	tracingCfg := &envoytracev3.OpenTelemetryConfig{}
	switch {
	case config.GrpcService != nil:
		envoyGrpcService, err := ToEnvoyGrpc(*config.GrpcService, backend)
		if err != nil {
			return nil, err
		}
		tracingCfg.GrpcService = envoyGrpcService
	case config.HttpService != nil:
		envoyHttpService, err := ToEnvoyHttp(*config.HttpService, backend, OTLPHTTPTracesPath)
		if err != nil {
			return nil, err
		}
		tracingCfg.HttpService = envoyHttpService
	default:
		return nil, errors.New("either grpcService or httpService must be configured for OpenTelemetry tracing")
	}

	if config.ServiceName != nil {
		tracingCfg.ServiceName = *config.ServiceName
	}

	envDetectorEnabled := true
	if len(config.ResourceDetectors) != 0 {
		for _, rd := range config.ResourceDetectors {
			if rd.EnvironmentResourceDetector != nil && rd.EnvironmentResourceDetector.Enable != nil {
				envDetectorEnabled = *rd.EnvironmentResourceDetector.Enable
			}
		}
	}
	if envDetectorEnabled {
		detector, _ := utils.MessageToAny(&resource_detectorsv3.EnvironmentResourceDetectorConfig{})
		tracingCfg.ResourceDetectors = []*envoycorev3.TypedExtensionConfig{{
			Name:        environmentResourceDetectorName,
			TypedConfig: detector,
		}}
	}

	if config.Sampler != nil {
		if config.Sampler.AlwaysOn != nil {
			alwaysOnSampler, _ := utils.MessageToAny(&samplersv3.AlwaysOnSamplerConfig{})
			tracingCfg.Sampler = &envoycorev3.TypedExtensionConfig{
				Name:        alwaysOnSamplerName,
				TypedConfig: alwaysOnSampler,
			}
		}
	}

	return tracingCfg, nil
}

func updateTracingConfig(pCtx *ir.HcmContext, tracingProvider *envoytracev3.OpenTelemetryConfig, tracingConfig *envoy_hcm.HttpConnectionManager_Tracing) {
	if tracingProvider == nil || tracingConfig == nil {
		return
	}
	if tracingProvider.ServiceName == "" {
		tracingProvider.ServiceName = GenerateDefaultServiceName(pCtx.Gateway.SourceObject.GetName(), pCtx.Gateway.SourceObject.GetNamespace())
	}

	otelCfg := utils.MustMessageToAny(tracingProvider)

	tracingConfig.Provider = &envoytracev3.Tracing_Http{
		Name: otelTracerName,
		ConfigType: &envoytracev3.Tracing_Http_TypedConfig{
			TypedConfig: otelCfg,
		},
	}
}

// GenerateDefaultServiceName returns the default service name that matches the cluster name
// specified in the envoy bootstrap config
// Ie: `<gateway-name>.<gateway-namespace>`
func GenerateDefaultServiceName(name, namespace string) string {
	return fmt.Sprintf("%s.%s", name, namespace)
}

// ConvertCustomAttributesToCustomTags converts a list of kgateway CustomAttribute
// to a list of Envoy CustomTag protos. This is used by both listener-level and
// route-level tracing configuration.
func ConvertCustomAttributesToCustomTags(attrs []kgateway.CustomAttribute) []*tracingv3.CustomTag {
	if len(attrs) == 0 {
		return nil
	}

	tags := make([]*tracingv3.CustomTag, 0, len(attrs))
	for _, ct := range attrs {
		tag := convertCustomAttributeToCustomTag(ct)
		if tag != nil {
			tags = append(tags, tag)
		}
	}
	return tags
}

func convertCustomAttributeToCustomTag(ct kgateway.CustomAttribute) *tracingv3.CustomTag {
	if ct.Literal != nil {
		return &tracingv3.CustomTag{
			Tag: ct.Name,
			Type: &tracingv3.CustomTag_Literal_{
				Literal: &tracingv3.CustomTag_Literal{
					Value: ct.Literal.Value,
				},
			},
		}
	}

	if ct.Environment != nil {
		tagType := &tracingv3.CustomTag_Environment_{
			Environment: &tracingv3.CustomTag_Environment{
				Name: ct.Environment.Name,
			},
		}
		if ct.Environment.DefaultValue != nil {
			tagType.Environment.DefaultValue = *ct.Environment.DefaultValue
		}

		return &tracingv3.CustomTag{
			Tag:  ct.Name,
			Type: tagType,
		}
	}

	if ct.RequestHeader != nil {
		tagType := &tracingv3.CustomTag_RequestHeader{
			RequestHeader: &tracingv3.CustomTag_Header{
				Name: ct.RequestHeader.Name,
			},
		}
		if ct.RequestHeader.DefaultValue != nil {
			tagType.RequestHeader.DefaultValue = *ct.RequestHeader.DefaultValue
		}

		return &tracingv3.CustomTag{
			Tag:  ct.Name,
			Type: tagType,
		}
	}

	if ct.Metadata != nil {
		tagType := &tracingv3.CustomTag_Metadata_{
			Metadata: &tracingv3.CustomTag_Metadata{
				MetadataKey: &metadatav3.MetadataKey{
					Key: ct.Metadata.MetadataKey.Key,
				},
			},
		}

		if len(ct.Metadata.MetadataKey.Path) != 0 {
			paths := make([]*metadatav3.MetadataKey_PathSegment, len(ct.Metadata.MetadataKey.Path))
			for i, p := range ct.Metadata.MetadataKey.Path {
				paths[i] = &metadatav3.MetadataKey_PathSegment{
					Segment: &metadatav3.MetadataKey_PathSegment_Key{
						Key: p.Key,
					},
				}
			}
			tagType.Metadata.GetMetadataKey().Path = paths
		}

		switch ct.Metadata.Kind {
		case kgateway.MetadataKindRequest:
			tagType.Metadata.Kind = &metadatav3.MetadataKind{
				Kind: &metadatav3.MetadataKind_Request_{
					Request: &metadatav3.MetadataKind_Request{},
				},
			}
		case kgateway.MetadataKindRoute:
			tagType.Metadata.Kind = &metadatav3.MetadataKind{
				Kind: &metadatav3.MetadataKind_Route_{
					Route: &metadatav3.MetadataKind_Route{},
				},
			}
		case kgateway.MetadataKindCluster:
			tagType.Metadata.Kind = &metadatav3.MetadataKind{
				Kind: &metadatav3.MetadataKind_Cluster_{
					Cluster: &metadatav3.MetadataKind_Cluster{},
				},
			}
		case kgateway.MetadataKindHost:
			tagType.Metadata.Kind = &metadatav3.MetadataKind{
				Kind: &metadatav3.MetadataKind_Host_{
					Host: &metadatav3.MetadataKind_Host{},
				},
			}
		}

		if ct.Metadata.DefaultValue != nil {
			tagType.Metadata.DefaultValue = *ct.Metadata.DefaultValue
		}

		return &tracingv3.CustomTag{
			Tag:  ct.Name,
			Type: tagType,
		}
	}

	return nil
}
