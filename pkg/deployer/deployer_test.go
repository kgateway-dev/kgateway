package deployer_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"github.com/ghodss/yaml"
	"github.com/onsi/gomega/types"
	jsonpb "google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"istio.io/istio/pkg/config/schema/gvk"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/upstreams/http/v3"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	"github.com/kgateway-dev/kgateway/v2/pkg/deployer"
	deployerinternal "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/deployer"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/listenerpolicy"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/xds"
	// Register every Envoy type, so the rendered bootstrap can be parsed.
	_ "github.com/kgateway-dev/kgateway/v2/pkg/utils/filter_types"
	"github.com/kgateway-dev/kgateway/v2/pkg/version"
	deployertest "github.com/kgateway-dev/kgateway/v2/test/deployer"
	translatortest "github.com/kgateway-dev/kgateway/v2/test/translator"
)

const (
	defaultNamespace = "default"
	envoyDataKey     = "envoy.yaml"
)

var scheme = translatortest.NewScheme(nil)

func unmarshalYaml(data []byte, into proto.Message) error {
	jsn, err := yaml.YAMLToJSON(data)
	if err != nil {
		return err
	}

	var j jsonpb.UnmarshalOptions

	return j.Unmarshal(jsn, into)
}

type clientObjects []client.Object

func (objs *clientObjects) findDeployment(name string) *appsv1.Deployment {
	for _, obj := range *objs {
		if dep, ok := obj.(*appsv1.Deployment); ok {
			if dep.Name == name && dep.Namespace == defaultNamespace {
				return dep
			}
		}
	}
	return nil
}

func (objs *clientObjects) findServiceAccount(name string) *corev1.ServiceAccount {
	for _, obj := range *objs {
		if sa, ok := obj.(*corev1.ServiceAccount); ok {
			if sa.Name == name && sa.Namespace == defaultNamespace {
				return sa
			}
		}
	}
	return nil
}

func (objs *clientObjects) findService(name string) *corev1.Service {
	for _, obj := range *objs {
		if svc, ok := obj.(*corev1.Service); ok {
			if svc.Name == name && svc.Namespace == defaultNamespace {
				return svc
			}
		}
	}
	return nil
}

func (objs *clientObjects) findConfigMap(namespace, name string) *corev1.ConfigMap {
	for _, obj := range *objs {
		if cm, ok := obj.(*corev1.ConfigMap); ok {
			if cm.Name == name && cm.Namespace == namespace {
				return cm
			}
		}
	}
	return nil
}

func (objs *clientObjects) getEnvoyConfig(g Gomega, namespace, name string) *envoybootstrapv3.Bootstrap {
	cm := objs.findConfigMap(namespace, name).Data
	var bootstrapCfg envoybootstrapv3.Bootstrap
	err := unmarshalYaml([]byte(cm[envoyDataKey]), &bootstrapCfg)
	g.ExpectWithOffset(1, err).ToNot(HaveOccurred())
	return &bootstrapCfg
}

// containMapElements produces a matcher that will only match if all provided map elements
// are completely accounted for. The actual value is expected to not be nil or empty since
// there are other, more appropriate matchers for those cases.
func containMapElements[keyT comparable, valT any](m map[keyT]valT) types.GomegaMatcher {
	subMatchers := []types.GomegaMatcher{
		Not(BeNil()),
		Not(BeEmpty()),
	}
	for k, v := range m {
		subMatchers = append(subMatchers, HaveKeyWithValue(k, v))
	}
	return And(subMatchers...)
}

