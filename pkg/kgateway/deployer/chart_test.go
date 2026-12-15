package deployer

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/schemes"
)

// The CRDs do not restrict the content of these strings, so the chart has to render each of them
// as one YAML scalar. Otherwise a value that ends the scalar can go on with more manifests, which
// the deployer would apply with the permissions of the controller.
func TestChartRendersUserStringsAsScalars(t *testing.T) {
	const value = "x\"\n---\napiVersion: v1\nkind: Secret\nmetadata:\n  name: injected\n---\n"

	type testCase struct {
		name string
		set  func(gw *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig)
	}
	tests := []testCase{
		{"service.clusterIP", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.Service.ClusterIP = new(value)
		}},
		{"service.externalTrafficPolicy", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.Service.ExternalTrafficPolicy = new(value)
		}},
		{"service.loadBalancerClass", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.Service.LoadBalancerClass = new(value)
		}},
		{"gateway address", func(gw *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.Service.Type = new(corev1.ServiceTypeLoadBalancer)
			// anything goes in the zone of an IPv6 address
			gw.Spec.Addresses = []gwv1.GatewaySpecAddress{{Value: "fe80::1%" + value}}
		}},
		{"envoyContainer.bootstrap.logLevel", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.EnvoyContainer.Bootstrap.LogLevel = new(value)
		}},
		{"envoyContainer.bootstrap.componentLogLevels", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.EnvoyContainer.Bootstrap.ComponentLogLevels = map[string]string{"upstream": value}
		}},
		{"envoyContainer.env OTEL_RESOURCE_ATTRIBUTES", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.EnvoyContainer.Env = []corev1.EnvVar{{Name: "OTEL_RESOURCE_ATTRIBUTES", Value: value}}
		}},
		{"sdsContainer.bootstrap.logLevel", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.SdsContainer.Bootstrap.LogLevel = new(value)
		}},
		{"istio.istioProxyContainer.logLevel", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.Istio.IstioProxyContainer.LogLevel = new(value)
		}},
		{"istio.istioProxyContainer.istioDiscoveryAddress", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.Istio.IstioProxyContainer.IstioDiscoveryAddress = new(value)
		}},
		{"istio.istioProxyContainer.istioMetaMeshId", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.Istio.IstioProxyContainer.IstioMetaMeshId = new(value)
		}},
		{"istio.istioProxyContainer.istioMetaClusterId", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.Istio.IstioProxyContainer.IstioMetaClusterId = new(value)
		}},
		{"stats.routePrefixRewrite", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.Stats.RoutePrefixRewrite = new(value)
		}},
		{"stats.statsRoutePrefixRewrite", func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.Stats.StatsRoutePrefixRewrite = new(value)
		}},
	}
	for name, matcher := range map[string]shared.StringMatcher{
		"exact":     {Exact: new(value)},
		"prefix":    {Prefix: new(value)},
		"suffix":    {Suffix: new(value)},
		"contains":  {Contains: new(value)},
		"safeRegex": {SafeRegex: new(value)},
	} {
		tests = append(tests, testCase{"stats.matcher " + name, func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
			kube.Stats.Matcher = &kgateway.StatsMatcher{InclusionList: []shared.StringMatcher{matcher}}
		}})
	}
	for container, image := range map[string]func(kube *kgateway.KubernetesProxyConfig) *kgateway.Image{
		"envoyContainer": func(kube *kgateway.KubernetesProxyConfig) *kgateway.Image { return kube.EnvoyContainer.Image },
		"sdsContainer":   func(kube *kgateway.KubernetesProxyConfig) *kgateway.Image { return kube.SdsContainer.Image },
		"istio.istioProxyContainer": func(kube *kgateway.KubernetesProxyConfig) *kgateway.Image {
			return kube.Istio.IstioProxyContainer.Image
		},
	} {
		for field, set := range map[string]func(image *kgateway.Image){
			"registry":   func(image *kgateway.Image) { image.Registry = new(value) },
			"repository": func(image *kgateway.Image) { image.Repository = new(value) },
			"tag":        func(image *kgateway.Image) { image.Tag = new(value) },
			"digest":     func(image *kgateway.Image) { image.Digest = new(value) },
			"pullPolicy": func(image *kgateway.Image) { image.PullPolicy = new(corev1.PullPolicy(value)) },
		} {
			tests = append(tests, testCase{container + ".image." + field, func(_ *gwv1.Gateway, kube *kgateway.KubernetesProxyConfig) {
				set(image(kube))
			}})
		}
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gwc := defaultGatewayClass()
			gwParams := emptyGatewayParameters()
			gwParams.Spec.Kube = &kgateway.KubernetesProxyConfig{
				EnvoyContainer: &kgateway.EnvoyContainer{Bootstrap: &kgateway.EnvoyBootstrap{}, Image: &kgateway.Image{}},
				SdsContainer:   &kgateway.SdsContainer{Bootstrap: &kgateway.SdsBootstrap{}, Image: &kgateway.Image{}},
				Istio:          &kgateway.IstioIntegration{IstioProxyContainer: &kgateway.IstioContainer{Image: &kgateway.Image{}}},
				Service:        &kgateway.Service{},
				Stats:          &kgateway.StatsConfig{},
			}
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: defaultNamespace,
					UID:       "1235",
				},
				Spec: gwv1.GatewaySpec{
					GatewayClassName: wellknown.DefaultGatewayClassName,
					Listeners: []gwv1.Listener{
						{
							Protocol: gwv1.HTTPProtocolType,
							Port:     80,
							Name:     "http",
						},
					},
				},
			}
			tt.set(gw, gwParams.Spec.Kube)

			ctx := t.Context()
			fakeClient := fake.NewClient(t, gwc, gwParams)
			inputs := defaultInputs(t, gwc, gw)
			inputs.IstioAutoMtlsEnabled = true
			d, err := NewGatewayDeployer(wellknown.DefaultGatewayControllerName, schemes.DefaultScheme(), fakeClient, NewGatewayParameters(fakeClient, inputs))
			require.NoError(t, err)
			fakeClient.RunAndWait(ctx.Done())

			objs, err := d.GetObjsToDeploy(ctx, gw)
			require.NoError(t, err)

			var got []string
			for _, obj := range objs {
				got = append(got, obj.GetObjectKind().GroupVersionKind().Kind+"/"+obj.GetName())
			}
			slices.Sort(got)
			assert.Equal(t, []string{"ConfigMap/foo", "Deployment/foo", "Service/foo", "ServiceAccount/foo"}, got)
		})
	}
}
