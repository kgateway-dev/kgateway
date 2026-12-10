package backendconfigpolicy

import (
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
)

func translateHealthCheck(hc *kgateway.HealthCheck) *envoycorev3.HealthCheck {
	if hc == nil {
		return nil
	}

	healthCheck := &envoycorev3.HealthCheck{}

	healthCheck.Timeout = durationpb.New(hc.Timeout.Duration)
	healthCheck.Interval = durationpb.New(hc.Interval.Duration)
	if hc.NoTrafficInterval != nil {
		healthCheck.NoTrafficInterval = durationpb.New(hc.NoTrafficInterval.Duration)
	}
	healthCheck.UnhealthyThreshold = &wrapperspb.UInt32Value{Value: uint32(hc.UnhealthyThreshold)} // nolint:gosec // G115: kubebuilder validation ensures 0 <= value <= 4294967295, safe for uint32
	healthCheck.HealthyThreshold = &wrapperspb.UInt32Value{Value: uint32(hc.HealthyThreshold)}     // nolint:gosec // G115: kubebuilder validation ensures 0 <= value <= 4294967295, safe for uint32

	if hc.Http != nil {
		httpHealthCheck := &envoycorev3.HealthCheck_HttpHealthCheck{
			Path: hc.Http.Path,
		}
		if hc.Http.Host != nil {
			httpHealthCheck.Host = *hc.Http.Host
		}
		if hc.Http.Method != nil {
			httpHealthCheck.Method = envoycorev3.RequestMethod(envoycorev3.RequestMethod_value[*hc.Http.Method])
		}
		healthCheck.HealthChecker = &envoycorev3.HealthCheck_HttpHealthCheck_{
			HttpHealthCheck: httpHealthCheck,
		}
	} else if hc.Grpc != nil {
		healthCheck.HealthChecker = &envoycorev3.HealthCheck_GrpcHealthCheck_{
			GrpcHealthCheck: &envoycorev3.HealthCheck_GrpcHealthCheck{},
		}
		if hc.Grpc.ServiceName != nil {
			healthCheck.GetGrpcHealthCheck().ServiceName = *hc.Grpc.ServiceName
		}
		if hc.Grpc.Authority != nil {
			healthCheck.GetGrpcHealthCheck().Authority = *hc.Grpc.Authority
		}
	} else if hc.Tcp != nil {
		tcpHealthCheck := &envoycorev3.HealthCheck_TcpHealthCheck{
			Send: translateHealthCheckPayload(hc.Tcp.Send),
		}
		for i := range hc.Tcp.Receive {
			tcpHealthCheck.Receive = append(tcpHealthCheck.Receive, translateHealthCheckPayload(&hc.Tcp.Receive[i]))
		}
		healthCheck.HealthChecker = &envoycorev3.HealthCheck_TcpHealthCheck_{
			TcpHealthCheck: tcpHealthCheck,
		}
	}

	return healthCheck
}

// translateHealthCheckPayload maps a payload to Envoy's Payload. Note the naming
// mismatch: Envoy's Payload.text is hex-encoded, so our Hex maps to it, while our
// plain Text is sent as raw bytes via Payload.binary.
func translateHealthCheckPayload(p *kgateway.HealthCheckPayload) *envoycorev3.HealthCheck_Payload {
	if p == nil {
		return nil
	}
	switch {
	case p.Text != nil:
		return &envoycorev3.HealthCheck_Payload{
			Payload: &envoycorev3.HealthCheck_Payload_Binary{Binary: []byte(*p.Text)},
		}
	case p.Hex != nil:
		return &envoycorev3.HealthCheck_Payload{
			Payload: &envoycorev3.HealthCheck_Payload_Text{Text: *p.Hex},
		}
	}
	return nil
}