func TestDeployer(t *testing.T) {
	var (
		defaultGatewayClass = func() *gwv1.GatewayClass {
			return &gwv1.GatewayClass{
				ObjectMeta: metav1.ObjectMeta{
					Name: wellknown.DefaultGatewayClassName,
				},
				Spec: gwv1.GatewayClassSpec{
					ControllerName: wellknown.DefaultGatewayControllerName,
				},
			}
		}

		defaultGatewayClassWithParamsRef = func() *gwv1.GatewayClass {
			gwc := defaultGatewayClass()
			gwc.Spec.ParametersRef = &gwv1.ParametersReference{
				Group:     kgateway.GroupName,
				Kind:      gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
				Name:      wellknown.DefaultGatewayParametersName,
				Namespace: new(gwv1.Namespace(defaultNamespace)),
			}
			return gwc
		}

		defaultGateway = func() *gwv1.Gateway {
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: defaultNamespace,
					UID:       "1235",
				},
				Spec: gwv1.GatewaySpec{
					GatewayClassName: wellknown.DefaultGatewayClassName,
					Listeners: []gwv1.Listener{{
						Name: "listener-1",
						Port: 80,
					}},
				},
			}
			gw.SetGroupVersionKind(wellknown.GatewayGVK)
			return gw
		}

		highPortGateway = func() *gwv1.Gateway {
			gw := defaultGateway()
			gw.Spec.Listeners = []gwv1.Listener{{
				Name: "listener-1",
				Port: 8088,
			}}
			return gw
		}

		// Note that this is NOT meant to reflect the actual defaults defined in install/helm/kgateway/templates/gatewayparameters.yaml
		defaultGatewayParams = func() *kgateway.GatewayParameters {
			return &kgateway.GatewayParameters{
				ObjectMeta: metav1.ObjectMeta{
					Name:      wellknown.DefaultGatewayParametersName,
					Namespace: defaultNamespace,
					UID:       "1237",
				},
				Spec: kgateway.GatewayParametersSpec{
					Kube: &kgateway.KubernetesProxyConfig{
						Deployment: &kgateway.ProxyDeployment{
							Replicas: new(int32(2)),
						},
						EnvoyContainer: &kgateway.EnvoyContainer{
							Bootstrap: &kgateway.EnvoyBootstrap{
								LogLevel: new("debug"),
								ComponentLogLevels: map[string]string{
									"router":   "info",
									"listener": "warn",
								},
							},
							Image: &kgateway.Image{
								Registry:   new("scooby"),
								Repository: new("dooby"),
								Tag:        new("doo"),
								PullPolicy: new(corev1.PullAlways),
							},
						},
						PodTemplate: &kgateway.Pod{
							ExtraAnnotations: map[string]string{
								"foo": "bar",
							},
							SecurityContext: &corev1.PodSecurityContext{
								RunAsUser:  new(int64(1)),
								RunAsGroup: new(int64(2)),
							},
						},
						Service: &kgateway.Service{
							Type:      new(corev1.ServiceTypeClusterIP),
							ClusterIP: new("99.99.99.99"),
							ExtraLabels: map[string]string{
								"foo-label": "bar-label",
							},
							ExtraAnnotations: map[string]string{
								"foo": "bar",
							},
							ExternalTrafficPolicy: new(string(corev1.ServiceExternalTrafficPolicyTypeLocal)),
						},
						ServiceAccount: &kgateway.ServiceAccount{
							ExtraLabels: map[string]string{
								"default-label-key": "default-label-val",
							},
							ExtraAnnotations: map[string]string{
								"default-anno-key": "default-anno-val",
							},
						},
						Stats: &kgateway.StatsConfig{
							Enabled:                 new(true),
							RoutePrefixRewrite:      new("/stats/prometheus?usedonly"),
							EnableStatsRoute:        new(true),
							StatsRoutePrefixRewrite: new("/stats"),
						},
					},
				},
			}
		}

		defaultDeploymentName     = defaultGateway().Name
		defaultConfigMapName      = defaultDeploymentName
		defaultServiceName        = defaultDeploymentName
		defaultServiceAccountName = defaultDeploymentName

		selfManagedGatewayParam = func(name string) *kgateway.GatewayParameters {
			return &kgateway.GatewayParameters{
				ObjectMeta: metav1.ObjectMeta{
					Name:      name,
					Namespace: defaultNamespace,
					UID:       "1237",
				},
				Spec: kgateway.GatewayParametersSpec{
					SelfManaged: &kgateway.SelfManagedGateway{},
				},
			}
		}

		envoyOmitDefaultSecurityContextParam = func(name string) *kgateway.GatewayParameters {
			return &kgateway.GatewayParameters{
				ObjectMeta: metav1.ObjectMeta{
					Name:      name,
					Namespace: defaultNamespace,
					UID:       "1237",
				},
				Spec: kgateway.GatewayParametersSpec{
					Kube: &kgateway.KubernetesProxyConfig{
						OmitDefaultSecurityContext: new(true),
						EnvoyContainer: &kgateway.EnvoyContainer{
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: new(int64(333)),
							},
						},
					},
				},
			}
		}
	)

	t.Run("default case", func(t *testing.T) {
		t.Run("should work with empty params", func(t *testing.T) {
			g := NewWithT(t)
			gwc := &gwv1.GatewayClass{
				ObjectMeta: metav1.ObjectMeta{
					Name: wellknown.DefaultGatewayClassName,
				},
				Spec: gwv1.GatewayClassSpec{
					ControllerName: wellknown.DefaultGatewayControllerName,
					ParametersRef: &gwv1.ParametersReference{
						Group:     kgateway.GroupName,
						Kind:      gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
						Name:      wellknown.DefaultGatewayParametersName,
						Namespace: new(gwv1.Namespace(defaultNamespace)),
					},
				},
			}
			gwParams := &kgateway.GatewayParameters{
				ObjectMeta: metav1.ObjectMeta{
					Name:      wellknown.DefaultGatewayParametersName,
					Namespace: defaultNamespace,
					UID:       "1237",
				},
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

			fakeClient := fake.NewClient(t, gwc, gwParams)
			gwp := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
				CommonCollections: deployertest.NewCommonCols(t, gwc, gw),
				Dev:               false,
				ControlPlane: deployer.ControlPlaneInfo{
					XdsHost: "something.cluster.local",
					XdsPort: 1234,
				},
				ImageInfo: &deployer.ImageInfo{
					Registry: "foo",
					Tag:      "bar",
				},
				GatewayClassName: wellknown.DefaultGatewayClassName,
			})
			d, err := deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwp,
			)
			g.Expect(err).NotTo(HaveOccurred())
			fakeClient.RunAndWait(context.Background().Done())

			var objs clientObjects
			objs, err = d.GetObjsToDeploy(context.Background(), gw)
			g.Expect(err).NotTo(HaveOccurred())
			objs = d.SetNamespaceAndOwner(gw, objs)
			g.Expect(objs).To(HaveLen(4))
			g.Expect(objs.findDeployment(gw.Name)).ToNot(BeNil())
			g.Expect(objs.findService(gw.Name)).ToNot(BeNil())
			g.Expect(objs.findConfigMap(defaultNamespace, gw.Name)).ToNot(BeNil())
			g.Expect(objs.findServiceAccount(gw.Name)).ToNot(BeNil())
		})
	})

	t.Run("self managed gateway", func(t *testing.T) {
		var (
			d   *deployer.Deployer
			gwp *kgateway.GatewayParameters
			gwc *gwv1.GatewayClass
		)
		beforeEach := func() {
			gwp = selfManagedGatewayParam("self-managed-gateway-params")
			gwc = &gwv1.GatewayClass{
				ObjectMeta: metav1.ObjectMeta{
					Name: wellknown.DefaultGatewayClassName,
				},
				Spec: gwv1.GatewayClassSpec{
					ControllerName: wellknown.DefaultGatewayControllerName,
					ParametersRef: &gwv1.ParametersReference{
						Group:     kgateway.GroupName,
						Kind:      gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
						Name:      gwp.GetName(),
						Namespace: new(gwv1.Namespace(defaultNamespace)),
					},
				},
			}
		}

		t.Run("deploys nothing", func(t *testing.T) {
			g := NewWithT(t)
			beforeEach()
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: defaultNamespace,
				},
				Spec: gwv1.GatewaySpec{
					GatewayClassName: wellknown.DefaultGatewayClassName,
					Infrastructure: &gwv1.GatewayInfrastructure{
						ParametersRef: &gwv1.LocalParametersReference{
							Group: kgateway.GroupName,
							Kind:  gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
							Name:  gwp.GetName(),
						},
					},
					Listeners: []gwv1.Listener{{
						Name: "listener-1",
						Port: 80,
					}},
				},
			}
			var err error
			fakeClient := fake.NewClient(t, gwc, gwp)
			gwParams := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
				CommonCollections: deployertest.NewCommonCols(t, gwc, gw),
				Dev:               false,
				ControlPlane: deployer.ControlPlaneInfo{
					XdsHost: "something.cluster.local",
					XdsPort: 1234,
				},
				ImageInfo: &deployer.ImageInfo{
					Registry: "foo",
					Tag:      "bar",
				},
				GatewayClassName: wellknown.DefaultGatewayClassName,
			})
			d, err = deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwParams,
			)
			g.Expect(err).NotTo(HaveOccurred())
			fakeClient.RunAndWait(context.Background().Done())

			objs, err := d.GetObjsToDeploy(context.Background(), gw)
			g.Expect(err).NotTo(HaveOccurred())
			objs = d.SetNamespaceAndOwner(gw, objs)
			g.Expect(objs).To(BeEmpty())
		})
	})

	t.Run("envoy", func(t *testing.T) {
		var (
			gwp *kgateway.GatewayParameters
			gwc *gwv1.GatewayClass
		)
		beforeEach := func() {
			gwp = envoyOmitDefaultSecurityContextParam("envoy-params")
			gwc = &gwv1.GatewayClass{
				ObjectMeta: metav1.ObjectMeta{
					Name: wellknown.DefaultGatewayClassName,
				},
				Spec: gwv1.GatewayClassSpec{
					ControllerName: wellknown.DefaultGatewayControllerName,
					ParametersRef: &gwv1.ParametersReference{
						Group:     kgateway.GroupName,
						Kind:      gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
						Name:      gwp.GetName(),
						Namespace: new(gwv1.Namespace(defaultNamespace)),
					},
				},
			}
		}

		t.Run("omits our opinionated securityContexts for envoy when OmitDefaultSecurityContext=true and pod and container securityContexts are provided in GWP", func(t *testing.T) {
			g := NewWithT(t)
			beforeEach()
			gwp.Spec.Kube.OmitDefaultSecurityContext = new(true)
			// also set a PodSecurityContext and ensure it flows to the pod
			uid := int64(*gwp.Spec.Kube.EnvoyContainer.SecurityContext.RunAsUser + 1)
			containerRunAsUser := gwp.Spec.Kube.EnvoyContainer.SecurityContext.RunAsUser
			gid := int64(23456)
			fsGroup := int64(34567)
			gwp.Spec.Kube.PodTemplate = &kgateway.Pod{
				SecurityContext: &corev1.PodSecurityContext{
					RunAsUser:  &uid,
					RunAsGroup: &gid,
					FSGroup:    &fsGroup,
				},
			}
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "envoy-gateway",
					Namespace: defaultNamespace,
				},
				Spec: gwv1.GatewaySpec{
					GatewayClassName: wellknown.DefaultGatewayClassName,
					Infrastructure: &gwv1.GatewayInfrastructure{
						ParametersRef: &gwv1.LocalParametersReference{
							Group: kgateway.GroupName,
							Kind:  gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
							Name:  gwp.GetName(),
						},
					},
					Listeners: []gwv1.Listener{{
						Name: "listener-1",
						Port: 80,
					}},
				},
			}
			fakeClient := fake.NewClient(t, gwc, gwp)
			gwParams := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
				CommonCollections: deployertest.NewCommonCols(t, gwc, gw),
				Dev:               false,
				ControlPlane: deployer.ControlPlaneInfo{
					XdsHost: "something.cluster.local",
					XdsPort: 1234,
				},
				ImageInfo: &deployer.ImageInfo{
					Registry: "foo",
					Tag:      "bar",
				},
				GatewayClassName: wellknown.DefaultGatewayClassName,
			})
			d, err := deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwParams,
			)
			g.Expect(err).NotTo(HaveOccurred())
			fakeClient.RunAndWait(context.Background().Done())

			objsSlice, err := d.GetObjsToDeploy(context.Background(), gw)
			g.Expect(err).NotTo(HaveOccurred())
			objsSlice = d.SetNamespaceAndOwner(gw, objsSlice)

			objs := clientObjects(objsSlice)
			dep := objs.findDeployment(gw.ObjectMeta.Name)
			g.Expect(dep).ToNot(BeNil())
			expectedSecurityContext := dep.Spec.Template.Spec.Containers[0].SecurityContext
			g.Expect(expectedSecurityContext).To(Not(BeNil()))
			g.Expect(expectedSecurityContext.RunAsUser).To(Equal(containerRunAsUser))
			// assert pod-level security context is rendered, including the custom RunAsUser, while other fields preserved
			psc := dep.Spec.Template.Spec.SecurityContext
			g.Expect(psc).ToNot(BeNil())
			g.Expect(*psc.RunAsUser).To(Equal(uid))
			g.Expect(psc.RunAsGroup).ToNot(BeNil())
			g.Expect(psc.FSGroup).ToNot(BeNil())
			g.Expect(*psc.RunAsGroup).To(Equal(gid))
			g.Expect(*psc.FSGroup).To(Equal(fsGroup))
		})

		t.Run("omits PodSecurityContext (corev1.PodSecurityContext) and ContainerSecurityContext (corev1.SecurityContext) for envoy when OmitDefaultSecurityContext=true when neither is provided in GWP", func(t *testing.T) {
			g := NewWithT(t)
			beforeEach()
			gwp.Spec.Kube.OmitDefaultSecurityContext = new(true)
			gwp.Spec.Kube.EnvoyContainer.SecurityContext = nil
			gwp.Spec.Kube.PodTemplate = &kgateway.Pod{}
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "envoy-gateway",
					Namespace: defaultNamespace,
				},
				Spec: gwv1.GatewaySpec{
					GatewayClassName: wellknown.DefaultGatewayClassName,
					Infrastructure: &gwv1.GatewayInfrastructure{
						ParametersRef: &gwv1.LocalParametersReference{
							Group: kgateway.GroupName,
							Kind:  gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
							Name:  gwp.GetName(),
						},
					},
					Listeners: []gwv1.Listener{{
						Name: "listener-1",
						Port: 80,
					}},
				},
			}
			fakeClient := fake.NewClient(t, gwc, gwp)
			gwParams := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
				CommonCollections: deployertest.NewCommonCols(t, gwc, gw),
				Dev:               false,
				ControlPlane: deployer.ControlPlaneInfo{
					XdsHost: "something.cluster.local",
					XdsPort: 1234,
				},
				ImageInfo: &deployer.ImageInfo{
					Registry: "foo",
					Tag:      "bar",
				},
				GatewayClassName: wellknown.DefaultGatewayClassName,
			})
			d, err := deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwParams,
			)
			g.Expect(err).NotTo(HaveOccurred())
			fakeClient.RunAndWait(context.Background().Done())

			objsSlice, err := d.GetObjsToDeploy(context.Background(), gw)
			g.Expect(err).NotTo(HaveOccurred())
			objsSlice = d.SetNamespaceAndOwner(gw, objsSlice)
			objs := clientObjects(objsSlice)
			dep := objs.findDeployment(gw.ObjectMeta.Name)
			g.Expect(dep).ToNot(BeNil())
			g.Expect(dep.Spec.Template.Spec.Containers[0].SecurityContext).To(BeNil())
			psc := dep.Spec.Template.Spec.SecurityContext
			g.Expect(psc).To(BeNil())
		})

		t.Run("renders inclusion stats_matcher in Envoy bootstrap when configured", func(t *testing.T) {
			g := NewWithT(t)
			beforeEach()
			// configure stats matcher with inclusion list
			gwp.Spec.Kube.Stats = &kgateway.StatsConfig{
				Enabled:                 new(true),
				RoutePrefixRewrite:      new("/stats/prometheus?usedonly"),
				EnableStatsRoute:        new(true),
				StatsRoutePrefixRewrite: new("/stats"),
				Matcher: &kgateway.StatsMatcher{
					InclusionList: []shared.StringMatcher{
						{
							Exact: new("cluster.my_service.upstream_cx_total"),
						},
						{
							Prefix: new("http."),
						},
						{
							Suffix: new(".pending"),
						},
						{
							Contains:   new("CLUSTER"),
							IgnoreCase: new(true),
						},
						{
							SafeRegex: new("cluster\\..*\\.upstream_cx.*"),
						},
					},
				},
			}

			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "envoy-gateway",
					Namespace: defaultNamespace,
				},
				Spec: gwv1.GatewaySpec{
					GatewayClassName: wellknown.DefaultGatewayClassName,
					Infrastructure: &gwv1.GatewayInfrastructure{
						ParametersRef: &gwv1.LocalParametersReference{
							Group: kgateway.GroupName,
							Kind:  gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
							Name:  gwp.GetName(),
						},
					},
					Listeners: []gwv1.Listener{{
						Name: "listener-1",
						Port: 80,
					}},
				},
			}
			fakeClient := fake.NewClient(t, gwc, gwp)
			gwParams := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
				CommonCollections: deployertest.NewCommonCols(t, gwc, gw),
				Dev:               false,
				ControlPlane: deployer.ControlPlaneInfo{
					XdsHost: "something.cluster.local",
					XdsPort: 1234,
				},
				ImageInfo: &deployer.ImageInfo{
					Registry: "foo",
					Tag:      "bar",
				},
				GatewayClassName: wellknown.DefaultGatewayClassName,
			})
			d, err := deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwParams,
			)
			g.Expect(err).NotTo(HaveOccurred())
			fakeClient.RunAndWait(context.Background().Done())

			objsSlice, err := d.GetObjsToDeploy(context.Background(), gw)
			g.Expect(err).NotTo(HaveOccurred())
			objsSlice = d.SetNamespaceAndOwner(gw, objsSlice)
			objs := clientObjects(objsSlice)
			bootstrapCfg := objs.getEnvoyConfig(g, defaultNamespace, "envoy-gateway")
			g.Expect(bootstrapCfg.GetStatsConfig()).ToNot(BeNil())
			matcher := bootstrapCfg.GetStatsConfig().GetStatsMatcher()
			g.Expect(matcher).ToNot(BeNil())
			g.Expect(matcher.GetInclusionList()).ToNot(BeNil())
			g.Expect(matcher.GetInclusionList().Patterns).To(HaveLen(5))
			g.Expect(matcher.GetInclusionList().Patterns[0].GetExact()).To(Equal("cluster.my_service.upstream_cx_total"))
			g.Expect(matcher.GetInclusionList().Patterns[1].GetPrefix()).To(Equal("http."))
			g.Expect(matcher.GetInclusionList().Patterns[2].GetSuffix()).To(Equal(".pending"))
			g.Expect(matcher.GetInclusionList().Patterns[3].GetContains()).To(Equal("CLUSTER"))
			g.Expect(matcher.GetInclusionList().Patterns[3].GetIgnoreCase()).To(BeTrue())
			g.Expect(matcher.GetInclusionList().Patterns[4].GetSafeRegex().GetRegex()).To(Equal("cluster\\..*\\.upstream_cx.*"))
		})

		t.Run("renders exclusion stats_matcher in Envoy bootstrap when configured", func(t *testing.T) {
			g := NewWithT(t)
			beforeEach()
			// configure stats matcher with exclusion list
			gwp.Spec.Kube.Stats = &kgateway.StatsConfig{
				Enabled:                 new(true),
				RoutePrefixRewrite:      new("/stats/prometheus?usedonly"),
				EnableStatsRoute:        new(true),
				StatsRoutePrefixRewrite: new("/stats"),
				Matcher: &kgateway.StatsMatcher{
					ExclusionList: []shared.StringMatcher{
						{
							Exact: new("cluster.my_service.upstream_cx_total"),
						},
						{
							Prefix: new("http."),
						},
						{
							Suffix: new(".pending"),
						},
						{
							Contains:   new("CLUSTER"),
							IgnoreCase: new(true),
						},
						{
							SafeRegex: new("cluster\\..*\\.upstream_cx.*"),
						},
					},
				},
			}

			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "envoy-gateway",
					Namespace: defaultNamespace,
				},
				Spec: gwv1.GatewaySpec{
					GatewayClassName: wellknown.DefaultGatewayClassName,
					Infrastructure: &gwv1.GatewayInfrastructure{
						ParametersRef: &gwv1.LocalParametersReference{
							Group: kgateway.GroupName,
							Kind:  gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
							Name:  gwp.GetName(),
						},
					},
					Listeners: []gwv1.Listener{{
						Name: "listener-1",
						Port: 80,
					}},
				},
			}
			fakeClient := fake.NewClient(t, gwc, gwp)
			gwParams := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
				CommonCollections: deployertest.NewCommonCols(t, gwc, gw),
				Dev:               false,
				ControlPlane: deployer.ControlPlaneInfo{
					XdsHost: "something.cluster.local",
					XdsPort: 1234,
				},
				ImageInfo: &deployer.ImageInfo{
					Registry: "foo",
					Tag:      "bar",
				},
				GatewayClassName: wellknown.DefaultGatewayClassName,
			})
			d, err := deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwParams,
			)
			g.Expect(err).NotTo(HaveOccurred())
			fakeClient.RunAndWait(context.Background().Done())

			objsSlice, err := d.GetObjsToDeploy(context.Background(), gw)
			g.Expect(err).NotTo(HaveOccurred())
			objsSlice = d.SetNamespaceAndOwner(gw, objsSlice)
			objs := clientObjects(objsSlice)
			bootstrapCfg := objs.getEnvoyConfig(g, defaultNamespace, "envoy-gateway")
			g.Expect(bootstrapCfg.GetStatsConfig()).ToNot(BeNil())
			matcher := bootstrapCfg.GetStatsConfig().GetStatsMatcher()
			g.Expect(matcher).ToNot(BeNil())
			g.Expect(matcher.GetExclusionList()).ToNot(BeNil())
			g.Expect(matcher.GetExclusionList().Patterns).To(HaveLen(5))
			g.Expect(matcher.GetExclusionList().Patterns[0].GetExact()).To(Equal("cluster.my_service.upstream_cx_total"))
			g.Expect(matcher.GetExclusionList().Patterns[1].GetPrefix()).To(Equal("http."))
			g.Expect(matcher.GetExclusionList().Patterns[2].GetSuffix()).To(Equal(".pending"))
			g.Expect(matcher.GetExclusionList().Patterns[3].GetContains()).To(Equal("CLUSTER"))
			g.Expect(matcher.GetExclusionList().Patterns[3].GetIgnoreCase()).To(BeTrue())
			g.Expect(matcher.GetExclusionList().Patterns[4].GetSafeRegex().GetRegex()).To(Equal("cluster\\..*\\.upstream_cx.*"))
		})
	})

	t.Run("special cases", func(t *testing.T) {
		var gwc *gwv1.GatewayClass
		beforeEach := func() {
			gwc = defaultGatewayClass()
		}

		t.Run("deploys multiple GWs with the same GWP", func(t *testing.T) {
			g := NewWithT(t)
			beforeEach()
			gw1 := &gwv1.Gateway{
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

			gw2 := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "bar",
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

			fakeClient := fake.NewClient(t, gwc, defaultGatewayParams())
			gwParams1 := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
				CommonCollections: deployertest.NewCommonCols(t, gwc, gw1, gw2),
				Dev:               false,
				ControlPlane: deployer.ControlPlaneInfo{
					XdsHost: "something.cluster.local",
					XdsPort: 1234,
				},
				ImageInfo: &deployer.ImageInfo{
					Registry: "foo",
					Tag:      "bar",
				},
				GatewayClassName: wellknown.DefaultGatewayClassName,
			})
			d1, err := deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwParams1,
			)
			g.Expect(err).NotTo(HaveOccurred())

			gwParams2 := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
				CommonCollections: deployertest.NewCommonCols(t, gwc, gw1, gw2),
				Dev:               false,
				ControlPlane: deployer.ControlPlaneInfo{
					XdsHost: "something.cluster.local",
					XdsPort: 1234,
				},
				ImageInfo: &deployer.ImageInfo{
					Registry: "foo",
					Tag:      "bar",
				},
				GatewayClassName: wellknown.DefaultGatewayClassName,
			})
			d2, err := deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwParams2,
			)
			g.Expect(err).NotTo(HaveOccurred())
			fakeClient.RunAndWait(context.Background().Done())

			var objs1, objs2 clientObjects
			objs1, err = d1.GetObjsToDeploy(context.Background(), gw1)
			g.Expect(err).NotTo(HaveOccurred())
			objs1 = d1.SetNamespaceAndOwner(gw1, objs1)
			g.Expect(objs1).NotTo(BeEmpty())
			g.Expect(objs1.findDeployment(gw1.Name)).ToNot(BeNil())
			g.Expect(objs1.findService(gw1.Name)).ToNot(BeNil())
			g.Expect(objs1.findConfigMap(defaultNamespace, gw1.Name)).ToNot(BeNil())
			g.Expect(objs1.findServiceAccount(gw1.Name)).ToNot(BeNil())

			objs2, err = d2.GetObjsToDeploy(context.Background(), gw2)
			g.Expect(err).NotTo(HaveOccurred())
			objs2 = d2.SetNamespaceAndOwner(gw2, objs2)
			g.Expect(objs2).NotTo(BeEmpty())
			g.Expect(objs2.findDeployment(gw2.Name)).ToNot(BeNil())
			g.Expect(objs2.findService(gw2.Name)).ToNot(BeNil())
			g.Expect(objs2.findConfigMap(defaultNamespace, gw2.Name)).ToNot(BeNil())
			g.Expect(objs2.findServiceAccount(gw2.Name)).ToNot(BeNil())

			for _, obj := range objs1 {
				g.Expect(obj.GetName()).To(Equal(gw1.Name))
			}
			for _, obj := range objs2 {
				g.Expect(obj.GetName()).To(Equal(gw2.Name))
			}
		})
	})

	t.Run("Gateway API infrastructure field", func(t *testing.T) {
		t.Run("rejects invalid group in spec.infrastructure.parametersRef", func(t *testing.T) {
			g := NewWithT(t)
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: defaultNamespace,
					UID:       "1235",
				},
				Spec: gwv1.GatewaySpec{
					GatewayClassName: wellknown.DefaultGatewayClassName,
					Infrastructure: &gwv1.GatewayInfrastructure{
						ParametersRef: &gwv1.LocalParametersReference{
							Group: "invalid.group",
							Kind:  gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
							Name:  "test-gwp",
						},
					},
				},
			}

			fakeClient := fake.NewClient(t, defaultGatewayClass())
			gwParams := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
				CommonCollections: deployertest.NewCommonCols(t, defaultGatewayClass(), gw),
				Dev:               false,
				ControlPlane: deployer.ControlPlaneInfo{
					XdsHost: "something.cluster.local",
					XdsPort: 1234,
				},
				ImageInfo: &deployer.ImageInfo{
					Registry: "foo",
					Tag:      "bar",
				},
			})
			d, err := deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwParams,
			)
			g.Expect(err).NotTo(HaveOccurred())
			fakeClient.RunAndWait(context.Background().Done())

			_, err = d.GetObjsToDeploy(context.Background(), gw)
			g.Expect(err).To(MatchError(ContainSubstring("invalid group invalid.group for GatewayParameters")))
		})

		t.Run("rejects invalid kind in spec.infrastructure.parametersRef", func(t *testing.T) {
			g := NewWithT(t)
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: defaultNamespace,
					UID:       "1235",
				},
				Spec: gwv1.GatewaySpec{
					GatewayClassName: wellknown.DefaultGatewayClassName,
					Infrastructure: &gwv1.GatewayInfrastructure{
						ParametersRef: &gwv1.LocalParametersReference{
							Group: kgateway.GroupName,
							Kind:  "InvalidKind",
							Name:  "test-gwp",
						},
					},
				},
			}

			fakeClient := fake.NewClient(t, defaultGatewayClass())
			gwParams := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
				CommonCollections: deployertest.NewCommonCols(t, defaultGatewayClass(), gw),
				Dev:               false,
				ControlPlane: deployer.ControlPlaneInfo{
					XdsHost: "something.cluster.local",
					XdsPort: 1234,
				},
				ImageInfo: &deployer.ImageInfo{
					Registry: "foo",
					Tag:      "bar",
				},
			})
			d, err := deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwParams,
			)
			g.Expect(err).NotTo(HaveOccurred())
			fakeClient.RunAndWait(context.Background().Done())

			_, err = d.GetObjsToDeploy(context.Background(), gw)
			g.Expect(err).To(MatchError(ContainSubstring("invalid kind InvalidKind for GatewayParameters")))
		})
	})

	t.Run("defaulting", func(t *testing.T) {
		var (
			registry string
			tag      string
		)
		defaultingBeforeEach := func() {
			registry = "foo"
			tag = "1.2.3"
		}
		t.Run("a GC is created with an empty spec.parametersRef", func(t *testing.T) {
			var d *deployer.Deployer
			t.Run("should use the default in-memory GWP", func(t *testing.T) {
				g := NewWithT(t)
				defaultingBeforeEach()
				var objs clientObjects
				var err error

				gwc := defaultGatewayClass()
				gw := &gwv1.Gateway{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "foo",
						Namespace: defaultNamespace,
						UID:       "1235",
					},
					Spec: gwv1.GatewaySpec{
						GatewayClassName: wellknown.DefaultGatewayClassName,
						Listeners: []gwv1.Listener{{
							Name: "listener-1",
							Port: 80,
						}},
					},
				}

				fakeClient := fake.NewClient(t, gwc)
				gwParams := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
					CommonCollections: deployertest.NewCommonCols(t, gwc, gw),
					Dev:               false,
					ControlPlane: deployer.ControlPlaneInfo{
						XdsHost: "something.cluster.local",
						XdsPort: 1234,
					},
					ImageInfo: &deployer.ImageInfo{
						Registry: registry,
						Tag:      tag,
					},
				})
				d, err = deployerinternal.NewGatewayDeployer(
					wellknown.DefaultGatewayControllerName,
					scheme,
					fakeClient,
					gwParams,
				)
				g.Expect(err).NotTo(HaveOccurred())
				fakeClient.RunAndWait(context.Background().Done())

				objs, err = d.GetObjsToDeploy(context.Background(), gw)
				g.Expect(err).NotTo(HaveOccurred())
				objs = d.SetNamespaceAndOwner(gw, objs)

				// validating the expected objects are deployed
				g.Expect(objs).NotTo(BeEmpty())
				g.Expect(objs.findDeployment("foo")).NotTo(BeNil())
				g.Expect(objs.findService("foo")).NotTo(BeNil())
				g.Expect(objs.findServiceAccount("foo")).NotTo(BeNil())
				g.Expect(objs.findConfigMap(defaultNamespace, "foo")).NotTo(BeNil())

				// validating the default values are used
				g.Expect(objs.findDeployment("foo").Spec.Template.Spec.Containers[0].Image).To(Equal(fmt.Sprintf("%s/%s:%s", registry, wellknown.EnvoyWrapperImage, tag)))
			})
		})

		t.Run("a Gateway has a GWP attached", func(t *testing.T) {
			var (
				d   *deployer.Deployer
				gwp *kgateway.GatewayParameters
			)
			beforeEach := func() {
				gwp = &kgateway.GatewayParameters{
					ObjectMeta: metav1.ObjectMeta{
						Name:      wellknown.DefaultGatewayParametersName,
						Namespace: defaultNamespace,
						UID:       "1237",
					},
					Spec: kgateway.GatewayParametersSpec{
						Kube: &kgateway.KubernetesProxyConfig{
							EnvoyContainer: &kgateway.EnvoyContainer{
								Image: &kgateway.Image{
									Registry: new("bar"),
									Tag:      new("2.3.4"),
								},
							},
						},
					},
				}
			}
			t.Run("should deploy the resources with the GWP overrides", func(t *testing.T) {
				g := NewWithT(t)
				defaultingBeforeEach()
				beforeEach()
				var objs clientObjects
				var err error

				gw := &gwv1.Gateway{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "foo",
						Namespace: defaultNamespace,
						UID:       "1235",
					},
					Spec: gwv1.GatewaySpec{
						GatewayClassName: wellknown.DefaultGatewayClassName,
						Infrastructure: &gwv1.GatewayInfrastructure{
							ParametersRef: &gwv1.LocalParametersReference{
								Group: kgateway.GroupName,
								Kind:  gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
								Name:  gwp.GetName(),
							},
						},
						Listeners: []gwv1.Listener{{
							Name: "listener-1",
							Port: 80,
						}},
					},
				}
				gwc := defaultGatewayClass()
				fakeClient := fake.NewClient(t, gwc, gwp)
				gwParams := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
					CommonCollections: deployertest.NewCommonCols(t, gwc, gw),
					Dev:               false,
					ControlPlane: deployer.ControlPlaneInfo{
						XdsHost: "something.cluster.local",
						XdsPort: 1234,
					},
					ImageInfo: &deployer.ImageInfo{
						Registry: registry,
						Tag:      tag,
					},
				})
				d, err = deployerinternal.NewGatewayDeployer(
					wellknown.DefaultGatewayControllerName,
					scheme,
					fakeClient,
					gwParams,
				)
				g.Expect(err).NotTo(HaveOccurred())
				fakeClient.RunAndWait(context.Background().Done())

				objs, err = d.GetObjsToDeploy(context.Background(), gw)
				g.Expect(err).NotTo(HaveOccurred())
				objs = d.SetNamespaceAndOwner(gw, objs)

				// validating the expected objects are deployed
				g.Expect(objs).NotTo(BeEmpty())
				g.Expect(objs.findDeployment("foo")).NotTo(BeNil())
				g.Expect(objs.findService("foo")).NotTo(BeNil())
				g.Expect(objs.findServiceAccount("foo")).NotTo(BeNil())
				g.Expect(objs.findConfigMap(defaultNamespace, "foo")).NotTo(BeNil())

				// validating the image overrides the default
				g.Expect(objs.findDeployment("foo").Spec.Template.Spec.Containers[0].Image).To(Equal(fmt.Sprintf("bar/%s:2.3.4", wellknown.EnvoyWrapperImage)))
			})
		})

		t.Run("a Gateway has a minimal GatewayParameters with only overrides", func(t *testing.T) {
			var (
				d   *deployer.Deployer
				gwp *kgateway.GatewayParameters
				gwc *gwv1.GatewayClass
			)
			beforeEach := func() {
				gwp = &kgateway.GatewayParameters{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "minimal-gwp",
						Namespace: defaultNamespace,
					},
					Spec: kgateway.GatewayParametersSpec{
						Kube: &kgateway.KubernetesProxyConfig{
							// Only override a few values, rest should be defaulted
							Service: &kgateway.Service{
								Type: new(corev1.ServiceTypeClusterIP),
							},
							EnvoyContainer: &kgateway.EnvoyContainer{
								Bootstrap: &kgateway.EnvoyBootstrap{
									LogLevel: new("debug"),
								},
							},
						},
					},
				}
				gwc = defaultGatewayClassWithParamsRef()
				gwc.Spec.ParametersRef.Name = gwp.GetName()
			}
			t.Run("should inherit defaults for non-overridden fields", func(t *testing.T) {
				g := NewWithT(t)
				defaultingBeforeEach()
				beforeEach()
				var objs clientObjects
				var err error

				gw := &gwv1.Gateway{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "foo",
						Namespace: defaultNamespace,
						UID:       "1235",
					},
					Spec: gwv1.GatewaySpec{
						GatewayClassName: wellknown.DefaultGatewayClassName,
						Infrastructure: &gwv1.GatewayInfrastructure{
							ParametersRef: &gwv1.LocalParametersReference{
								Group: "gateway.kgateway.dev",
								Kind:  "GatewayParameters",
								Name:  gwp.GetName(),
							},
						},
						Listeners: []gwv1.Listener{{
							Name: "listener-1",
							Port: 80,
						}},
					},
				}
				fakeClient := fake.NewClient(t, gwc, gwp)
				gwParams := deployerinternal.NewGatewayParameters(fakeClient, &deployer.Inputs{
					CommonCollections: deployertest.NewCommonCols(t, gwc, gw),
					Dev:               false,
					ControlPlane: deployer.ControlPlaneInfo{
						XdsHost: "something.cluster.local",
						XdsPort: 1234,
					},
					ImageInfo: &deployer.ImageInfo{
						Registry: registry,
						Tag:      tag,
					},
				})
				d, err = deployerinternal.NewGatewayDeployer(
					wellknown.DefaultGatewayControllerName,
					scheme,
					fakeClient,
					gwParams,
				)
				g.Expect(err).NotTo(HaveOccurred())
				fakeClient.RunAndWait(context.Background().Done())

				objs, err = d.GetObjsToDeploy(context.Background(), gw)
				g.Expect(err).NotTo(HaveOccurred())
				objs = d.SetNamespaceAndOwner(gw, objs)

				// validating the expected objects are deployed
				g.Expect(objs).NotTo(BeEmpty())
				g.Expect(objs).To(HaveLen(4))

				// verifying service type was overridden
				svc := objs.findService(defaultDeploymentName)
				g.Expect(svc).ToNot(BeNil())
				g.Expect(svc.Spec.Type).To(Equal(corev1.ServiceTypeClusterIP))

				// verifying deployment inherited default replicas
				dep := objs.findDeployment(defaultDeploymentName)
				g.Expect(dep).ToNot(BeNil())
				g.Expect(dep.Spec.Replicas).To(BeNil())

				// verifying envoy container log level was overridden
				envoyContainer := dep.Spec.Template.Spec.Containers[0]
				foundLogLevel := false
				for i, arg := range envoyContainer.Args {
					if strings.HasPrefix(arg, "--log-level") {
						g.Expect(envoyContainer.Args[i+1]).To(Equal("debug"))
						foundLogLevel = true
						break
					}
				}
				g.Expect(foundLogLevel).To(BeTrue(), "envoy proxy log level not found")

				bootstrapCfg := objs.getEnvoyConfig(g, defaultNamespace, defaultConfigMapName)
				g.Expect(bootstrapCfg.StaticResources.Listeners).To(HaveLen(2))
				prometheusListener := bootstrapCfg.StaticResources.Listeners[1]
				port := prometheusListener.Address.GetSocketAddress().PortSpecifier.(*envoycorev3.SocketAddress_PortValue)
				g.Expect(port.PortValue).To(Equal(uint32(9091)))

				// verifying image registry and tag were inherited
				g.Expect(envoyContainer.Image).To(Equal(fmt.Sprintf("%s/%s:%s", registry, wellknown.EnvoyWrapperImage, tag)))
			})
		})
	})

	t.Run("Single gwc and gw", func(t *testing.T) {
		type input struct {
			dInputs        *deployer.Inputs
			gw             *gwv1.Gateway
			defaultGwp     *kgateway.GatewayParameters
			overrideGwp    *kgateway.GatewayParameters
			gwc            *gwv1.GatewayClass
			arbitrarySetup func()
		}

		type expectedOutput struct {
			getObjsErr     error
			validationFunc func(g Gomega, objs clientObjects, inp *input)
		}

		var (
			gwpOverrideName = "gateway-params-override"

			defaultGatewayParamsOverride = func() *kgateway.GatewayParameters {
				return &kgateway.GatewayParameters{
					ObjectMeta: metav1.ObjectMeta{
						Name:      gwpOverrideName,
						Namespace: defaultNamespace,
						UID:       "1236",
					},
					Spec: kgateway.GatewayParametersSpec{
						Kube: &kgateway.KubernetesProxyConfig{
							Deployment: &kgateway.ProxyDeployment{
								Replicas: new(int32(3)),
							},
							EnvoyContainer: &kgateway.EnvoyContainer{
								Bootstrap: &kgateway.EnvoyBootstrap{
									LogLevel: new("debug"),
									ComponentLogLevels: map[string]string{
										"router":   "info",
										"listener": "warn",
									},
								},
								Image: &kgateway.Image{
									Registry:   new("foo"),
									Repository: new("bar"),
									Tag:        new("quux"),
									PullPolicy: new(corev1.PullAlways),
								},
							},
							PodTemplate: &kgateway.Pod{
								ExtraAnnotations: map[string]string{
									"override-foo": "override-bar",
								},
								SecurityContext: &corev1.PodSecurityContext{
									RunAsUser:  new(int64(3)),
									RunAsGroup: new(int64(4)),
								},
							},
							Service: &kgateway.Service{
								Type:      new(corev1.ServiceTypeClusterIP),
								ClusterIP: new("99.99.99.99"),
								ExtraLabels: map[string]string{
									"override-foo-label": "override-bar-label",
								},
								ExtraAnnotations: map[string]string{
									"override-foo": "override-bar",
								},
								ExternalTrafficPolicy: new(string(corev1.ServiceExternalTrafficPolicyTypeLocal)),
							},
							ServiceAccount: &kgateway.ServiceAccount{
								ExtraLabels: map[string]string{
									"override-label-key": "override-label-val",
								},
								ExtraAnnotations: map[string]string{
									"override-anno-key": "override-anno-val",
								},
							},
						},
					},
				}
			}

			// this is the result of `defaultGatewayParams` (GatewayClass-level) merged with `defaultGatewayParamsOverride` (Gateway-level)
			mergedGatewayParamsNoLowPorts = func() *kgateway.GatewayParameters {
				return &kgateway.GatewayParameters{
					ObjectMeta: metav1.ObjectMeta{
						Name:      gwpOverrideName,
						Namespace: defaultNamespace,
						UID:       "1236",
					},
					Spec: kgateway.GatewayParametersSpec{
						Kube: &kgateway.KubernetesProxyConfig{
							Deployment: &kgateway.ProxyDeployment{
								Replicas: new(int32(3)),
							},
							EnvoyContainer: &kgateway.EnvoyContainer{
								Bootstrap: &kgateway.EnvoyBootstrap{
									LogLevel: new("debug"),
									ComponentLogLevels: map[string]string{
										"router":   "info",
										"listener": "warn",
									},
								},
								Image: &kgateway.Image{
									Registry:   new("foo"),
									Repository: new("bar"),
									Tag:        new("quux"),
									PullPolicy: new(corev1.PullAlways),
								},
							},
							PodTemplate: &kgateway.Pod{
								ExtraAnnotations: map[string]string{
									"foo":          "bar",
									"override-foo": "override-bar",
								},
								SecurityContext: &corev1.PodSecurityContext{
									RunAsUser:  new(int64(3)),
									RunAsGroup: new(int64(4)),
								},
							},
							Service: &kgateway.Service{
								Type:      new(corev1.ServiceTypeClusterIP),
								ClusterIP: new("99.99.99.99"),
								ExtraLabels: map[string]string{
									"foo-label":          "bar-label",
									"override-foo-label": "override-bar-label",
								},
								ExtraAnnotations: map[string]string{
									"foo":          "bar",
									"override-foo": "override-bar",
								},
								ExternalTrafficPolicy: new(string(corev1.ServiceExternalTrafficPolicyTypeLocal)),
							},
							ServiceAccount: &kgateway.ServiceAccount{
								ExtraLabels: map[string]string{
									"default-label-key":  "default-label-val",
									"override-label-key": "override-label-val",
								},
								ExtraAnnotations: map[string]string{
									"default-anno-key":  "default-anno-val",
									"override-anno-key": "override-anno-val",
								},
							},
						},
					},
				}
			}

			mergedGatewayParams = func() *kgateway.GatewayParameters {
				gwp := mergedGatewayParamsNoLowPorts()
				gwp.Spec.Kube.PodTemplate.SecurityContext.Sysctls = []corev1.Sysctl{
					{
						Name:  "net.ipv4.ip_unprivileged_port_start",
						Value: "0",
					},
				}
				return gwp
			}

			gatewayParamsOverrideWithoutStats = func() *kgateway.GatewayParameters {
				return &kgateway.GatewayParameters{
					ObjectMeta: metav1.ObjectMeta{
						Name:      gwpOverrideName,
						Namespace: defaultNamespace,
						UID:       "1236",
					},
					Spec: kgateway.GatewayParametersSpec{
						Kube: &kgateway.KubernetesProxyConfig{
							Stats: &kgateway.StatsConfig{
								Enabled:          new(false),
								EnableStatsRoute: new(false),
							},
						},
					},
				}
			}
			fullyDefinedGatewayParams = func() *kgateway.GatewayParameters {
				return fullyDefinedGatewayParameters()
			}

			gwParamsNoPodTemplate = func() *kgateway.GatewayParameters {
				params := fullyDefinedGatewayParameters()
				params.Spec.Kube.PodTemplate = nil
				return params
			}

			fullyDefinedGatewayParamsWithUnprivilegedPortStartSysctl = func() *kgateway.GatewayParameters {
				params := fullyDefinedGatewayParameters()
				params.Spec.Kube.PodTemplate.SecurityContext.Sysctls = []corev1.Sysctl{
					{
						Name:  "net.ipv4.ip_unprivileged_port_start",
						Value: "100",
					},
				}
				return params
			}

			fullyDefinedGatewayParamsWithProbes = func() *kgateway.GatewayParameters {
				params := fullyDefinedGatewayParameters()
				params.Spec.Kube.PodTemplate.LivenessProbe = generateLivenessProbe()
				params.Spec.Kube.PodTemplate.ReadinessProbe = generateReadinessProbe()
				params.Spec.Kube.PodTemplate.StartupProbe = generateStartupProbe()
				params.Spec.Kube.PodTemplate.TerminationGracePeriodSeconds = new(int64(5))
				params.Spec.Kube.PodTemplate.GracefulShutdown = &kgateway.GracefulShutdownSpec{
					Enabled:          new(true),
					SleepTimeSeconds: new(int64(7)),
				}
				return params
			}

			fullyDefinedGatewayParamsWithCustomEnv = func() *kgateway.GatewayParameters {
				params := fullyDefinedGatewayParameters()
				params.Spec.Kube.EnvoyContainer.Env = []corev1.EnvVar{
					{
						Name:  "CUSTOM_ENV",
						Value: "abcd",
					},
				}
				return params
			}

			fullyDefinedGatewayParamsWithExtraArgs = func() *kgateway.GatewayParameters {
				params := fullyDefinedGatewayParameters()
				params.Spec.Kube.EnvoyContainer.ExtraArgs = []string{"--base-id", "7", "--cpuset-threads"}
				return params
			}

			withGatewayParams = func(gw *gwv1.Gateway, gwpName string) *gwv1.Gateway {
				gw.Spec.Infrastructure = &gwv1.GatewayInfrastructure{
					ParametersRef: &gwv1.LocalParametersReference{
						Group: kgateway.GroupName,
						Kind:  gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
						Name:  gwpName,
					},
				}
				return gw
			}

			highPortGatewayWithGatewayParams = func(gwpName string) *gwv1.Gateway {
				return withGatewayParams(highPortGateway(), gwpName)
			}

			defaultGatewayWithGatewayParams = func(gwpName string) *gwv1.Gateway {
				return withGatewayParams(defaultGateway(), gwpName)
			}

			defaultImageTag string = "bar"

			defaultDeployerInputs = func() *deployer.Inputs {
				return &deployer.Inputs{
					Dev: false,
					ControlPlane: deployer.ControlPlaneInfo{
						XdsHost: "something.cluster.local", XdsPort: 1234,
					},
					ImageInfo: &deployer.ImageInfo{
						Registry: "foo",
						Tag:      defaultImageTag,
					},
					GatewayClassName: wellknown.DefaultGatewayClassName,
				}
			}

			istioEnabledDeployerInputs = func() *deployer.Inputs {
				inp := defaultDeployerInputs()
				inp.IstioAutoMtlsEnabled = true
				return inp
			}

			defaultInput = func() *input {
				return &input{
					dInputs:    defaultDeployerInputs(),
					defaultGwp: defaultGatewayParams(),
					gw:         defaultGateway(),
					gwc:        defaultGatewayClassWithParamsRef(),
				}
			}

			helpTestImage = func(g Gomega, apiImage *kgateway.Image, container corev1.Container, defaultTagValue string) {
				// defaultGatewayParameters() contains the defaultTagValue,
				// usually a semver tag like '1.22.0'
				actualImageString := container.Image
				actualPullPolicy := container.ImagePullPolicy
				expectedImageRegAndRepo := fmt.Sprintf("%s/%s",
					*apiImage.Registry,
					*apiImage.Repository,
				)

				g.Expect(actualImageString).To(HavePrefix(expectedImageRegAndRepo))
				expectedTagPtr := apiImage.Tag
				expectedDigestValue := ptr.Deref(apiImage.Digest, "")
				expectedTagValue := ptr.Deref(expectedTagPtr, "")
				if expectedTagPtr == nil && expectedDigestValue == "" {
					// deepMergeImage indeed does a deep merge: if no tag was
					// specified and no digest was specified, the default tag
					// is inherited from the parent.
					g.Expect(defaultTagValue).NotTo(BeEmpty())
					expectedTagValue = defaultTagValue
				}
				// When a digest is specified without a tag, the digest erases
				// the inherited default tag — the rendered image is
				// `repo@digest` with no `:tag`.
				expectedTagDelimiter := expectedImageRegAndRepo + ":"
				if expectedTagValue != "" {
					g.Expect(actualImageString).To(ContainSubstring(expectedTagDelimiter + expectedTagValue))
				} else {
					g.Expect(actualImageString).ToNot(ContainSubstring(expectedTagDelimiter))
				}
				if expectedDigestValue != "" {
					g.Expect(actualImageString).To(HaveSuffix("@" + expectedDigestValue))
				}
				g.Expect(actualPullPolicy).To(Equal(*apiImage.PullPolicy))
			}

			validateGatewayParametersPropagation = func(g Gomega, objs clientObjects, gwp *kgateway.GatewayParameters) {
				expectedGwp := gwp.Spec.Kube
				g.Expect(objs).NotTo(BeEmpty())
				// Check we have Deployment, ConfigMap, ServiceAccount, Service
				g.Expect(objs).To(HaveLen(4))
				dep := objs.findDeployment(defaultDeploymentName)
				g.Expect(dep).ToNot(BeNil())
				g.Expect(dep.Spec.Replicas).ToNot(BeNil())
				g.Expect(*dep.Spec.Replicas).To(Equal(int32(*expectedGwp.Deployment.Replicas)))

				g.Expect(dep.Spec.Template.Spec.SecurityContext).To(Equal(expectedGwp.PodTemplate.SecurityContext))

				helpTestImage(g, expectedGwp.EnvoyContainer.Image, dep.Spec.Template.Spec.Containers[0], version.Version)

				g.Expect(dep.Spec.Template.Annotations).To(containMapElements(expectedGwp.PodTemplate.ExtraAnnotations))
				g.Expect(dep.Spec.Template.Annotations).To(HaveKeyWithValue("prometheus.io/scrape", "true"))
				g.Expect(dep.Spec.Template.Spec.SecurityContext.RunAsUser).To(Equal(expectedGwp.PodTemplate.SecurityContext.RunAsUser))
				g.Expect(dep.Spec.Template.Spec.SecurityContext.RunAsGroup).To(Equal(expectedGwp.PodTemplate.SecurityContext.RunAsGroup))

				svc := objs.findService(defaultServiceName)
				g.Expect(svc).ToNot(BeNil())
				g.Expect(svc.GetAnnotations()).ToNot(BeNil())
				g.Expect(svc.GetAnnotations()).To(containMapElements(expectedGwp.Service.ExtraAnnotations))
				g.Expect(svc.GetLabels()).ToNot(BeNil())
				g.Expect(svc.GetLabels()).To(containMapElements(expectedGwp.Service.ExtraLabels))
				g.Expect(svc.Spec.Type).To(Equal(*expectedGwp.Service.Type))
				g.Expect(svc.Spec.ClusterIP).To(Equal(*expectedGwp.Service.ClusterIP))
				g.Expect(svc.Spec.ExternalTrafficPolicy).To(Equal(corev1.ServiceExternalTrafficPolicyTypeLocal))

				sa := objs.findServiceAccount(defaultServiceAccountName)
				g.Expect(sa).ToNot(BeNil())
				g.Expect(sa.GetAnnotations()).ToNot(BeNil())
				g.Expect(sa.GetAnnotations()).To(containMapElements(expectedGwp.ServiceAccount.ExtraAnnotations))
				g.Expect(sa.GetLabels()).ToNot(BeNil())
				g.Expect(sa.GetLabels()).To(containMapElements(expectedGwp.ServiceAccount.ExtraLabels))

				envoyBootstrap := objs.getEnvoyConfig(g, dep.Namespace, defaultConfigMapName)
				expectedClusterName := listenerpolicy.GenerateDefaultServiceName(dep.Name, dep.Namespace)
				g.Expect(envoyBootstrap.GetNode().GetCluster()).To(Equal(expectedClusterName))
				g.Expect(envoyBootstrap.GetClusterManager().GetLocalClusterName()).To(Equal(expectedClusterName))

				logLevelsMap := expectedGwp.EnvoyContainer.Bootstrap.ComponentLogLevels
				levels := []types.GomegaMatcher{}
				for k, v := range logLevelsMap {
					levels = append(levels, ContainSubstring(fmt.Sprintf("%s:%s", k, v)))
				}

				argsMatchers := []any{
					"--log-level",
					*expectedGwp.EnvoyContainer.Bootstrap.LogLevel,
					"--component-log-level",
					And(levels...),
				}

				g.Expect(objs.findDeployment(defaultDeploymentName).Spec.Template.Spec.Containers[0].Args).To(ContainElements(
					argsMatchers...,
				))
			}
		)

		// fullyDefinedValidationWithoutRunAsUser doesn't validate "runAsUser" at the container level
		// The entire PodSecurityContext is validated in this function.
		fullyDefinedValidationWithoutRunAsUser := func(g Gomega, objs clientObjects, inp *input) {
			expectedGwp := inp.defaultGwp.Spec.Kube
			g.Expect(objs).NotTo(BeEmpty())
			// Check we have Deployment, Envoy ConfigMap, ServiceAccount, Service
			g.Expect(objs).To(HaveLen(4))
			dep := objs.findDeployment(defaultDeploymentName)
			g.Expect(dep).ToNot(BeNil())
			g.Expect(dep.Spec.Replicas).ToNot(BeNil())
			g.Expect(*dep.Spec.Replicas).To(Equal(int32(*expectedGwp.Deployment.Replicas)))

			// Calculate expected PodSecurityContext. The deployer conditionall addes the net.ipv4.ip_unprivileged_port_start=0 sysctl
			// to the default parameters if the gateway uses low ports.

			// There are tests that don't set a pod template, so we need to handle that case
			if expectedGwp.PodTemplate == nil {
				expectedGwp.PodTemplate = &kgateway.Pod{
					SecurityContext: &corev1.PodSecurityContext{},
				}
			}

			expectedPodSecurityContext := expectedGwp.PodTemplate.SecurityContext

			gwUsesLowPorts := false
			for _, listener := range inp.gw.Spec.Listeners {
				if listener.Port < 1024 {
					gwUsesLowPorts = true
					break
				}
			}
			if gwUsesLowPorts {
				expectedPodSecurityContext.Sysctls = []corev1.Sysctl{{
					Name:  "net.ipv4.ip_unprivileged_port_start",
					Value: "0",
				}}
			}
			// assert pod level security context
			g.Expect(dep.Spec.Template.Spec.SecurityContext).To(Equal(expectedPodSecurityContext))

			g.Expect(dep.Spec.Template.Annotations).To(containMapElements(expectedGwp.PodTemplate.ExtraAnnotations))

			// assert envoy container
			envoyContainer := dep.Spec.Template.Spec.Containers[0]
			helpTestImage(g, expectedGwp.EnvoyContainer.Image, envoyContainer, version.Version)
			g.Expect(envoyContainer.Resources.Limits.Cpu()).To(Equal(expectedGwp.EnvoyContainer.Resources.Limits.Cpu()))
			g.Expect(envoyContainer.Resources.Requests.Cpu()).To(Equal(expectedGwp.EnvoyContainer.Resources.Requests.Cpu()))

			// assert sds container
			sdsContainer := dep.Spec.Template.Spec.Containers[1]
			defaultSdsVersion := defaultImageTag
			helpTestImage(g, expectedGwp.SdsContainer.Image, sdsContainer, defaultSdsVersion)
			g.Expect(sdsContainer.Resources.Limits.Cpu()).To(Equal(expectedGwp.SdsContainer.Resources.Limits.Cpu()))
			g.Expect(sdsContainer.Resources.Requests.Cpu()).To(Equal(expectedGwp.SdsContainer.Resources.Requests.Cpu()))
			idx := slices.IndexFunc(sdsContainer.Env, func(e corev1.EnvVar) bool {
				return e.Name == "LOG_LEVEL"
			})
			g.Expect(idx).ToNot(Equal(-1))
			g.Expect(sdsContainer.Env[idx].Value).To(Equal(*expectedGwp.SdsContainer.Bootstrap.LogLevel))

			// assert istio container
			istioContainer := dep.Spec.Template.Spec.Containers[2]
			defaultGwp, err := deployer.GetInMemoryGatewayParameters(deployer.InMemoryGatewayParametersConfig{
				ControllerName:             "kgateway.dev/a",
				ClassName:                  "a",
				ImageInfo:                  &deployer.ImageInfo{},
				OmitDefaultSecurityContext: true,
			})
			g.Expect(err).NotTo(HaveOccurred())
			defaultIstioVersion := *defaultGwp.Spec.Kube.Istio.IstioProxyContainer.Image.Tag
			helpTestImage(g, expectedGwp.Istio.IstioProxyContainer.Image, istioContainer, defaultIstioVersion)
			g.Expect(istioContainer.Resources.Limits.Cpu()).To(Equal(expectedGwp.Istio.IstioProxyContainer.Resources.Limits.Cpu()))
			g.Expect(istioContainer.Resources.Requests.Cpu()).To(Equal(expectedGwp.Istio.IstioProxyContainer.Resources.Requests.Cpu()))
			// TODO: assert on istio args (e.g. log level, istio meta fields, etc)

			// assert Service
			svc := objs.findService(defaultServiceName)
			g.Expect(svc).ToNot(BeNil())
			g.Expect(svc.GetAnnotations()).ToNot(BeNil())
			g.Expect(svc.GetAnnotations()).To(containMapElements(expectedGwp.Service.ExtraAnnotations))
			g.Expect(svc.GetLabels()).ToNot(BeNil())
			g.Expect(svc.GetLabels()).To(containMapElements(expectedGwp.Service.ExtraLabels))
			g.Expect(svc.Spec.Type).To(Equal(*expectedGwp.Service.Type))
			g.Expect(svc.Spec.ClusterIP).To(Equal(*expectedGwp.Service.ClusterIP))
			g.Expect(svc.Spec.ExternalTrafficPolicy).To(Equal(corev1.ServiceExternalTrafficPolicyTypeLocal))

			sa := objs.findServiceAccount(defaultServiceAccountName)
			g.Expect(sa).ToNot(BeNil())
			g.Expect(sa.GetAnnotations()).ToNot(BeNil())
			g.Expect(sa.GetAnnotations()).To(containMapElements(expectedGwp.ServiceAccount.ExtraAnnotations))
			g.Expect(sa.GetLabels()).ToNot(BeNil())
			g.Expect(sa.GetLabels()).To(containMapElements(expectedGwp.ServiceAccount.ExtraLabels))

			cm := objs.findConfigMap(defaultNamespace, defaultConfigMapName)
			g.Expect(cm).ToNot(BeNil())

			logLevelsMap := expectedGwp.EnvoyContainer.Bootstrap.ComponentLogLevels
			levels := []types.GomegaMatcher{}
			for k, v := range logLevelsMap {
				levels = append(levels, ContainSubstring(fmt.Sprintf("%s:%s", k, v)))
			}

			argsMatchers := []any{
				"--log-level",
				*expectedGwp.EnvoyContainer.Bootstrap.LogLevel,
				"--component-log-level",
				And(levels...),
			}

			g.Expect(objs.findDeployment(defaultDeploymentName).Spec.Template.Spec.Containers[0].Args).To(ContainElements(
				argsMatchers...,
			))

			deployment := objs.findDeployment(defaultDeploymentName)

			g.Expect(deployment.Spec.Template.Spec.TopologySpreadConstraints).To(Equal(expectedGwp.PodTemplate.TopologySpreadConstraints))
			g.Expect(deployment.Spec.Template.Spec.Tolerations).To(Equal(expectedGwp.PodTemplate.Tolerations))
			g.Expect(deployment.Spec.Template.Spec.Affinity).To(Equal(expectedGwp.PodTemplate.Affinity))
			g.Expect(deployment.Spec.Template.Spec.NodeSelector).To(Equal(expectedGwp.PodTemplate.NodeSelector))
		}

		validateRunAsUser := func(g Gomega, objs clientObjects, inp *input) {
			expectedGwp := inp.defaultGwp.Spec.Kube
			dep := objs.findDeployment(defaultDeploymentName)
			g.Expect(dep.Spec.Template.Spec.SecurityContext.RunAsUser).To(Equal(expectedGwp.PodTemplate.SecurityContext.RunAsUser))

			sdsContainer := dep.Spec.Template.Spec.Containers[1]
			g.Expect(sdsContainer.SecurityContext.RunAsUser).To(Equal(expectedGwp.SdsContainer.SecurityContext.RunAsUser))

			istioContainer := dep.Spec.Template.Spec.Containers[2]
			g.Expect(istioContainer.SecurityContext.RunAsUser).To(Equal(expectedGwp.Istio.IstioProxyContainer.SecurityContext.RunAsUser))
		}

		fullyDefinedValidation := func(g Gomega, objs clientObjects, inp *input) {
			fullyDefinedValidationWithoutRunAsUser(g, objs, inp)
			validateRunAsUser(g, objs, inp)
		}

		fullyDefinedValidationWithProbes := func(g Gomega, objs clientObjects, inp *input) {
			fullyDefinedValidationWithoutRunAsUser(g, objs, inp)

			dep := objs.findDeployment(defaultDeploymentName)
			g.Expect(*dep.Spec.Template.Spec.TerminationGracePeriodSeconds).To(Equal(int64(5)))

			envoyContainer := dep.Spec.Template.Spec.Containers[0]
			g.Expect(envoyContainer.LivenessProbe).To(BeEquivalentTo(generateLivenessProbe()))
			g.Expect(envoyContainer.ReadinessProbe).To(BeEquivalentTo(generateReadinessProbe()))
			g.Expect(envoyContainer.StartupProbe).To(BeEquivalentTo(generateStartupProbe()))
			g.Expect(envoyContainer.Lifecycle.PreStop.Exec.Command).To(BeEquivalentTo([]string{
				"/bin/sh",
				"-c",
				"wget --post-data \"\" -O /dev/null 127.0.0.1:19000/healthcheck/fail; sleep 7",
			}))
		}

		fullyDefinedValidationCustomEnv := func(g Gomega, objs clientObjects, inp *input) {
			fullyDefinedValidationWithoutRunAsUser(g, objs, inp)

			envoyContainer := objs.findDeployment(defaultDeploymentName).Spec.Template.Spec.Containers[0]
			g.Expect(envoyContainer.Env).To(ContainElement(corev1.EnvVar{
				Name:      "CUSTOM_ENV",
				Value:     "abcd",
				ValueFrom: nil,
			}))
		}

		fullyDefinedValidationExtraArgs := func(g Gomega, objs clientObjects, inp *input) {
			fullyDefinedValidationWithoutRunAsUser(g, objs, inp)

			envoyContainer := objs.findDeployment(defaultDeploymentName).Spec.Template.Spec.Containers[0]
			extraArgs := []string{"--base-id", "7", "--cpuset-threads"}
			g.Expect(envoyContainer.Args).To(ContainElements(extraArgs[0], extraArgs[1], extraArgs[2]))
			g.Expect(envoyContainer.Args[len(envoyContainer.Args)-len(extraArgs):]).To(Equal(extraArgs))
		}

		createAndValidateObjs := func(t *testing.T, g Gomega, inp *input, expected *expectedOutput) {
			checkErr := func(err, expectedErr error) (shouldReturn bool) {
				t.Helper()
				if expectedErr != nil {
					g.Expect(err.Error()).To(ContainSubstring(expectedErr.Error()))
					return true
				}
				g.Expect(err).NotTo(HaveOccurred())
				return false
			}

			inputObjs := []client.Object{defaultGateway(), defaultGatewayClass()}
			if inp.gw != nil {
				inputObjs = append(inputObjs, inp.gw)
			}
			if inp.gwc != nil {
				inputObjs = append(inputObjs, inp.gwc)
			}
			if inp.dInputs != nil {
				inp.dInputs.CommonCollections = deployertest.NewCommonCols(t, inputObjs...)
			}

			// run break-glass setup
			if inp.arbitrarySetup != nil {
				inp.arbitrarySetup()
			}

			// Catch nil objs so the fake client doesn't choke
			gwc := inp.gwc
			if gwc == nil {
				gwc = defaultGatewayClassWithParamsRef()
			}

			// default these to empty objects so we can test behavior when one or both
			// resources don't exist
			defaultGwp := inp.defaultGwp
			if defaultGwp == nil {
				defaultGwp = &kgateway.GatewayParameters{}
			}
			overrideGwp := inp.overrideGwp
			if overrideGwp == nil {
				overrideGwp = &kgateway.GatewayParameters{}
			}

			fakeClient := fake.NewClient(t, gwc, defaultGwp, overrideGwp)
			gwParams := deployerinternal.NewGatewayParameters(fakeClient, inp.dInputs)
			d, err := deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwParams,
			)
			g.Expect(err).NotTo(HaveOccurred())
			fakeClient.RunAndWait(context.Background().Done())

			objs, err := d.GetObjsToDeploy(context.Background(), inp.gw)
			if checkErr(err, expected.getObjsErr) {
				return
			}
			objs = d.SetNamespaceAndOwner(inp.gw, objs)

			// handle custom test validation func
			expected.validationFunc(g, objs, inp)
		}

		t.Run("create and validate objs", func(t *testing.T) {
			tests := []struct {
				name     string
				inp      *input
				expected *expectedOutput
			}{
				{"GatewayParameters overrides", &input{
					dInputs:     defaultDeployerInputs(),
					gw:          defaultGatewayWithGatewayParams(gwpOverrideName),
					defaultGwp:  defaultGatewayParams(),
					overrideGwp: defaultGatewayParamsOverride(),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						validateGatewayParametersPropagation(g, objs, mergedGatewayParams())
					},
				}},
				{"high port gateway", &input{
					dInputs:     defaultDeployerInputs(),
					gw:          highPortGatewayWithGatewayParams(gwpOverrideName),
					defaultGwp:  defaultGatewayParams(),
					overrideGwp: defaultGatewayParamsOverride(),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						validateGatewayParametersPropagation(g, objs, mergedGatewayParamsNoLowPorts())
					},
				}},
				{"Fully defined GatewayParameters", &input{
					dInputs:    istioEnabledDeployerInputs(),
					gw:         defaultGateway(),
					defaultGwp: fullyDefinedGatewayParams(),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						fullyDefinedValidation(g, objs, inp)
					},
				}},
				{"Fully defined GatewayParameters with ip_unprivileged_port_start sysctl already defined", &input{
					dInputs:    istioEnabledDeployerInputs(),
					gw:         defaultGateway(),
					defaultGwp: fullyDefinedGatewayParams(),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						fullyDefinedValidation(g, objs, inp)
					},
				}},
				{"Fully defined GatewayParameters with probes", &input{
					dInputs:    istioEnabledDeployerInputs(),
					gw:         defaultGateway(),
					defaultGwp: fullyDefinedGatewayParamsWithProbes(),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						fullyDefinedValidationWithProbes(g, objs, inp)
					},
				}},
				{"Fully defined GatewayParameters with unprivileged port start sysctl", &input{
					dInputs:    istioEnabledDeployerInputs(),
					gw:         defaultGateway(),
					defaultGwp: fullyDefinedGatewayParamsWithUnprivilegedPortStartSysctl(),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						fullyDefinedValidation(g, objs, inp)
					},
				}},
				{"Fully defined GatewayParameters with no pod template", &input{
					dInputs:    istioEnabledDeployerInputs(),
					gw:         defaultGateway(),
					defaultGwp: gwParamsNoPodTemplate(),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						fullyDefinedValidation(g, objs, inp)
					},
				}},
				{"Fully defined GatewayParameters with custom env vars", &input{
					dInputs:    istioEnabledDeployerInputs(),
					gw:         defaultGateway(),
					defaultGwp: fullyDefinedGatewayParamsWithCustomEnv(),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						fullyDefinedValidationCustomEnv(g, objs, inp)
					},
				}},
				{"Fully defined GatewayParameters with extra args", &input{
					dInputs:    istioEnabledDeployerInputs(),
					gw:         defaultGateway(),
					defaultGwp: fullyDefinedGatewayParamsWithExtraArgs(),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						fullyDefinedValidationExtraArgs(g, objs, inp)
					},
				}},
				{"no listeners on gateway", &input{
					dInputs: defaultDeployerInputs(),
					gw: &gwv1.Gateway{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "foo",
							Namespace: defaultNamespace,
							UID:       "1235",
						},
						Spec: gwv1.GatewaySpec{
							GatewayClassName: wellknown.DefaultGatewayClassName,
						},
					},
					defaultGwp: defaultGatewayParams(),
				}, &expectedOutput{
					getObjsErr: deployerinternal.ErrNoValidPorts,
				}},
				{"no port offset", defaultInput(), &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						svc := objs.findService(defaultServiceName)
						g.Expect(svc).NotTo(BeNil())

						port := svc.Spec.Ports[0]
						g.Expect(port.Port).To(Equal(int32(80)))
						g.Expect(port.TargetPort.IntVal).To(Equal(int32(80)))
						g.Expect(port.NodePort).To(Equal(int32(0)))
					},
				}},
				{"static NodePort on NodePort service", &input{
					dInputs:    defaultDeployerInputs(),
					gw:         defaultGatewayWithGatewayParams(gwpOverrideName),
					defaultGwp: defaultGatewayParams(),
					overrideGwp: &kgateway.GatewayParameters{
						ObjectMeta: metav1.ObjectMeta{
							Name:      gwpOverrideName,
							Namespace: defaultNamespace,
						},
						Spec: kgateway.GatewayParametersSpec{
							Kube: &kgateway.KubernetesProxyConfig{
								Service: &kgateway.Service{
									Type: new(corev1.ServiceTypeNodePort),
									Ports: []kgateway.Port{
										{
											Port:     80,
											NodePort: new(int32(30000)),
										},
									},
								},
							},
						},
					},
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						svc := objs.findService(defaultServiceName)
						g.Expect(svc).NotTo(BeNil())

						port := svc.Spec.Ports[0]
						g.Expect(port.Port).To(Equal(int32(80)))
						g.Expect(port.TargetPort.IntVal).To(Equal(int32(80)))
						g.Expect(port.NodePort).To(Equal(int32(30000)))
					},
				}},
				{"static NodePort on LoadBalancer service", &input{
					dInputs:    defaultDeployerInputs(),
					gw:         defaultGatewayWithGatewayParams(gwpOverrideName),
					defaultGwp: defaultGatewayParams(),
					overrideGwp: &kgateway.GatewayParameters{
						ObjectMeta: metav1.ObjectMeta{
							Name:      gwpOverrideName,
							Namespace: defaultNamespace,
						},
						Spec: kgateway.GatewayParametersSpec{
							Kube: &kgateway.KubernetesProxyConfig{
								Service: &kgateway.Service{
									Type: new(corev1.ServiceTypeLoadBalancer),
									Ports: []kgateway.Port{
										{
											Port:     80,
											NodePort: new(int32(30000)),
										},
									},
								},
							},
						},
					},
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						svc := objs.findService(defaultServiceName)
						g.Expect(svc).NotTo(BeNil())

						port := svc.Spec.Ports[0]
						g.Expect(port.Port).To(Equal(int32(80)))
						g.Expect(port.TargetPort.IntVal).To(Equal(int32(80)))
						g.Expect(port.NodePort).To(Equal(int32(30000)))
					},
				}},
				{"duplicate ports", &input{
					dInputs: defaultDeployerInputs(),
					gw: &gwv1.Gateway{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "foo",
							Namespace: defaultNamespace,
							UID:       "1235",
						},
						Spec: gwv1.GatewaySpec{
							GatewayClassName: wellknown.DefaultGatewayClassName,
							Listeners: []gwv1.Listener{
								{
									Name: "listener-1",
									Port: 80,
								},
								{
									Name: "listener-2",
									Port: 80,
								},
							},
						},
					},
					defaultGwp: defaultGatewayParams(),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						svc := objs.findService(defaultServiceName)
						g.Expect(svc).NotTo(BeNil())

						g.Expect(svc.Spec.Ports).To(HaveLen(1))
						port := svc.Spec.Ports[0]
						g.Expect(port.Port).To(Equal(int32(80)))
						g.Expect(port.TargetPort.IntVal).To(Equal(int32(80)))
					},
				}},
				{"object owner refs are set", defaultInput(), &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						g.Expect(objs).NotTo(BeEmpty())

						gw := defaultGateway()

						for _, obj := range objs {
							ownerRefs := obj.GetOwnerReferences()
							g.Expect(ownerRefs).To(HaveLen(1))
							g.Expect(ownerRefs[0].Name).To(Equal(gw.Name))
							g.Expect(ownerRefs[0].UID).To(Equal(gw.UID))
							g.Expect(ownerRefs[0].Kind).To(Equal(gw.Kind))
							g.Expect(ownerRefs[0].APIVersion).To(Equal(gw.APIVersion))
							g.Expect(*ownerRefs[0].Controller).To(BeTrue())
						}
					},
				}},
				{"envoy yaml is valid", defaultInput(), &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						gw := defaultGateway()
						g.Expect(objs).NotTo(BeEmpty())

						cm := objs.findConfigMap(defaultNamespace, defaultConfigMapName)
						g.Expect(cm).NotTo(BeNil())

						envoyYaml := cm.Data[envoyDataKey]
						g.Expect(envoyYaml).NotTo(BeEmpty())

						// make sure it's valid yaml
						var envoyConfig map[string]any
						err := yaml.Unmarshal([]byte(envoyYaml), &envoyConfig)
						g.Expect(err).NotTo(HaveOccurred(), "envoy config is not valid yaml: %s", envoyYaml)

						// make sure the envoy node metadata looks right
						node := envoyConfig["node"].(map[string]any)
						g.Expect(node).To(HaveKeyWithValue("metadata", map[string]any{
							xds.RoleKey: fmt.Sprintf("%s~%s~%s", wellknown.GatewayApiProxyValue, gw.Namespace, gw.Name),
						}))

						// make sure the stats listener is enabled
						staticResources := envoyConfig["static_resources"].(map[string]any)
						listeners := staticResources["listeners"].([]any)
						var prometheusListener map[string]any
						for _, lis := range listeners {
							lis := lis.(map[string]any)
							lisName := lis["name"]
							if lisName == "prometheus_listener" {
								prometheusListener = lis
								break
							}
						}
						g.Expect(prometheusListener).NotTo(BeNil())
					},
				}},
				{"envoy yaml is valid with stats disabled", &input{
					dInputs:     defaultDeployerInputs(),
					gw:          defaultGatewayWithGatewayParams(gwpOverrideName),
					defaultGwp:  defaultGatewayParams(),
					overrideGwp: gatewayParamsOverrideWithoutStats(),
					gwc:         defaultGatewayClassWithParamsRef(),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						gw := defaultGatewayWithGatewayParams(gwpOverrideName)
						g.Expect(objs).NotTo(BeEmpty())

						cm := objs.findConfigMap(defaultNamespace, defaultConfigMapName)
						g.Expect(cm).NotTo(BeNil())

						envoyYaml := cm.Data[envoyDataKey]
						g.Expect(envoyYaml).NotTo(BeEmpty())

						// make sure it's valid yaml
						var envoyConfig map[string]any
						err := yaml.Unmarshal([]byte(envoyYaml), &envoyConfig)
						g.Expect(err).NotTo(HaveOccurred(), "envoy config is not valid yaml: %s", envoyYaml)

						// make sure the envoy node metadata looks right
						node := envoyConfig["node"].(map[string]any)
						g.Expect(node).To(HaveKeyWithValue("metadata", map[string]any{
							xds.RoleKey: fmt.Sprintf("%s~%s~%s", wellknown.GatewayApiProxyValue, gw.Namespace, gw.Name),
						}))

						// make sure the stats listener is enabled
						staticResources := envoyConfig["static_resources"].(map[string]any)
						listeners := staticResources["listeners"].([]any)
						var prometheusListener map[string]any
						for _, lis := range listeners {
							lis := lis.(map[string]any)
							lisName := lis["name"]
							if lisName == "prometheus_listener" {
								prometheusListener = lis
								break
							}
						}
						g.Expect(prometheusListener).To(BeNil())
					},
				}},
				{"failed to get GatewayParameters", &input{
					dInputs:    defaultDeployerInputs(),
					gw:         defaultGatewayWithGatewayParams("bad-gwp"),
					defaultGwp: defaultGatewayParams(),
				}, &expectedOutput{
					getObjsErr: deployer.GatewayParametersError,
				}},
				{"No GatewayParameters override but default is self-managed; should not deploy gateway", &input{
					dInputs:    defaultDeployerInputs(),
					gw:         defaultGateway(),
					defaultGwp: selfManagedGatewayParam(wellknown.DefaultGatewayParametersName),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						g.Expect(objs).To(BeEmpty())
					},
				}},
				{"Self-managed GatewayParameters override; should not deploy gateway", &input{
					dInputs:     defaultDeployerInputs(),
					gw:          defaultGatewayWithGatewayParams("self-managed"),
					defaultGwp:  defaultGatewayParams(),
					overrideGwp: selfManagedGatewayParam("self-managed"),
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						g.Expect(objs).To(BeEmpty())
					},
				}},
				{"Replicas is not set (default)", &input{
					dInputs: defaultDeployerInputs(),
					gw:      defaultGateway(),
					defaultGwp: &kgateway.GatewayParameters{
						ObjectMeta: metav1.ObjectMeta{
							Name:      wellknown.DefaultGatewayParametersName,
							Namespace: defaultNamespace,
							UID:       "1237",
						},
						Spec: kgateway.GatewayParametersSpec{
							Kube: &kgateway.KubernetesProxyConfig{
								Deployment: &kgateway.ProxyDeployment{},
							},
						},
					},
					overrideGwp: &kgateway.GatewayParameters{},
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						deployment := objs.findDeployment(defaultServiceName)
						g.Expect(deployment).NotTo(BeNil())
						g.Expect(deployment.Spec.Replicas).To(BeNil())
					},
				}},
				{"have replicas set", &input{
					dInputs: defaultDeployerInputs(),
					gw:      defaultGateway(),
					defaultGwp: &kgateway.GatewayParameters{
						ObjectMeta: metav1.ObjectMeta{
							Name:      wellknown.DefaultGatewayParametersName,
							Namespace: defaultNamespace,
							UID:       "1237",
						},
						Spec: kgateway.GatewayParametersSpec{
							Kube: &kgateway.KubernetesProxyConfig{
								Deployment: &kgateway.ProxyDeployment{
									Replicas: new(int32(3)),
								},
							},
						},
					},
					overrideGwp: &kgateway.GatewayParameters{},
				}, &expectedOutput{
					validationFunc: func(g Gomega, objs clientObjects, inp *input) {
						deployment := objs.findDeployment(defaultServiceName)
						g.Expect(deployment).NotTo(BeNil())
						g.Expect(*deployment.Spec.Replicas).To(Equal(int32(3)))
					},
				}},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					g := NewWithT(t)
					createAndValidateObjs(t, g, tt.inp, tt.expected)
				})
			}
		})
	})

	t.Run("with listener sets", func(t *testing.T) {
		var (
			listenerSetPort       int32 = 4567
			listenerPort          int32 = 1234
			deniedListenerSetPort int32 = 7890
		)

		render := func(t *testing.T, g Gomega, gw *gwv1.Gateway, extra ...client.Object) clientObjects {
			fakeClient := fake.NewClient(t, defaultGatewayClass(), defaultGatewayParams())
			gwParams := deployerinternal.NewGatewayParameters(
				fakeClient, &deployer.Inputs{
					CommonCollections: deployertest.NewCommonCols(t, append([]client.Object{defaultGatewayClass(), gw}, extra...)...),
					Dev:               false,
					ControlPlane: deployer.ControlPlaneInfo{
						XdsHost: "something.cluster.local", XdsPort: 1234,
					},
					ImageInfo: &deployer.ImageInfo{
						Registry: "foo",
						Tag:      "bar",
					},
				})
			d, err := deployerinternal.NewGatewayDeployer(
				wellknown.DefaultGatewayControllerName,
				scheme,
				fakeClient,
				gwParams,
			)
			g.Expect(err).NotTo(HaveOccurred())
			fakeClient.RunAndWait(context.Background().Done())

			objs, err := d.GetObjsToDeploy(context.Background(), gw)
			g.Expect(err).NotTo(HaveOccurred())
			objs = d.SetNamespaceAndOwner(gw, objs)
			return objs
		}

		t.Run("exposes all necessary ports", func(t *testing.T) {
			g := NewWithT(t)
			sameNamespace := gwv1.NamespacesFromSame
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: defaultNamespace,
					UID:       "1235",
				},
				Spec: gwv1.GatewaySpec{
					GatewayClassName: wellknown.DefaultGatewayClassName,
					AllowedListeners: &gwv1.AllowedListeners{
						Namespaces: &gwv1.ListenerNamespaces{
							From: &sameNamespace,
						},
					},
					Listeners: []gwv1.Listener{
						{
							Name: "gateway-listener",
							Port: gwv1.PortNumber(listenerPort),
						},
					},
				},
			}

			ls := &gwv1.ListenerSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "ls",
					Namespace: defaultNamespace,
				},
				Spec: gwv1.ListenerSetSpec{
					Listeners: []gwv1.ListenerEntry{
						{
							Name: "listenerset-listener",
							Port: gwv1.PortNumber(listenerSetPort),
						},
					},
					ParentRef: gwv1.ParentGatewayReference{
						Kind:      (*gwv1.Kind)(&gw.Kind),
						Group:     (*gwv1.Group)(&gw.APIVersion),
						Name:      gwv1.ObjectName(gw.Name),
						Namespace: (*gwv1.Namespace)(&gw.Namespace),
					},
				},
			}

			// Denied ListenerSet in another namespace should have its port not exposed.
			deniedLS := ls.DeepCopy()
			deniedLS.Name = "denied-ls"
			deniedLS.Namespace = "other-ns"
			deniedLS.Spec.Listeners[0].Port = gwv1.PortNumber(deniedListenerSetPort)

			objs := render(t, g, gw, ls, deniedLS)

			g.Expect(objs).To(HaveLen(4))
			g.Expect(objs.findConfigMap(defaultNamespace, gw.Name)).ToNot(BeNil())
			g.Expect(objs.findServiceAccount(gw.Name)).ToNot(BeNil())

			servicePorts := objs.findService(gw.Name).Spec.Ports
			g.Expect(servicePorts[0].Name).To(Equal(fmt.Sprintf("listener-%d", listenerPort)))
			g.Expect(servicePorts[0].Port).To(Equal(listenerPort))
			g.Expect(servicePorts[1].Name).To(Equal(fmt.Sprintf("listener-%d", listenerSetPort)))
			g.Expect(servicePorts[1].Port).To(Equal(listenerSetPort))
			g.Expect(servicePorts).To(HaveLen(2), "a ListenerSet the Gateway does not allow adds no Service port")

			deploymentPorts := objs.findDeployment(gw.Name).Spec.Template.Spec.Containers[0].Ports
			g.Expect(deploymentPorts).To(ConsistOf(HaveField("Name", "http-monitoring")),
				"listener ports should not be rendered as container ports")
		})

		t.Run("does not change the pod template when listener ports change", func(t *testing.T) {
			g := NewWithT(t)
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: defaultNamespace,
					UID:       "1235",
				},
				Spec: gwv1.GatewaySpec{
					GatewayClassName: wellknown.DefaultGatewayClassName,
					Listeners: []gwv1.Listener{{
						Name: "gateway-listener",
						Port: gwv1.PortNumber(listenerPort),
					}},
				},
			}
			before := render(t, g, gw)

			changed := gw.DeepCopy()
			changed.Spec.Listeners[0].Port = gwv1.PortNumber(listenerSetPort)
			changed.Spec.Listeners = append(changed.Spec.Listeners, gwv1.Listener{
				Name: "another-listener",
				Port: gwv1.PortNumber(listenerSetPort + 1),
			})
			after := render(t, g, changed)

			g.Expect(after.findService(gw.Name).Spec.Ports).NotTo(Equal(before.findService(gw.Name).Spec.Ports),
				"the Service should follow the listener ports")
			g.Expect(after.findDeployment(gw.Name).Spec.Template).To(Equal(before.findDeployment(gw.Name).Spec.Template),
				"a listener port change should not roll the proxy pods")
		})
	})
}

