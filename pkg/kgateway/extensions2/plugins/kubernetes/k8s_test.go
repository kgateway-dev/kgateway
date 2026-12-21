package kubernetes

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt/krttest"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

func TestServicePortProtocol(t *testing.T) {
	tests := []struct {
		name string
		port corev1.ServicePort
		want string
	}{
		{name: "explicit http", port: corev1.ServicePort{Name: "web", AppProtocol: new("http")}, want: "http"},
		{name: "port named http is not a choice of HTTP/1.1", port: corev1.ServicePort{Name: "http"}, want: ""},
		{name: "port named HTTP is not a choice of HTTP/1.1", port: corev1.ServicePort{Name: "HTTP"}, want: ""},
		{name: "explicit appProtocol wins over the port name", port: corev1.ServicePort{Name: "http", AppProtocol: new("kubernetes.io/h2c")}, want: "kubernetes.io/h2c"},
		{name: "port name is the fallback", port: corev1.ServicePort{Name: "grpc"}, want: "grpc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, servicePortProtocol(tt.port))
		})
	}
}

func TestServiceWithUDPPortBeforeTCPOnSamePortKeepsTCPEndpoints(t *testing.T) {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "storefront",
			Namespace: "shop",
		},
		Spec: corev1.ServiceSpec{
			Ports: []corev1.ServicePort{
				{
					Name:       "quic",
					Port:       443,
					Protocol:   corev1.ProtocolUDP,
					TargetPort: intstr.FromString("quic"),
				},
				{
					Name:       "https",
					Port:       443,
					Protocol:   corev1.ProtocolTCP,
					TargetPort: intstr.FromString("https"),
				},
			},
		},
	}
	udpSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "storefront-udp",
			Namespace: "shop",
			Labels: map[string]string{
				discoveryv1.LabelServiceName: "storefront",
			},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Ports: []discoveryv1.EndpointPort{
			{
				Name:     new("quic"),
				Protocol: new(corev1.ProtocolUDP),
			},
		},
		Endpoints: []discoveryv1.Endpoint{
			{
				Addresses:  []string{"10.244.0.187"},
				Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
			},
		},
	}
	tcpSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "storefront-tcp",
			Namespace: "shop",
			Labels: map[string]string{
				discoveryv1.LabelServiceName: "storefront",
			},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Ports: []discoveryv1.EndpointPort{
			{
				Name:     new("https"),
				Port:     new(int32(80)),
				Protocol: new(corev1.ProtocolTCP),
			},
		},
		Endpoints: []discoveryv1.Endpoint{
			{
				Addresses:  []string{"10.244.0.187"},
				Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
			},
		},
	}

	mock := krttest.NewMock(t, []any{svc, udpSlice, tcpSlice})
	services := krttest.GetMockCollection[*corev1.Service](mock)
	endpointSlices := krttest.GetMockCollection[*discoveryv1.EndpointSlice](mock)
	pods := krttest.GetMockCollection[krtcollections.LocalityPod](mock)

	ctx := t.Context()
	plugin := NewPluginFromCollections(
		ctx,
		krtutil.NewKrtOptions(ctx.Done(), nil),
		pods,
		nil,
		services,
		endpointSlices,
		apisettings.Settings{},
	)
	backendPlugin := plugin.ContributesBackends[wellknown.ServiceGVK.GroupKind()]
	require.True(t, backendPlugin.Backends.WaitUntilSynced(ctx.Done()), "backends did not sync")
	require.True(t, backendPlugin.Endpoints.WaitUntilSynced(ctx.Done()), "endpoints did not sync")

	endpoints := backendPlugin.Endpoints.List()
	require.Len(t, endpoints, 1)
	var ports []uint32
	var addresses []string
	for _, eps := range endpoints[0].LbEps {
		for _, ep := range eps {
			sock := ep.LbEndpoint.GetEndpoint().GetAddress().GetSocketAddress()
			ports = append(ports, sock.GetPortValue())
			addresses = append(addresses, sock.GetAddress())
		}
	}
	require.Equal(t, []uint32{80}, ports, "expected the TCP target port from the https EndpointSlice")
	require.Equal(t, []string{"10.244.0.187"}, addresses)

	backends := backendPlugin.Backends.List()
	require.Len(t, backends, 1)
	assert.Equal(t, "https", backends[0].PortName)
}