func fullyDefinedGatewayParameters() *kgateway.GatewayParameters {
	return &kgateway.GatewayParameters{
		ObjectMeta: metav1.ObjectMeta{
			Name:      wellknown.DefaultGatewayParametersName,
			Namespace: defaultNamespace,
			UID:       "1236",
		},
		Spec: kgateway.GatewayParametersSpec{
			Kube: &kgateway.KubernetesProxyConfig{
				Deployment: &kgateway.ProxyDeployment{
					Replicas: new(int32(3)),
				},
				EnvoyContainer: &kgateway.EnvoyContainer{
					Bootstrap: &kgateway.EnvoyBootstrap{
						LogLevel: new("debug"),
						ComponentLogLevels: map[string]string{
							"router":   "info",
							"listener": "warn",
						},
					},
					Image: &kgateway.Image{
						Registry:   new("foo"),
						Repository: new("bar"),
						Tag:        new("bat"),
						PullPolicy: new(corev1.PullAlways),
					},
					SecurityContext: &corev1.SecurityContext{
						RunAsUser: new(int64(111)),
					},
					Resources: &corev1.ResourceRequirements{
						Limits:   corev1.ResourceList{"cpu": resource.MustParse("101m")},
						Requests: corev1.ResourceList{"cpu": resource.MustParse("103m")},
					},
				},
				SdsContainer: &kgateway.SdsContainer{
					Image: &kgateway.Image{
						Registry:   new("sds-registry"),
						Repository: new("sds-repository"),
						Tag:        nil,
						Digest:     new("sds-digest"),
						PullPolicy: new(corev1.PullAlways),
					},
					SecurityContext: &corev1.SecurityContext{
						RunAsUser: new(int64(222)),
					},
					Resources: &corev1.ResourceRequirements{
						Limits:   corev1.ResourceList{"cpu": resource.MustParse("201m")},
						Requests: corev1.ResourceList{"cpu": resource.MustParse("203m")},
					},
					Bootstrap: &kgateway.SdsBootstrap{
						LogLevel: new("debug"),
					},
				},
				PodTemplate: &kgateway.Pod{
					ExtraAnnotations: map[string]string{
						"pod-anno": "foo",
					},
					ExtraLabels: map[string]string{
						"pod-label": "foo",
					},
					SecurityContext: &corev1.PodSecurityContext{
						RunAsUser: new(int64(333)),
					},
					ImagePullSecrets: []corev1.LocalObjectReference{{
						Name: "pod-image-pull-secret",
					}},
					NodeSelector: map[string]string{
						"pod-node-selector": "foo",
					},
					Affinity: &corev1.Affinity{
						NodeAffinity: &corev1.NodeAffinity{
							RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
								NodeSelectorTerms: []corev1.NodeSelectorTerm{{
									MatchExpressions: []corev1.NodeSelectorRequirement{{
										Key:      "pod-affinity-nodeAffinity-required-expression-key",
										Operator: "pod-affinity-nodeAffinity-required-expression-operator",
										Values:   []string{"foo"},
									}},
									MatchFields: []corev1.NodeSelectorRequirement{{
										Key:      "pod-affinity-nodeAffinity-required-field-key",
										Operator: "pod-affinity-nodeAffinity-required-field-operator",
										Values:   []string{"foo"},
									}},
								}},
							},
						},
					},
					Tolerations: []corev1.Toleration{{
						Key:               "pod-toleration-key",
						Operator:          "pod-toleration-operator",
						Value:             "pod-toleration-value",
						Effect:            "pod-toleration-effect",
						TolerationSeconds: new(int64(1)),
					}},
					TopologySpreadConstraints: []corev1.TopologySpreadConstraint{{
						MaxSkew:           1,
						TopologyKey:       "pod-topology-spread-constraint-topology-key",
						WhenUnsatisfiable: "pod-topology-spread-constraint-when-unsatisfiable",
						LabelSelector:     &metav1.LabelSelector{MatchLabels: map[string]string{"pod-topology-spread-constraint-label-selector": "foo"}},
					}},
				},
				Service: &kgateway.Service{
					Type:      new(corev1.ServiceTypeClusterIP),
					ClusterIP: new("99.99.99.99"),
					ExtraAnnotations: map[string]string{
						"service-anno": "foo",
					},
					ExtraLabels: map[string]string{
						"service-label": "foo",
					},
					ExternalTrafficPolicy: new(string(corev1.ServiceExternalTrafficPolicyTypeLocal)),
				},
				ServiceAccount: &kgateway.ServiceAccount{
					ExtraLabels: map[string]string{
						"a": "b",
					},
					ExtraAnnotations: map[string]string{
						"c": "d",
					},
				},
				Istio: &kgateway.IstioIntegration{
					IstioProxyContainer: &kgateway.IstioContainer{
						Image: &kgateway.Image{
							Registry:   new("istio-registry"),
							Repository: new("istio-repository"),
							Tag:        new(""),
							Digest:     new("istio-digest"),
							PullPolicy: new(corev1.PullAlways),
						},
						SecurityContext: &corev1.SecurityContext{
							RunAsUser: new(int64(444)),
						},
						Resources: &corev1.ResourceRequirements{
							Limits:   corev1.ResourceList{"cpu": resource.MustParse("301m")},
							Requests: corev1.ResourceList{"cpu": resource.MustParse("303m")},
						},
						LogLevel:              new("debug"),
						IstioDiscoveryAddress: new("istioDiscoveryAddress"),
						IstioMetaMeshId:       new("istioMetaMeshId"),
						IstioMetaClusterId:    new("istioMetaClusterId"),
					},
				},
			},
		},
	}
}

func generateLivenessProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			Exec: &corev1.ExecAction{
				Command: []string{
					"wget",
					"-O",
					"/dev/null",
					"127.0.0.1:19000/server_info",
				},
			},
		},
		InitialDelaySeconds: 3,
		PeriodSeconds:       10,
		FailureThreshold:    3,
	}
}

func generateStartupProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: "/ready",
				Port: intstr.FromInt(8082),
			},
		},
		InitialDelaySeconds: 0,
		PeriodSeconds:       1,
		TimeoutSeconds:      2,
		FailureThreshold:    60,
		SuccessThreshold:    1,
	}
}

func generateReadinessProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: "/ready",
				Port: intstr.FromInt(8082),
			},
		},
		InitialDelaySeconds: 5,
		PeriodSeconds:       10,
	}
}

// deployObjsCtxKey is an unexported key used to verify context propagation in patcher tests.
type deployObjsCtxKey struct{}

func TestDeployObjs(t *testing.T) {
	var (
		ns   = "test-ns"
		name = "test-obj"
		ctx  = context.Background()
	)

	getDeployer := func(g Gomega, fc apiclient.Client, patcher deployer.Patcher) *deployer.Deployer {
		d, err := deployerinternal.NewGatewayDeployer(
			wellknown.DefaultGatewayControllerName,
			scheme,
			fc,
			nil,
			deployer.WithPatcher(patcher),
			deployer.WithManagedBy(wellknown.DefaultManagedByValue),
		)
		g.Expect(err).ToNot(HaveOccurred())
		return d
	}

	newGatewaySource := func() *gwv1.Gateway {
		gw := &gwv1.Gateway{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				UID:       "gateway-uid",
			},
			Spec: gwv1.GatewaySpec{
				GatewayClassName: wellknown.DefaultGatewayClassName,
			},
		}
		gw.SetGroupVersionKind(wellknown.GatewayGVK)
		return gw
	}

	newGatewayService := func() *corev1.Service {
		return &corev1.Service{
			TypeMeta: metav1.TypeMeta{
				Kind:       wellknown.ServiceGVK.Kind,
				APIVersion: wellknown.ServiceGVK.GroupVersion().String(),
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				Labels: map[string]string{
					wellknown.ManagedByLabel:        wellknown.DefaultManagedByValue,
					wellknown.GatewayClassNameLabel: wellknown.DefaultGatewayClassName,
					wellknown.GatewayNameLabel:      name,
				},
			},
			Spec: corev1.ServiceSpec{
				Type: corev1.ServiceTypeLoadBalancer,
				Ports: []corev1.ServicePort{{
					Name: "http",
					Port: 80,
				}},
			},
		}
	}

	t.Run("skips patch if object is unchanged", func(t *testing.T) {
		g := NewWithT(t)
		cm := &corev1.ConfigMap{
			TypeMeta:   metav1.TypeMeta{Kind: gvk.ConfigMap.Kind, APIVersion: gvk.ConfigMap.GroupVersion()},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Data:       map[string]string{"foo": "bar"},
		}
		fc := fake.NewClient(t, cm.DeepCopy())
		d := getDeployer(g, fc, func(_ context.Context, client apiclient.Client, fieldManager string, gvr schema.GroupVersionResource, name string, namespace string, data []byte, subresources ...string) error {
			t.Error("Patch should not be called")
			return errors.New("unexpected Patch call")
		})
		fc.RunAndWait(context.Background().Done())

		err := d.DeployObjs(ctx, []client.Object{cm})
		g.Expect(err).ToNot(HaveOccurred())
	})

	t.Run("skips patch when only change is object status", func(t *testing.T) {
		g := NewWithT(t)
		pod1 := &corev1.Pod{
			TypeMeta:   metav1.TypeMeta{Kind: gvk.Pod.Kind, APIVersion: gvk.Pod.GroupVersion()},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "test", Image: "test:latest"}}},
			Status:     corev1.PodStatus{Phase: corev1.PodPending},
		}
		pod2 := pod1.DeepCopy()

		// obj to deploy won't have a status set.
		pod2.Status = corev1.PodStatus{}
		fc := fake.NewClient(t, pod1.DeepCopy())
		d := getDeployer(g, fc, func(_ context.Context, client apiclient.Client, fieldManager string, gvr schema.GroupVersionResource, name string, namespace string, data []byte, subresources ...string) error {
			t.Error("Patch should not be called")
			return errors.New("unexpected Patch call")
		})
		fc.RunAndWait(context.Background().Done())

		err := d.DeployObjs(ctx, []client.Object{pod2})
		g.Expect(err).ToNot(HaveOccurred())
	})

	t.Run("patches if object is different", func(t *testing.T) {
		g := NewWithT(t)
		testCtx := context.WithValue(ctx, deployObjsCtxKey{}, true)
		cm := &corev1.ConfigMap{
			TypeMeta: metav1.TypeMeta{Kind: gvk.ConfigMap.Kind, APIVersion: gvk.ConfigMap.GroupVersion()},

			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Data:       map[string]string{"foo": "bar"},
		}
		fc := fake.NewClient(t, cm.DeepCopy())
		cm.Data = map[string]string{"foo": "bar", "bar": "baz"}
		patched := false
		d := getDeployer(g, fc, func(gotCtx context.Context, client apiclient.Client, fieldManager string, gvr schema.GroupVersionResource, name string, namespace string, data []byte, subresources ...string) error {
			g.Expect(gotCtx.Value(deployObjsCtxKey{})).To(BeTrue(), "patcher must receive the caller's context, not context.Background()")
			patched = true
			return nil
		})
		fc.RunAndWait(context.Background().Done())

		err := d.DeployObjs(testCtx, []client.Object{cm})
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(patched).To(BeTrue())
	})

	t.Run("refuses to patch an existing Service not owned by the source Gateway", func(t *testing.T) {
		g := NewWithT(t)
		gw := newGatewaySource()
		existingSvc := newGatewayService()
		existingSvc.Labels = nil
		existingSvc.Annotations = nil
		existingSvc.OwnerReferences = nil

		fc := fake.NewClient(t, existingSvc)
		d := getDeployer(g, fc, func(_ context.Context, client apiclient.Client, fieldManager string, gvr schema.GroupVersionResource, name string, namespace string, data []byte, subresources ...string) error {
			t.Error("Patch should not be called")
			return errors.New("unexpected Patch call")
		})
		fc.RunAndWait(context.Background().Done())

		err := d.DeployObjsWithSource(ctx, []client.Object{newGatewayService()}, gw)
		g.Expect(err).To(MatchError(ContainSubstring("existing Service is not owned by kgateway")))
	})

	t.Run("patches an existing Service with matching Gateway labels", func(t *testing.T) {
		g := NewWithT(t)
		gw := newGatewaySource()
		existingSvc := newGatewayService()
		existingSvc.Annotations = nil
		existingSvc.OwnerReferences = nil
		existingSvc.Spec.Type = corev1.ServiceTypeClusterIP

		fc := fake.NewClient(t, existingSvc)
		patched := false
		d := getDeployer(g, fc, func(_ context.Context, client apiclient.Client, fieldManager string, gvr schema.GroupVersionResource, name string, namespace string, data []byte, subresources ...string) error {
			patched = true
			return nil
		})
		fc.RunAndWait(context.Background().Done())

		err := d.DeployObjsWithSource(ctx, []client.Object{newGatewayService()}, gw)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(patched).To(BeTrue())
	})

	t.Run("patches an existing Service with a controller owner reference for the source Gateway", func(t *testing.T) {
		g := NewWithT(t)
		gw := newGatewaySource()
		existingSvc := newGatewayService()
		existingSvc.Labels = nil
		existingSvc.Annotations = nil
		existingSvc.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: wellknown.GatewayGVK.GroupVersion().String(),
			Kind:       wellknown.GatewayGVK.Kind,
			Name:       gw.GetName(),
			UID:        gw.GetUID(),
			Controller: new(true),
		}}
		existingSvc.Spec.Type = corev1.ServiceTypeClusterIP

		fc := fake.NewClient(t, existingSvc)
		patched := false
		d := getDeployer(g, fc, func(_ context.Context, client apiclient.Client, fieldManager string, gvr schema.GroupVersionResource, name string, namespace string, data []byte, subresources ...string) error {
			patched = true
			return nil
		})
		fc.RunAndWait(context.Background().Done())

		err := d.DeployObjsWithSource(ctx, []client.Object{newGatewayService()}, gw)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(patched).To(BeTrue())
	})

	t.Run("patches if object does not exist (IsNotFound error)", func(t *testing.T) {
		g := NewWithT(t)
		testCtx := context.WithValue(ctx, deployObjsCtxKey{}, true)
		cm := &corev1.ConfigMap{
			TypeMeta:   metav1.TypeMeta{Kind: gvk.ConfigMap.Kind, APIVersion: gvk.ConfigMap.GroupVersion()},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		}
		fc := fake.NewClient(t)
		patched := false
		d := getDeployer(g, fc, func(gotCtx context.Context, client apiclient.Client, fieldManager string, gvr schema.GroupVersionResource, name string, namespace string, data []byte, subresources ...string) error {
			g.Expect(gotCtx.Value(deployObjsCtxKey{})).To(BeTrue(), "patcher must receive the caller's context, not context.Background()")
			patched = true
			return nil
		})
		fc.RunAndWait(context.Background().Done())

		err := d.DeployObjs(testCtx, []client.Object{cm})
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(patched).To(BeTrue())
	})

	t.Run("cancels an in-flight patch when the caller context is canceled", func(t *testing.T) {
		g := NewWithT(t)
		testCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		cm := &corev1.ConfigMap{
			TypeMeta:   metav1.TypeMeta{Kind: gvk.ConfigMap.Kind, APIVersion: gvk.ConfigMap.GroupVersion()},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		}
		fc := fake.NewClient(t)
		patchStarted := make(chan struct{})
		d := getDeployer(g, fc, func(gotCtx context.Context, client apiclient.Client, fieldManager string, gvr schema.GroupVersionResource, name string, namespace string, data []byte, subresources ...string) error {
			close(patchStarted)
			<-gotCtx.Done()
			return gotCtx.Err()
		})
		fc.RunAndWait(context.Background().Done())

		errCh := make(chan error, 1)
		go func() {
			errCh <- d.DeployObjs(testCtx, []client.Object{cm})
		}()

		g.Eventually(patchStarted).Should(BeClosed(), "patch should start before canceling the caller context")
		cancel()

		var err error
		g.Eventually(errCh).Should(Receive(&err), "DeployObjs should return when the caller context is canceled")
		g.Expect(errors.Is(err, context.Canceled)).To(BeTrue(), "DeployObjs should return the patcher context cancellation")
	})

	t.Run("continues applying remaining objects when an earlier apply fails and joins errors", func(t *testing.T) {
		g := NewWithT(t)
		sa := &corev1.ServiceAccount{
			TypeMeta:   metav1.TypeMeta{Kind: gvk.ServiceAccount.Kind, APIVersion: gvk.ServiceAccount.GroupVersion()},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		}
		svc := newGatewayService()
		dep := &appsv1.Deployment{
			TypeMeta:   metav1.TypeMeta{Kind: gvk.Deployment.Kind, APIVersion: gvk.Deployment.GroupVersion()},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		}
		svcErr := errors.New("spec.ipFamilies: field is immutable")
		var patchedKinds []string

		fc := fake.NewClient(t)
		d := getDeployer(g, fc, func(_ context.Context, _ apiclient.Client, _ string, gvr schema.GroupVersionResource, _ string, _ string, _ []byte, _ ...string) error {
			patchedKinds = append(patchedKinds, gvr.Resource)
			if gvr.Resource == "services" {
				return svcErr
			}
			return nil
		})
		fc.RunAndWait(context.Background().Done())

		err := d.DeployObjsWithSource(ctx, []client.Object{dep, svc, sa}, newGatewaySource())
		g.Expect(errors.Is(err, svcErr)).To(BeTrue(), "returned error should wrap the rejected Service apply error")
		g.Expect(err).To(MatchError(ContainSubstring("failed to apply object /v1, Kind=Service test-ns/test-obj")))
		g.Expect(patchedKinds).To(Equal([]string{"serviceaccounts", "services", "deployments"}),
			"a rejected Service apply must not prevent the Deployment from being applied")
	})

	t.Run("joins errors when multiple objects fail to apply", func(t *testing.T) {
		g := NewWithT(t)
		svc := newGatewayService()
		dep := &appsv1.Deployment{
			TypeMeta:   metav1.TypeMeta{Kind: gvk.Deployment.Kind, APIVersion: gvk.Deployment.GroupVersion()},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		}
		svcErr := errors.New("service rejected")
		depErr := errors.New("deployment rejected")

		fc := fake.NewClient(t)
		d := getDeployer(g, fc, func(_ context.Context, _ apiclient.Client, _ string, gvr schema.GroupVersionResource, _ string, _ string, _ []byte, _ ...string) error {
			if gvr.Resource == "services" {
				return svcErr
			}
			return depErr
		})
		fc.RunAndWait(context.Background().Done())

		err := d.DeployObjsWithSource(ctx, []client.Object{dep, svc}, newGatewaySource())
		g.Expect(errors.Is(err, svcErr)).To(BeTrue(), "returned error should include the Service error")
		g.Expect(errors.Is(err, depErr)).To(BeTrue(), "returned error should include the Deployment error")
	})

	t.Run("continues applying remaining objects when Service ownership validation fails", func(t *testing.T) {
		g := NewWithT(t)
		gw := newGatewaySource()
		existingSvc := newGatewayService()
		existingSvc.Labels = nil
		existingSvc.Annotations = nil
		existingSvc.OwnerReferences = nil

		dep := &appsv1.Deployment{
			TypeMeta:   metav1.TypeMeta{Kind: gvk.Deployment.Kind, APIVersion: gvk.Deployment.GroupVersion()},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		}

		var patchedKinds []string
		fc := fake.NewClient(t, existingSvc)
		d := getDeployer(g, fc, func(_ context.Context, _ apiclient.Client, _ string, gvr schema.GroupVersionResource, _ string, _ string, _ []byte, _ ...string) error {
			patchedKinds = append(patchedKinds, gvr.Resource)
			return nil
		})
		fc.RunAndWait(context.Background().Done())

		err := d.DeployObjsWithSource(ctx, []client.Object{dep, newGatewayService()}, gw)
		g.Expect(err).To(MatchError(ContainSubstring("existing Service is not owned by kgateway")))
		g.Expect(patchedKinds).To(Equal([]string{"deployments"}),
			"an unowned Service must not be patched, but the Deployment should still be applied")
	})

	t.Run("stops applying remaining objects when caller context is canceled", func(t *testing.T) {
		g := NewWithT(t)
		testCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		svc := newGatewayService()
		dep := &appsv1.Deployment{
			TypeMeta:   metav1.TypeMeta{Kind: gvk.Deployment.Kind, APIVersion: gvk.Deployment.GroupVersion()},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		}

		var patchedKinds []string
		fc := fake.NewClient(t)
		d := getDeployer(g, fc, func(gotCtx context.Context, _ apiclient.Client, _ string, gvr schema.GroupVersionResource, _ string, _ string, _ []byte, _ ...string) error {
			patchedKinds = append(patchedKinds, gvr.Resource)
			cancel()
			return gotCtx.Err()
		})
		fc.RunAndWait(context.Background().Done())

		err := d.DeployObjsWithSource(testCtx, []client.Object{dep, svc}, newGatewaySource())
		g.Expect(errors.Is(err, context.Canceled)).To(BeTrue(), "returned error should wrap context.Canceled")
		g.Expect(patchedKinds).To(Equal([]string{"services"}),
			"objects after a canceled apply must not be attempted")
	})
}

func TestSortByKindPriority(t *testing.T) {
	makeObj := func(kind string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(schema.GroupVersionKind{Kind: kind})
		return obj
	}

	t.Run("sorts infrastructure resources before workload resources", func(t *testing.T) {
		g := NewWithT(t)
		objs := []client.Object{
			makeObj("Deployment"),
			makeObj("ClusterRole"),
			makeObj("ServiceAccount"),
			makeObj("Service"),
			makeObj("ClusterRoleBinding"),
			makeObj("ConfigMap"),
			makeObj("Secret"),
			makeObj("RoleBinding"),
			makeObj("Role"),
		}

		deployer.SortByKindPriority(objs)

		var kinds []string
		for _, obj := range objs {
			kinds = append(kinds, obj.GetObjectKind().GroupVersionKind().Kind)
		}

		g.Expect(kinds).To(Equal([]string{
			"ServiceAccount",
			"ConfigMap",
			"Secret",
			"ClusterRole",
			"Role",
			"ClusterRoleBinding",
			"RoleBinding",
			"Service",
			"Deployment",
		}))
	})

	t.Run("sorts typed objects from ConvertYAMLToObjects correctly", func(t *testing.T) {
		g := NewWithT(t)
		// ConvertYAMLToObjects converts unstructured objects to typed objects via
		// runtime.DefaultUnstructuredConverter.FromUnstructured, which does not preserve
		// TypeMeta. Without explicitly setting the GVK after conversion, typed objects
		// would have empty GVKs and all get default priority, defeating the sort.
		yamlData := []byte(`
apiVersion: v1
kind: ServiceAccount
metadata:
  name: my-sa
  namespace: default
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: my-deploy
  namespace: default
spec:
  selector:
    matchLabels:
      app: test
  template:
    metadata:
      labels:
        app: test
    spec:
      containers:
      - name: test
        image: test:latest
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: my-cm
  namespace: default
---
apiVersion: v1
kind: Service
metadata:
  name: my-svc
  namespace: default
spec:
  ports:
  - port: 80
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: my-cr
rules: []
`)
		objs, err := deployer.ConvertYAMLToObjects(scheme, yamlData)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(objs).To(HaveLen(5))

		// Verify all objects have their GVK set (this is the core bug being tested)
		for _, obj := range objs {
			g.Expect(obj.GetObjectKind().GroupVersionKind().Kind).NotTo(BeEmpty(),
				"object %T should have GVK set after ConvertYAMLToObjects", obj)
		}

		deployer.SortByKindPriority(objs)

		var kinds []string
		for _, obj := range objs {
			kinds = append(kinds, obj.GetObjectKind().GroupVersionKind().Kind)
		}

		g.Expect(kinds).To(Equal([]string{
			"ServiceAccount",
			"ConfigMap",
			"ClusterRole",
			"Service",
			"Deployment",
		}))
	})

	t.Run("preserves relative order of objects with the same priority", func(t *testing.T) {
		g := NewWithT(t)
		objs := []client.Object{
			makeObj("ConfigMap"),
			makeObj("Secret"),
			makeObj("Deployment"),
		}

		deployer.SortByKindPriority(objs)

		var kinds []string
		for _, obj := range objs {
			kinds = append(kinds, obj.GetObjectKind().GroupVersionKind().Kind)
		}

		// ConfigMap and Secret have the same priority, so their relative order is preserved
		g.Expect(kinds).To(Equal([]string{
			"ConfigMap",
			"Secret",
			"Deployment",
		}))
	})
}
