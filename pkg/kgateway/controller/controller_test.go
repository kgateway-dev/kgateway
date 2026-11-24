package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	istiosets "istio.io/istio/pkg/util/sets"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/conditions"
	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	"github.com/kgateway-dev/kgateway/v2/pkg/deployer"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/bootstrapoverlay"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/registry"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/metrics"
	"github.com/kgateway-dev/kgateway/v2/pkg/metrics/metricstest"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
	"github.com/kgateway-dev/kgateway/v2/pkg/schemes"
	"github.com/kgateway-dev/kgateway/v2/test/envtestassets"
)

const (
	gatewayClassName            = "clsname"
	altGatewayClassName         = "clsname-alt"
	selfManagedGatewayClassName = "clsname-selfmanaged"
	gatewayControllerName       = "kgateway.dev/kgateway"
	defaultNamespace            = "default"

	localhost = "127.0.0.1"
)

// gwClasses maps the default GatewayClasses initialized in startController
var (
	gwClasses           = []string{gatewayClassName, altGatewayClassName, selfManagedGatewayClassName}
	gwClassToController = map[string]string{
		gatewayClassName:            gatewayControllerName,
		altGatewayClassName:         gatewayControllerName,
		selfManagedGatewayClassName: gatewayControllerName,
	}
	// defaultPollTimeout is the default timeout for polling operations
	defaultPollTimeout = 10 * time.Second
)

type ControllerSuite struct {
	suite.Suite

	// fields below are set in SetupSuite
	suitCtxCancelFn context.CancelFunc
	env             *envtest.Environment
	client          client.Client //nolint:forbidigo // can use client.Client in envtest
	kubeconfigPath  string
	managerErr      chan error
	paramsStatus    *reports.GatewayParametersStatus
}

func TestControllerSuite(t *testing.T) {
	suite.Run(t, new(ControllerSuite))
}

func (s *ControllerSuite) SetupSuite() {
	// Don't use the testing.T.Context because it is cancelled before the corresponding
	// Cleanup function is called, and we need the Client/Manager to be alive in t.Cleanup handlers
	ctx, cancel := context.WithCancel(context.Background())
	s.suitCtxCancelFn = cancel

	// Create a scheme and add Gateway types.
	scheme := schemes.GatewayScheme()

	assetsDir, err := envtestassets.GetEnvTestAssetsDir()
	s.Require().NoError(err)

	s.env = &envtest.Environment{
		CRDDirectoryPaths: []string{
			filepath.Join("..", "crds"),
			filepath.Join("..", "..", "..", "install", "helm", "kgateway-crds", "templates"),
		},
		ErrorIfCRDPathMissing: true,
		// set assets dir so we can run without the makefile
		BinaryAssetsDirectory:   assetsDir,
		ControlPlaneStopTimeout: 5 * time.Second,
	}

	controllerLogger := logr.FromSlogHandler(slog.Default().Handler())
	ctrl.SetLogger(controllerLogger)
	cfg, err := s.env.Start()
	s.Require().NoError(err)
	s.Require().NotNil(cfg)

	s.client, err = client.New(cfg, client.Options{Scheme: scheme})
	s.Require().NoError(err)
	s.Require().NotNil(s.client)

	err = s.startController(ctx, cfg, scheme, s.env)
	s.Require().NoError(err)
}

// Does not use s.Require() so that we can perform all cleanup steps without early termination
func (s *ControllerSuite) TearDownSuite() {
	// Envtest must be stopped after the manager/controllers stop, so cancel the Context first
	// https://github.com/kubernetes-sigs/controller-runtime/issues/1571#issuecomment-945535598
	s.suitCtxCancelFn()
	if s.managerErr != nil {
		select {
		case err := <-s.managerErr:
			assert.NoError(s.T(), err, "controller-manager returned error")
		case <-time.After(defaultPollTimeout):
			s.T().Error("timed out waiting for controller-manager to stop")
		}
	}
	err := s.env.Stop()
	if err != nil {
		s.T().Logf("error stopping Envtest after manager exit %v", err)
	}

	err = os.Remove(s.kubeconfigPath)
	s.NoError(err)
}

// TestGatewayStatus tests the Status on Gateway creation
func (s *ControllerSuite) TestGatewayStatus() {
	testCases := []struct {
		name         string
		gatewayClass string
	}{
		{
			name:         "default gateway class",
			gatewayClass: gatewayClassName,
		},
		{
			name:         "alternate gateway class",
			gatewayClass: altGatewayClassName,
		},
		{
			name:         "self-managed gateway class",
			gatewayClass: selfManagedGatewayClassName,
		},
	}

	for _, tc := range testCases {
		s.Run(tc.name, func() {
			t := s.T()
			r := require.New(t)
			ctx := t.Context()
			gwName := "test-" + tc.gatewayClass
			gwNamespace := "default"

			t.Cleanup(func() {
				gw := &gwv1.Gateway{ObjectMeta: metav1.ObjectMeta{Name: gwName, Namespace: gwNamespace}}
				err := s.client.Delete(context.Background(), gw)
				if err != nil && k8serrors.IsNotFound(err) {
					return
				}
				r.NoError(err, "error deleting Gateway")
			})

			gw := gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{
					Name:      gwName,
					Namespace: gwNamespace,
				},
				Spec: gwv1.GatewaySpec{
					Addresses: []gwv1.GatewaySpecAddress{{
						Type:  new(gwv1.IPAddressType),
						Value: localhost,
					}},
					GatewayClassName: gwv1.ObjectName(tc.gatewayClass),
					Listeners: []gwv1.Listener{{
						Protocol: "HTTP",
						Port:     80,
						AllowedRoutes: &gwv1.AllowedRoutes{
							Namespaces: &gwv1.RouteNamespaces{
								From: new(gwv1.NamespacesFromSame),
							},
						},
						Name: "listener",
					}},
				},
			}
			err := s.client.Create(context.Background(), &gw)
			r.NoError(err, "error creating Gateway")

			if tc.gatewayClass != selfManagedGatewayClassName {
				// Update the status of the service for the controller to pick up.
				// We use EventuallyWithT to ensure the status update succeeds on retry if there
				// is a conflict with the object written by the controller.
				r.EventuallyWithT(func(c *assert.CollectT) {
					cur := &corev1.Service{}
					err := s.client.Get(ctx, types.NamespacedName{Name: gwName, Namespace: gwNamespace}, cur)
					require.NoError(c, err, "error getting Gateway Service")

					cur.Status = corev1.ServiceStatus{
						LoadBalancer: corev1.LoadBalancerStatus{
							Ingress: []corev1.LoadBalancerIngress{{IP: localhost}},
						},
					}

					err = s.client.Status().Patch(ctx, cur, client.Merge)
					require.NoError(c, err, "error updating Gateway Service status")
				}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for Gateway Service to be created")
			}
			r.EventuallyWithT(func(c *assert.CollectT) {
				var gotGw gwv1.Gateway
				err := s.client.Get(ctx, types.NamespacedName{Name: gwName, Namespace: gwNamespace}, &gotGw)
				require.NoError(c, err, "error getting Gateway")
				require.NotEmpty(c, gotGw.Status.Addresses, "expected Gateway to have status addresses")

				require.Len(c, gotGw.Status.Addresses, 1)
				require.Equal(c, gwv1.IPAddressType, *gotGw.Status.Addresses[0].Type)
				require.Equal(c, localhost, gotGw.Status.Addresses[0].Value)
			}, defaultPollTimeout, 500*time.Millisecond)
		})
	}
}

// TestInvalidGatewayParameters tests that a Gateway with invalid GatewayParameters attached
func (s *ControllerSuite) TestInvalidGatewayParameters() {
	ctx := context.Background()
	var gwp *kgateway.GatewayParameters
	var gw *gwv1.Gateway

	s.T().Cleanup(func() {
		err := s.client.Delete(ctx, gwp)
		s.NoError(err)
		err = s.client.Delete(ctx, gw)
		s.NoError(err)
	})

	gwp = &kgateway.GatewayParameters{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "invalid-gwp",
			Namespace: "default",
		},
		Spec: kgateway.GatewayParametersSpec{
			Kube: &kgateway.KubernetesProxyConfig{
				Deployment: &kgateway.ProxyDeployment{
					Replicas: new(int32(2)),
				},
			},
		},
	}
	gw = &gwv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "gw",
			Namespace:  "default",
			Generation: 1,
		},
		Spec: gwv1.GatewaySpec{
			GatewayClassName: gwv1.ObjectName(gatewayClassName),
			Infrastructure: &gwv1.GatewayInfrastructure{
				ParametersRef: &gwv1.LocalParametersReference{
					Group: kgateway.GroupName,
					Kind:  "InvalidKindName",
					Name:  gwp.Name,
				},
			},
			Listeners: []gwv1.Listener{{
				Name:     "listener",
				Protocol: "HTTP",
				Port:     80,
			}},
		},
	}
	err := s.client.Create(ctx, gwp)
	s.Require().NoError(err)
	err = s.client.Create(ctx, gw)
	s.Require().NoError(err)

	// The status writer, which this suite does not run, reports the failed verdict as
	// Accepted=False/InvalidParameters.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		verdict := s.verdictFor(types.NamespacedName{Name: gw.Name, Namespace: gw.Namespace})
		require.NotNil(c, verdict, "the deployer should publish its verdict")
		require.Contains(c, verdict.Err(), "InvalidKindName")
		require.Equal(c, int64(1), verdict.ObservedGeneration())
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the deployer's failed verdict")
}

// TestInvalidGatewayParametersClearedWithoutValidPorts tests that fixing the parametersRef
// removes the Gateway's parameters error even when the Gateway still has no valid ports.
func (s *ControllerSuite) TestInvalidGatewayParametersClearedWithoutValidPorts() {
	ctx := context.Background()
	gwp := &kgateway.GatewayParameters{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "reserved-port-gwp",
			Namespace: "default",
		},
		Spec: kgateway.GatewayParametersSpec{
			Kube: &kgateway.KubernetesProxyConfig{},
		},
	}
	gw := &gwv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "reserved-port-gw",
			Namespace: "default",
		},
		Spec: gwv1.GatewaySpec{
			GatewayClassName: gwv1.ObjectName(gatewayClassName),
			Infrastructure: &gwv1.GatewayInfrastructure{
				ParametersRef: &gwv1.LocalParametersReference{
					Group: kgateway.GroupName,
					Kind:  "InvalidKindName",
					Name:  gwp.Name,
				},
			},
			Listeners: []gwv1.Listener{{
				Name:     "listener",
				Protocol: "HTTP",
				// A reserved port: once the parameters resolve, there are no valid ports to deploy.
				Port: 9091,
			}},
		},
	}
	s.Require().NoError(s.client.Create(ctx, gwp))
	s.Require().NoError(s.client.Create(ctx, gw))
	s.T().Cleanup(func() {
		s.NoError(s.client.Delete(ctx, gw))
		s.NoError(s.client.Delete(ctx, gwp))
	})

	nn := types.NamespacedName{Name: gw.Name, Namespace: gw.Namespace}
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		verdict := s.verdictFor(nn)
		require.NotNil(c, verdict, "the deployer should publish its verdict")
		require.NotEmpty(c, verdict.Err(), "the verdict should be a failure")
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the deployer's failed verdict")

	s.Require().NoError(retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := s.client.Get(ctx, nn, gw); err != nil {
			return err
		}
		gw.Spec.Infrastructure.ParametersRef.Kind = gwv1.Kind(wellknown.GatewayParametersGVK.Kind)
		return s.client.Update(ctx, gw)
	}))

	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		verdict := s.verdictFor(nn)
		require.NotNil(c, verdict, "the deployer should publish its verdict")
		require.Empty(c, verdict.Err(), "fixing the parametersRef should make the verdict a success")
		require.Equal(c, int64(2), verdict.ObservedGeneration(), "the verdict should be for the fixed generation")
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the deployer's successful verdict")
}

// verdictFor reads the deployer's verdict for gw from the status contributions it publishes.
func (s *ControllerSuite) verdictFor(gw types.NamespacedName) *reports.GatewayParametersReport {
	for _, contribution := range s.paramsStatus.Contributions().List() {
		if contribution.Target.NamespacedName == gw && contribution.GatewayParameters != nil {
			return contribution.GatewayParameters
		}
	}
	return nil
}

// TestBootstrapAppliedCondition tests that the Gateway reconciler reports the
// kgateway.dev/BootstrapApplied condition as the bootstrap overlays in an existing
// Gateway's GatewayParameters change.
func (s *ControllerSuite) TestBootstrapAppliedCondition() {
	key := types.NamespacedName{Name: "bootstrap-overlays", Namespace: defaultNamespace}

	// Create a Gateway whose GatewayParameters have a valid overlay.
	s.createGatewayWithOverlay(key, `{"stats_flush_interval": "10s"}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapApplied, false)

	// An overlay with an RTDS runtime layer is rejected. The proxy keeps running, so the
	// Gateway stays accepted. The image did not change, so no image is named.
	s.updateOverlay(key, `{"layered_runtime": {"layers": [{"name": "rtds", "rtds_layer": {}}]}}`)
	s.waitForBootstrapApplied(key, metav1.ConditionFalse, conditions.KgatewayReasonBootstrapValidationFailed, false)
	s.NotContains(s.bootstrapAppliedMessage(key), "The proxy keeps running image")
	clientset, err := kubernetes.NewForConfig(s.env.Config)
	s.Require().NoError(err)
	evts, err := clientset.EventsV1().Events(key.Namespace).List(context.Background(), metav1.ListOptions{})
	s.Require().NoError(err)
	s.False(slices.ContainsFunc(evts.Items, func(e eventsv1.Event) bool {
		return e.Regarding.Name == key.Name && e.Reason == "ProxyImageHeldBack"
	}), "no ProxyImageHeldBack event should be recorded when the image did not change")

	// Removing the overlays removes the condition.
	s.updateOverlay(key, "")
	s.waitForBootstrapApplied(key, "", "", false)
}

// TestBootstrapOverlaysInvalidOnNewGateway tests that a new Gateway whose bootstrap
// overlays cannot be applied gets no proxy and is not accepted until they are fixed.
func (s *ControllerSuite) TestBootstrapOverlaysInvalidOnNewGateway() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "bootstrap-overlays-new", Namespace: defaultNamespace}

	// Create a Gateway whose GatewayParameters have an invalid overlay.
	s.createGatewayWithOverlay(key, `{"layerd_runtime": {}}`)
	s.waitForBootstrapApplied(key, metav1.ConditionFalse, conditions.KgatewayReasonBootstrapValidationFailed, true)
	err := s.client.Get(ctx, key, &appsv1.Deployment{})
	s.Require().True(k8serrors.IsNotFound(err), "no proxy should be deployed, got %v", err)

	// Fixing the overlay deploys the proxy and accepts the Gateway.
	s.updateOverlay(key, `{"layered_runtime": {}}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapApplied, false)
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		require.NoError(c, s.client.Get(ctx, key, &appsv1.Deployment{}))
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the proxy Deployment")
}

// TestBootstrapOverlayInvalidWithoutDeployment tests that a Gateway with a generated
// ConfigMap but no Deployment is reported as having no proxy when its bootstrap overlay
// is invalid.
func (s *ControllerSuite) TestBootstrapOverlayInvalidWithoutDeployment() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "bootstrap-no-deployment", Namespace: defaultNamespace}

	// Create a Gateway with an invalid overlay, so none of its objects are deployed.
	s.createGatewayWithOverlay(key, `{"layerd_runtime": {}}`)
	s.waitForBootstrapApplied(key, metav1.ConditionFalse, conditions.KgatewayReasonBootstrapValidationFailed, true)

	// Fix the overlay, and add a selector label that the pod template does not have. The
	// ConfigMap is deployed, and the API server rejects the Deployment.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		gwp := &kgateway.GatewayParameters{}
		require.NoError(c, s.client.Get(ctx, key, gwp))
		setBootstrapOverlay(gwp, `{"stats_flush_interval": "10s"}`)
		gwp.Spec.Kube.DeploymentOverlay = &shared.KubernetesResourceOverlay{Spec: &apiextensionsv1.JSON{Raw: []byte(
			`{"selector": {"matchLabels": {"example.com/not-on-the-pods": "true"}}}`)}}
		require.NoError(c, s.client.Update(ctx, gwp))
	}, defaultPollTimeout, 500*time.Millisecond, "timed out updating GatewayParameters")
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		require.NoError(c, s.client.Get(ctx, key, &corev1.ConfigMap{}))
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the generated ConfigMap")

	// Break the overlay with another unknown field, so its error differs from the first.
	s.updateOverlay(key, `{"stats_flush_intervall": "10s"}`)

	// The verdict is a failure that says no proxy is deployed.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		require.Contains(c, s.bootstrapAppliedMessage(key), "stats_flush_intervall")
		require.Contains(c, s.verdictFor(key).Err(), "No proxy is deployed until the bootstrap overlay applies")
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the overlay failure")
	err := s.client.Get(ctx, key, &appsv1.Deployment{})
	s.Require().True(k8serrors.IsNotFound(err), "no proxy should be deployed, got %v", err)
}

// TestBootstrapOverlaysHeldBackImage tests that when an invalid overlay keeps an existing
// Gateway's Deployment, a proxy image change in the same edit is reported as held back.
func (s *ControllerSuite) TestBootstrapOverlaysHeldBackImage() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "bootstrap-held-back-image", Namespace: defaultNamespace}

	// Deploy a Gateway with valid overlays, and read its proxy image.
	s.createGatewayWithOverlay(key, `{"stats_flush_interval": "10s"}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapApplied, false)
	var running string
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		dep := &appsv1.Deployment{}
		require.NoError(c, s.client.Get(ctx, key, dep))
		require.NotEmpty(c, dep.Spec.Template.Spec.Containers)
		running = dep.Spec.Template.Spec.Containers[0].Image
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the proxy Deployment")

	// Record the versions of the proxy objects.
	dep, cm, svc := &appsv1.Deployment{}, &corev1.ConfigMap{}, &corev1.Service{}
	s.Require().NoError(s.client.Get(ctx, key, dep))
	s.Require().NoError(s.client.Get(ctx, key, cm))
	s.Require().NoError(s.client.Get(ctx, key, svc))

	// Change the proxy image and break the overlay in one edit.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		gwp := &kgateway.GatewayParameters{}
		require.NoError(c, s.client.Get(ctx, key, gwp))
		setBootstrapOverlay(gwp, `{"layerd_runtime": {}}`)
		gwp.Spec.Kube.EnvoyContainer.Image = &kgateway.Image{Tag: new("held-back")}
		require.NoError(c, s.client.Update(ctx, gwp))
	}, defaultPollTimeout, 500*time.Millisecond, "timed out updating GatewayParameters")

	// The condition and a Warning event name the running image and the image that was
	// not deployed.
	s.waitForBootstrapApplied(key, metav1.ConditionFalse, conditions.KgatewayReasonBootstrapValidationFailed, false)
	heldBack := "The proxy keeps running image " + running + "; image "
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		msg := s.bootstrapAppliedMessage(key)
		require.Contains(c, msg, heldBack)
		require.Contains(c, msg, ":held-back applies once the Gateway's objects are deployed.")
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the held-back image message")
	s.waitForGatewayEvent(key, "ProxyImageHeldBack", heldBack)

	// The invalid overlay leaves every proxy object as it was, so the Deployment keeps
	// the running image.
	for _, obj := range []client.Object{dep, cm, svc} {
		got := obj.DeepCopyObject().(client.Object)
		s.Require().NoError(s.client.Get(ctx, key, got))
		s.Equal(obj.GetResourceVersion(), got.GetResourceVersion(), "the invalid overlay should leave %T unchanged", obj)
	}
}

// bootstrapAppliedMessage returns the message of the kgateway.dev/BootstrapApplied
// condition in the deployer's verdict on the Gateway, or "" without one.
func (s *ControllerSuite) bootstrapAppliedMessage(key types.NamespacedName) string {
	verdict := s.verdictFor(key)
	if verdict == nil {
		return ""
	}
	if cond := meta.FindStatusCondition(verdict.Conditions().Conditions, conditions.KgatewayConditionBootstrapApplied); cond != nil {
		return cond.Message
	}
	return ""
}

// TestBootstrapOverlayEvents tests that the Gateway reconciler records the events the
// deployer reports on the Gateway, for applied overlays and for overlays that fail.
func (s *ControllerSuite) TestBootstrapOverlayEvents() {
	key := types.NamespacedName{Name: "bootstrap-overlay-events", Namespace: defaultNamespace}

	// An overlay that sets a managed path records a Warning event that names it.
	s.createGatewayWithOverlay(key, `{"static_resources": {"clusters": [{"name": "xds_cluster", "connect_timeout": "9s"}]}}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapManagedPathsOverridden, false)
	s.waitForGatewayEvent(key, conditions.KgatewayReasonBootstrapManagedPathsOverridden,
		"sets static_resources.clusters[name=xds_cluster] (GatewayParameters default/bootstrap-overlay-events)")

	// An overlay that fails records a Warning event with the error.
	s.updateOverlay(key, `{"layerd_runtime": {}}`)
	s.waitForBootstrapApplied(key, metav1.ConditionFalse, conditions.KgatewayReasonBootstrapValidationFailed, false)
	s.waitForGatewayEvent(key, conditions.KgatewayReasonBootstrapValidationFailed, "Applied no bootstrap overlay")
}

// TestBootstrapOverlayEventsNotRepeated tests that a Gateway edit that changes only the
// observed generation of the kgateway.dev/BootstrapApplied condition does not record
// the overlay's Warning events again.
func (s *ControllerSuite) TestBootstrapOverlayEventsNotRepeated() {
	key := types.NamespacedName{Name: "bootstrap-overlay-events-once", Namespace: defaultNamespace}

	// An overlay that sets a managed path records a Warning event that names it.
	s.createGatewayWithOverlay(key, `{"static_resources": {"clusters": [{"name": "xds_cluster", "connect_timeout": "9s"}]}}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapManagedPathsOverridden, false)
	s.waitForGatewayEvent(key, conditions.KgatewayReasonBootstrapManagedPathsOverridden, "sets static_resources.clusters[name=xds_cluster]")

	// Add a listener, and wait for the condition to observe the new generation.
	s.updateGateway(key, func(gw *gwv1.Gateway) {
		gw.Spec.Listeners = append(gw.Spec.Listeners, gwv1.Listener{Name: "second", Protocol: "HTTP", Port: 8081})
	})
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapManagedPathsOverridden, false)

	// There is one event, and it is not a series, so it was recorded once.
	recorded := s.gatewayEvents(key, conditions.KgatewayReasonBootstrapManagedPathsOverridden)
	s.Require().Len(recorded, 1)
	s.Nil(recorded[0].Series, "the event should not have been recorded again")
}

// TestBootstrapOverlayEventsNotRepeatedAfterRestart tests that the reconciler does not
// record the overlay's Warning events again after a controller restart. The reconciler has
// set no conditions then, so it compares the condition with the one in the Gateway's status.
func (s *ControllerSuite) TestBootstrapOverlayEventsNotRepeatedAfterRestart() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "bootstrap-overlay-events-restart", Namespace: defaultNamespace}

	// An overlay that sets a managed path records a Warning event that names it.
	s.createGatewayWithOverlay(key, `{"static_resources": {"clusters": [{"name": "xds_cluster", "connect_timeout": "9s"}]}}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapManagedPathsOverridden, false)
	s.waitForGatewayEvent(key, conditions.KgatewayReasonBootstrapManagedPathsOverridden, "sets static_resources.clusters[name=xds_cluster]")

	// Write the condition to the Gateway's status, as the status writer does.
	verdict := s.verdictFor(key)
	s.Require().NotNil(verdict)
	cond := meta.FindStatusCondition(verdict.Conditions().Conditions, conditions.KgatewayConditionBootstrapApplied)
	s.Require().NotNil(cond)
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		gw := &gwv1.Gateway{}
		require.NoError(c, s.client.Get(ctx, key, gw))
		meta.SetStatusCondition(&gw.Status.Conditions, *cond)
		require.NoError(c, s.client.Status().Update(ctx, gw))
	}, defaultPollTimeout, 500*time.Millisecond, "timed out updating the Gateway's status")

	// Remove what the reconciler set, as a restart does. Then change an annotation, which
	// starts a reconcile.
	s.paramsStatus.Remove(key)
	s.updateGateway(key, func(gw *gwv1.Gateway) {
		gw.Annotations = map[string]string{"example.com/reconcile": "again"}
	})

	// Wait for the reconcile to set the condition again.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		verdict := s.verdictFor(key)
		require.NotNil(c, verdict, "the deployer should publish its verdict")
		got := meta.FindStatusCondition(verdict.Conditions().Conditions, conditions.KgatewayConditionBootstrapApplied)
		require.NotNil(c, got)
		require.Equal(c, conditions.KgatewayReasonBootstrapManagedPathsOverridden, got.Reason)
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the deployer's verdict")

	// There is one event, and it is not a series, so it was recorded once.
	recorded := s.gatewayEvents(key, conditions.KgatewayReasonBootstrapManagedPathsOverridden)
	s.Require().Len(recorded, 1)
	s.Nil(recorded[0].Series, "the event should not have been recorded again")
}

// TestBootstrapAppliedKeptWithoutValidPorts tests that a Gateway whose bootstrap overlay
// applied keeps the kgateway.dev/BootstrapApplied condition when an edit leaves it with no
// valid ports.
func (s *ControllerSuite) TestBootstrapAppliedKeptWithoutValidPorts() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "bootstrap-overlay-no-valid-ports", Namespace: defaultNamespace}

	// Create a Gateway whose GatewayParameters have a valid overlay.
	s.createGatewayWithOverlay(key, `{"stats_flush_interval": "10s"}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapApplied, false)
	gw := &gwv1.Gateway{}
	s.Require().NoError(s.client.Get(ctx, key, gw))
	applied := gw.Generation

	// Move the only listener to a reserved port, so the Gateway has no valid ports.
	s.updateGateway(key, func(gw *gwv1.Gateway) { gw.Spec.Listeners[0].Port = 9091 })

	// The verdict is on the new generation and still has the condition. The condition's
	// observed generation is not checked. The deployer reads the listener ports from a
	// collection, which can still have the earlier port when the reconciler first reads
	// the edited Gateway. That reconcile deploys the earlier port and sets the condition
	// for the new generation, and the next reconcile finds no valid ports.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		verdict := s.verdictFor(key)
		require.NotNil(c, verdict, "the deployer should publish its verdict")
		require.Equal(c, applied+1, verdict.ObservedGeneration())
		require.Empty(c, verdict.Err(), "the verdict should not be a failure")
		conds := verdict.Conditions()
		require.Contains(c, conds.OwnedTypes, conditions.KgatewayConditionBootstrapApplied)
		cond := meta.FindStatusCondition(conds.Conditions, conditions.KgatewayConditionBootstrapApplied)
		require.NotNil(c, cond, "the condition should be kept")
		require.Equal(c, metav1.ConditionTrue, cond.Status)
		require.Equal(c, conditions.KgatewayReasonBootstrapApplied, cond.Reason)
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the deployer's verdict on the new generation")
}

// TestBootstrapOverlayConditionRemovedOnInvalidParameters tests that a Gateway whose
// bootstrap overlay applied loses the kgateway.dev/BootstrapApplied condition when its
// objects can no longer be rendered. The overlay is then not applied at all.
func (s *ControllerSuite) TestBootstrapOverlayConditionRemovedOnInvalidParameters() {
	key := types.NamespacedName{Name: "bootstrap-overlay-invalid-parameters", Namespace: defaultNamespace}

	// Create a Gateway whose GatewayParameters have a valid overlay.
	s.createGatewayWithOverlay(key, `{"stats_flush_interval": "10s"}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapApplied, false)

	// Point the Gateway at a GatewayParameters that does not exist. The Gateway is
	// rejected, and the overlay condition is removed.
	s.updateGateway(key, func(gw *gwv1.Gateway) { gw.Spec.Infrastructure.ParametersRef.Name = "missing" })
	s.waitForBootstrapApplied(key, "", "", true)
}

// TestBootstrapOverlayFailureReplacesInvalidParameters tests a deployed Gateway whose
// parameters fail to resolve, and then resolve with a bootstrap overlay that fails,
// with no change to the Gateway's generation. The proxy keeps running, so the
// deployer's verdict on the parameters is no longer a failure. Only the
// kgateway.dev/BootstrapApplied condition reports the overlay failure.
func (s *ControllerSuite) TestBootstrapOverlayFailureReplacesInvalidParameters() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "bootstrap-overlay-replaces-invalid", Namespace: defaultNamespace}

	// Deploy a Gateway whose GatewayParameters have a valid overlay.
	s.createGatewayWithOverlay(key, `{"stats_flush_interval": "10s"}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapApplied, false)
	gw := &gwv1.Gateway{}
	s.Require().NoError(s.client.Get(ctx, key, gw))
	generation := gw.Generation

	// Delete the GatewayParameters. The Gateway's parameters no longer resolve, so the
	// verdict is a failure.
	gwp := &kgateway.GatewayParameters{}
	s.Require().NoError(s.client.Get(ctx, key, gwp))
	s.Require().NoError(s.client.Delete(ctx, gwp))
	s.waitForBootstrapApplied(key, "", "", true)

	// Create the GatewayParameters again, with an overlay that fails.
	recreated := &kgateway.GatewayParameters{
		ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
		Spec:       *gwp.Spec.DeepCopy(),
	}
	setBootstrapOverlay(recreated, `{"layerd_runtime": {}}`)
	s.Require().NoError(s.client.Create(ctx, recreated))

	// The overlay's failure is reported, and the verdict is no longer a failure.
	s.waitForBootstrapApplied(key, metav1.ConditionFalse, conditions.KgatewayReasonBootstrapValidationFailed, false)

	// The Gateway was not edited, so the failure was replaced at the same generation.
	s.Require().NoError(s.client.Get(ctx, key, gw))
	s.Equal(generation, gw.Generation, "the Gateway should not have been edited")
}

// TestBootstrapOverlayConditionRemovedOnSelfManaged tests that a Gateway whose bootstrap
// overlay applied loses the kgateway.dev/BootstrapApplied condition when it switches
// to a self-managed GatewayParameters, for which kgateway deploys no proxy.
func (s *ControllerSuite) TestBootstrapOverlayConditionRemovedOnSelfManaged() {
	key := types.NamespacedName{Name: "bootstrap-overlay-self-managed", Namespace: defaultNamespace}

	// Create a Gateway whose GatewayParameters have a valid overlay.
	s.createGatewayWithOverlay(key, `{"stats_flush_interval": "10s"}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapApplied, false)

	// Point the Gateway at the self-managed GatewayParameters. The overlay condition is
	// removed, and the Gateway is not rejected.
	s.updateGateway(key, func(gw *gwv1.Gateway) {
		gw.Spec.Infrastructure.ParametersRef.Name = selfManagedGatewayClassName
	})
	s.waitForBootstrapApplied(key, "", "", false)
}

// TestBootstrapValidationInputsRemovedOnSelfManaged tests that the generated ConfigMap of
// a Gateway with a bootstrap overlay loses its validation inputs when the Gateway switches
// to a self-managed GatewayParameters, and gets them again when it switches back.
func (s *ControllerSuite) TestBootstrapValidationInputsRemovedOnSelfManaged() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "bootstrap-inputs-self-managed", Namespace: defaultNamespace}

	// waitForData waits until the ConfigMap has the validation inputs, or does not have
	// them, and returns its data.
	waitForData := func(wantInputs bool) map[string]string {
		cm := &corev1.ConfigMap{}
		s.Require().EventuallyWithT(func(c *assert.CollectT) {
			cm = &corev1.ConfigMap{}
			require.NoError(c, s.client.Get(ctx, key, cm))
			_, ok := cm.Data[bootstrapoverlay.ValidationKey]
			require.Equal(c, wantInputs, ok, "whether the ConfigMap has validation inputs")
		}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the generated ConfigMap")
		return cm.Data
	}

	// Create a Gateway whose GatewayParameters have a valid overlay.
	s.createGatewayWithOverlay(key, `{"stats_flush_interval": "10s"}`)
	deployed := waitForData(true)

	// Point the Gateway at the self-managed GatewayParameters. Only the validation inputs
	// are removed.
	s.updateGateway(key, func(gw *gwv1.Gateway) {
		gw.Spec.Infrastructure.ParametersRef.Name = selfManagedGatewayClassName
	})
	want := maps.Clone(deployed)
	delete(want, bootstrapoverlay.ValidationKey)
	s.Equal(want, waitForData(false))

	// Point the Gateway back at its own GatewayParameters.
	s.updateGateway(key, func(gw *gwv1.Gateway) { gw.Spec.Infrastructure.ParametersRef.Name = key.Name })
	s.Equal(deployed, waitForData(true))
}

// TestBootstrapAppliedKeptOnDeployFailure tests that a Gateway whose bootstrap overlay
// applied keeps the kgateway.dev/BootstrapApplied condition when the API server rejects
// one of its objects. The objects built for the edit are not all deployed, so the
// condition is the one set for the earlier generation.
func (s *ControllerSuite) TestBootstrapAppliedKeptOnDeployFailure() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "bootstrap-overlay-deploy-failure", Namespace: defaultNamespace}

	// Create a second GatewayParameters. Its bootstrap overlay sets a managed path, so a
	// deploy that succeeds would change the condition's reason. Its deploymentOverlay adds
	// a selector label that the pod template does not have, so the API server rejects the
	// Deployment.
	rejected := &kgateway.GatewayParameters{
		ObjectMeta: metav1.ObjectMeta{Name: key.Name + "-rejected", Namespace: key.Namespace},
		Spec: kgateway.GatewayParametersSpec{
			Kube: &kgateway.KubernetesProxyConfig{
				EnvoyContainer: &kgateway.EnvoyContainer{Bootstrap: &kgateway.EnvoyBootstrap{}},
				DeploymentOverlay: &shared.KubernetesResourceOverlay{Spec: &apiextensionsv1.JSON{Raw: []byte(
					`{"selector": {"matchLabels": {"example.com/not-on-the-pods": "true"}}}`)}},
			},
		},
	}
	setBootstrapOverlay(rejected, `{"static_resources": {"clusters": [{"name": "xds_cluster", "connect_timeout": "9s"}]}}`)
	s.Require().NoError(s.client.Create(ctx, rejected))
	s.T().Cleanup(func() { s.NoError(s.client.Delete(ctx, rejected)) })

	// Deploy a Gateway whose own GatewayParameters have a valid overlay.
	s.createGatewayWithOverlay(key, `{"stats_flush_interval": "10s"}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapApplied, false)
	gw := &gwv1.Gateway{}
	s.Require().NoError(s.client.Get(ctx, key, gw))
	applied := gw.Generation

	// Point the Gateway at the second GatewayParameters.
	s.updateGateway(key, func(gw *gwv1.Gateway) { gw.Spec.Infrastructure.ParametersRef.Name = rejected.Name })

	// The verdict is on the new generation and is not a failure, because the parameters
	// are valid. It has the condition set for the earlier generation.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		verdict := s.verdictFor(key)
		require.NotNil(c, verdict, "the deployer should publish its verdict")
		require.Equal(c, applied+1, verdict.ObservedGeneration())
		require.Empty(c, verdict.Err(), "the verdict should not be a failure")
		conds := verdict.Conditions()
		require.Contains(c, conds.OwnedTypes, conditions.KgatewayConditionBootstrapApplied)
		cond := meta.FindStatusCondition(conds.Conditions, conditions.KgatewayConditionBootstrapApplied)
		require.NotNil(c, cond, "the condition should be kept")
		require.Equal(c, metav1.ConditionTrue, cond.Status)
		require.Equal(c, conditions.KgatewayReasonBootstrapApplied, cond.Reason)
		require.Equal(c, applied, cond.ObservedGeneration)
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the deployer's verdict on the new generation")

	// The Deployment was rejected, so it does not have the selector label.
	dep := &appsv1.Deployment{}
	s.Require().NoError(s.client.Get(ctx, key, dep))
	s.NotContains(dep.Spec.Selector.MatchLabels, "example.com/not-on-the-pods", "the API server should have rejected the Deployment")
}

// TestBootstrapOverlayForgottenOnGatewayClassChange tests that the reconciler removes
// its verdict and the managed paths metric of a Gateway that moves to a GatewayClass of
// another controller.
func (s *ControllerSuite) TestBootstrapOverlayForgottenOnGatewayClassChange() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "bootstrap-overlay-class-change", Namespace: defaultNamespace}

	// Create a GatewayClass that another controller manages.
	otherClass := &gwv1.GatewayClass{
		ObjectMeta: metav1.ObjectMeta{Name: "other-controller"},
		Spec:       gwv1.GatewayClassSpec{ControllerName: "example.com/other-controller"},
	}
	s.Require().NoError(s.client.Create(ctx, otherClass))
	s.T().Cleanup(func() { s.NoError(s.client.Delete(ctx, otherClass)) })

	// Create a Gateway whose overlay sets a managed path, so the metric has a series for it.
	s.createGatewayWithOverlay(key, `{"static_resources": {"clusters": [{"name": "xds_cluster", "connect_timeout": "9s"}]}}`)
	s.waitForBootstrapApplied(key, metav1.ConditionTrue, conditions.KgatewayReasonBootstrapManagedPathsOverridden, false)
	s.Equal(1, managedPathSeries(s.T(), key), "the Gateway should have one managed path series")

	// Move the Gateway to the other controller's GatewayClass.
	s.updateGateway(key, func(gw *gwv1.Gateway) { gw.Spec.GatewayClassName = gwv1.ObjectName(otherClass.Name) })

	// The verdict and the series are removed.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		require.Nil(c, s.verdictFor(key), "the verdict should be removed")
		require.Zero(c, managedPathSeries(c, key), "the managed path series should be removed")
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the Gateway's verdict and metric series to be removed")
}

// TestBootstrapOverlayLongError tests that a bootstrap overlay error longer than the API
// server accepts in a condition message or an event note is reported cut, so the status
// update and the event are not rejected.
func (s *ControllerSuite) TestBootstrapOverlayLongError() {
	key := types.NamespacedName{Name: "bootstrap-overlay-long-error", Namespace: defaultNamespace}

	// Create a Gateway whose overlay sets an unknown field. The error names the field,
	// and the name is longer than both limits.
	s.createGatewayWithOverlay(key, `{"`+strings.Repeat("x", 2*maxOverlayErrorLength)+`": {}}`)
	s.waitForBootstrapApplied(key, metav1.ConditionFalse, conditions.KgatewayReasonBootstrapValidationFailed, true)

	// The condition message holds the start of the error and says it was cut.
	msg := s.bootstrapAppliedMessage(key)
	s.Len(msg, maxOverlayErrorLength)
	s.True(strings.HasSuffix(msg, truncatedSuffix), "the message should say it was cut, got %q", msg)

	// The event is recorded, with its note cut to the API server's limit.
	s.waitForGatewayEvent(key, conditions.KgatewayReasonBootstrapValidationFailed, truncatedSuffix)
	clientset, err := kubernetes.NewForConfig(s.env.Config)
	s.Require().NoError(err)
	evts, err := clientset.EventsV1().Events(key.Namespace).List(context.Background(), metav1.ListOptions{})
	s.Require().NoError(err)
	for _, e := range evts.Items {
		if e.Regarding.Name == key.Name && e.Reason == conditions.KgatewayReasonBootstrapValidationFailed {
			s.Len(e.Note, maxEventNoteLength)
			s.True(strings.HasPrefix(e.Note, "Applied no bootstrap overlay: "), "the note should keep its start, got %q", e.Note)
		}
	}
}

// TestBootstrapOverlayNotMountedNote tests a failed overlay on a proxy that does not
// read the generated bootstrap. The condition message ends with a note that says so,
// after the overlay's error, even when that error is cut.
func (s *ControllerSuite) TestBootstrapOverlayNotMountedNote() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "bootstrap-overlay-not-mounted-note", Namespace: defaultNamespace}

	// Create a Gateway whose overlay fails with an error longer than the limit.
	s.createGatewayWithOverlay(key, `{"`+strings.Repeat("x", 2*maxOverlayErrorLength)+`": {}}`)
	s.waitForBootstrapApplied(key, metav1.ConditionFalse, conditions.KgatewayReasonBootstrapValidationFailed, true)
	s.NotContains(s.bootstrapAppliedMessage(key), "does not read the generated bootstrap",
		"the proxy would read the generated bootstrap, so there is no note")

	// Mount another ConfigMap at /etc/envoy.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		gwp := &kgateway.GatewayParameters{}
		require.NoError(c, s.client.Get(ctx, key, gwp))
		gwp.Spec.Kube.DeploymentOverlay = &shared.KubernetesResourceOverlay{Spec: &apiextensionsv1.JSON{Raw: []byte(
			`{"template": {"spec": {"volumes": [{"name": "envoy-config", "configMap": {"name": "my-bootstrap"}}]}}}`)}}
		require.NoError(c, s.client.Update(ctx, gwp))
	}, defaultPollTimeout, 500*time.Millisecond, "timed out updating GatewayParameters")

	// The overlay's failure is still the reason, and the message ends with the note
	// after the cut error.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		msg := s.bootstrapAppliedMessage(key)
		require.Contains(c, msg, truncatedSuffix+" The proxy does not read the generated bootstrap (")
		require.True(c, strings.HasSuffix(msg, "remove the overlay, or fix it before removing that change, to deploy the Gateway's other changes."), "got %q", msg)
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for the not-mounted note")
	s.waitForBootstrapApplied(key, metav1.ConditionFalse, conditions.KgatewayReasonBootstrapValidationFailed, true)
}

// TestBootstrapOverlayRequiresMergeStrategy tests that the API server rejects a
// GatewayParameters bootstrap overlay that leaves out mergeStrategy.
func (s *ControllerSuite) TestBootstrapOverlayRequiresMergeStrategy() {
	// Build a GatewayParameters whose overlay has a value and no mergeStrategy.
	gwp := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "bootstrap-overlay-no-strategy", "namespace": defaultNamespace},
		"spec": map[string]any{"kube": map[string]any{"envoyContainer": map[string]any{"bootstrap": map[string]any{
			"overlay": map[string]any{"value": map[string]any{"stats_flush_interval": "10s"}},
		}}}},
	}}
	gwp.SetGroupVersionKind(wellknown.GatewayParametersGVK)

	// Creating it fails validation and names the missing field.
	err := s.client.Create(context.Background(), gwp)
	s.Require().True(k8serrors.IsInvalid(err), "expected an Invalid error, got %v", err)
	s.ErrorContains(err, "spec.kube.envoyContainer.bootstrap.overlay.mergeStrategy: Required value")
}

// TestGatewayClassStatus tests the Status conditions on GatewayClass
func (s *ControllerSuite) TestGatewayClassStatus() {
	ctx := context.Background()

	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		gc := &gwv1.GatewayClass{}
		err := s.client.Get(ctx, types.NamespacedName{Name: gatewayClassName}, gc)
		require.NoError(c, err, "error getting GatewayClass")

		// Check Accepted condition
		condition := meta.FindStatusCondition(gc.Status.Conditions, string(gwv1.GatewayClassConditionStatusAccepted))
		require.NotNil(c, condition)
		require.Equal(c, metav1.ConditionTrue, condition.Status)
		require.Equal(c, string(gwv1.GatewayClassReasonAccepted), condition.Reason)
		require.Contains(c, condition.Message, reports.GatewayClassAcceptedMessage)
		require.Equal(c, gc.Generation, condition.ObservedGeneration)

		// Check SupportedFeatures
		require.ElementsMatch(c, gc.Status.SupportedFeatures, deployer.GetSupportedFeaturesForStandardGateway(true))
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for GatewayClass to be present")
}

func (s *ControllerSuite) TestMetrics() {
	ctx := context.Background()
	var gw *gwv1.Gateway

	setup := func(t *testing.T) {
		r := require.New(t)
		gw = &gwv1.Gateway{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test",
				Namespace: defaultNamespace,
			},
			Spec: gwv1.GatewaySpec{
				GatewayClassName: gwv1.ObjectName(gatewayClassName),
				Listeners: []gwv1.Listener{{
					Protocol: "HTTP",
					Port:     80,
					AllowedRoutes: &gwv1.AllowedRoutes{
						Namespaces: &gwv1.RouteNamespaces{
							From: new(gwv1.NamespacesFromSame),
						},
					},
					Name: "listener",
				}},
			},
		}
		err := s.client.Create(ctx, gw)
		r.NoError(err)

		// Wait for the Gateway Service to be created
		svc := &corev1.Service{}
		r.EventuallyWithT(func(c *assert.CollectT) {
			err := s.client.Get(ctx, types.NamespacedName{Name: gw.Name, Namespace: gw.Namespace}, svc)
			assert.NoError(c, err, "error getting Gateway Service")
		}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for Gateway Service to be created")

		if !metrics.Active() {
			return
		}

		// Wait for gateway controller to reconcile and record metrics
		// Check that reconciliation metrics have been recorded for the gateway controller
		r.EventuallyWithT(func(c *assert.CollectT) {
			gathered := metricstest.MustGatherMetrics(c)
			require.Greater(c, gathered.MetricLength("kgateway_controller_reconciliations_total"), 0)
		}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for Gateway controller metrics to be recorded")

		probs, err := metricstest.GatherAndLint()
		r.NoError(err)
		r.Empty(probs)
	}

	s.Run("metrics generation", func() {
		t := s.T()
		t.Cleanup(func() {
			err := s.client.Delete(ctx, gw)
			assert.NoError(t, err)
		})

		// Set up the Gateway
		setup(t)

		gathered := metricstest.MustGatherMetricsContext(ctx, t,
			"kgateway_controller_reconciliations_total")

		gathered.AssertMetricsInclude("kgateway_controller_reconciliations_total", []metricstest.ExpectMetric{
			&metricstest.ExpectedMetricValueTest{
				Labels: []metrics.Label{
					{Name: "controller", Value: "gateway"},
					{Name: "result", Value: "success"},
				},
				Test: metricstest.GreaterOrEqual(1),
			},
			&metricstest.ExpectedMetricValueTest{
				Labels: []metrics.Label{
					{Name: "controller", Value: "gatewayclass"},
					{Name: "result", Value: "success"},
				},
				Test: metricstest.GreaterOrEqual(1),
			},
		})
		gathered.AssertMetricsLabelsInclude("kgateway_controller_reconciliations_total", [][]metrics.Label{{
			{Name: "controller", Value: "gateway"},
			{Name: "result", Value: "success"},
		}})
	})

	s.Run("metrics disabled", func() {
		t := s.T()
		metrics.SetActive(false)
		oldRegistry := metrics.Registry()
		metrics.SetRegistry(false, metrics.NewRegistry())

		t.Cleanup(func() {
			metrics.SetActive(true)
			metrics.SetRegistry(false, oldRegistry)

			err := s.client.Delete(ctx, gw)
			assert.NoError(t, err)
		})

		// Set up the Gateway
		setup(t)

		gathered := metricstest.MustGatherMetrics(t)
		gathered.AssertMetricNotExists("kgateway_controller_reconciliations_total")
	})
}

// TestGatewayClass tests the GatewayClass controller
func (s *ControllerSuite) TestGatewayClass() {
	ctx := context.Background()

	s.Run("default GatewayClasses should be created", func() {
		t := s.T()
		r := require.New(t)

		for _, gwClass := range gwClasses {
			gc := &gwv1.GatewayClass{}
			r.EventuallyWithTf(func(c *assert.CollectT) {
				err := s.client.Get(ctx, types.NamespacedName{Name: gwClass}, gc)
				assert.NoError(c, err)
			}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for GatewayClass %s to be created", gwClass)
		}
	})

	s.Run("GatewayClass owned by external controller should not be mutated", func() {
		t := s.T()
		externalController := gwv1.GatewayController("external.controller/name")
		externalGC := &gwv1.GatewayClass{
			ObjectMeta: metav1.ObjectMeta{
				Name: "other-controller",
			},
			Spec: gwv1.GatewayClassSpec{
				ControllerName: externalController,
			},
		}
		t.Cleanup(func() {
			err := s.client.Delete(ctx, externalGC)
			assert.NoError(t, err)
		})

		r := require.New(t)
		err := s.client.Create(ctx, externalGC)
		r.NoError(err)

		// Verify our GatewayClasses are created with correct controller
		for _, gwClass := range gwClasses {
			gc := &gwv1.GatewayClass{}
			r.EventuallyWithTf(func(c *assert.CollectT) {
				err := s.client.Get(ctx, types.NamespacedName{Name: gwClass}, gc)
				assert.NoError(c, err)
				assert.Equal(c, gwv1.GatewayController(gwClassToController[gwClass]), gc.Spec.ControllerName)
			}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for GatewayClass %s to be created", gwClass)
		}
		// Verify the external GatewayClass is unaffected
		err = s.client.Get(ctx, types.NamespacedName{Name: externalGC.Name}, externalGC)
		r.NoError(err)
		r.Equal(externalController, externalGC.Spec.ControllerName)
	})

	s.Run("default GatewayClasses should be recreated on deletion", func() {
		t := s.T()
		r := require.New(t)

		for _, gwClass := range gwClasses {
			originalGC := &gwv1.GatewayClass{}
			r.EventuallyWithTf(func(c *assert.CollectT) {
				err := s.client.Get(ctx, types.NamespacedName{Name: gwClass}, originalGC)
				assert.NoError(c, err)
			}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for GatewayClass %s to be created", gwClass)

			// Delete the GatewayClass
			err := s.client.Delete(ctx, &gwv1.GatewayClass{ObjectMeta: metav1.ObjectMeta{Name: gwClass}})
			r.NoError(err)
			// Verify it is recreated
			r.EventuallyWithTf(func(c *assert.CollectT) {
				newGC := &gwv1.GatewayClass{}
				err := s.client.Get(ctx, types.NamespacedName{Name: gwClass}, newGC)
				assert.NoError(c, err)
				assert.NotEqual(c, newGC.UID, originalGC.UID, "expected GatewayClass to be recreated")
			}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for GatewayClass %s to be recreated", gwClass)
		}
	})

	s.Run("default GatewayClass managed fields should be restored and user fields kept when it is updated", func() {
		t := s.T()
		r := require.New(t)
		gwc := &gwv1.GatewayClass{}

		// Wait for default GatewayClass to be created
		r.EventuallyWithTf(func(c *assert.CollectT) {
			err := s.client.Get(ctx, types.NamespacedName{Name: gatewayClassName}, gwc)
			assert.NoError(c, err)
		}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for GatewayClass %s to be created", gatewayClassName)

		// Update a field the controller manages (description) and one it does not (a user annotation)
		original := gwc.DeepCopy()
		userAnnotation := "example.com/user-annotation"
		if gwc.Annotations == nil {
			gwc.Annotations = map[string]string{}
		}
		gwc.Annotations[userAnnotation] = "kept"
		gwc.Spec.Description = new("updated description")
		err := s.client.Patch(ctx, gwc, client.MergeFrom(original))
		r.NoError(err)

		// The generation bump makes the controller re-apply its desired spec via SSA, which restores
		// the description. Waiting for that proves the re-apply ran, so the user annotation must have survived it.
		r.EventuallyWithTf(func(c *assert.CollectT) {
			err := s.client.Get(ctx, types.NamespacedName{Name: gatewayClassName}, gwc)
			assert.NoError(c, err)
			assert.NotNil(c, gwc.Spec.Description)
			assert.Equal(c, "default GatewayClass", *gwc.Spec.Description)
			assert.Equal(c, "kept", gwc.Annotations[userAnnotation])
		}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for GatewayClass %s", gatewayClassName)
	})

	s.Run("default GatewayClass ParametersRef should be restored when changed", func() {
		t := s.T()
		r := require.New(t)
		gwc := &gwv1.GatewayClass{}

		// Wait for selfManagedGatewayClass to be created
		r.EventuallyWithTf(func(c *assert.CollectT) {
			err := s.client.Get(ctx, types.NamespacedName{Name: selfManagedGatewayClassName}, gwc)
			assert.NoError(c, err)
			assert.NotNil(c, gwc.Spec.ParametersRef, "expected ParametersRef to be set")
		}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for GatewayClass %s to be created", selfManagedGatewayClassName)

		// Store the original ParametersRef
		original := gwc.DeepCopy()

		// Change ParametersRef to something different
		gwc.Spec.ParametersRef = &gwv1.ParametersReference{
			Group:     "different.group",
			Kind:      "DifferentKind",
			Name:      "different-params",
			Namespace: new(gwv1.Namespace("different-namespace")),
		}
		err := s.client.Patch(ctx, gwc, client.MergeFrom(original))
		r.NoError(err)

		// Verify ParametersRef is restored to original value
		r.EventuallyWithTf(func(c *assert.CollectT) {
			err := s.client.Get(ctx, types.NamespacedName{Name: selfManagedGatewayClassName}, gwc)
			assert.NoError(c, err)
			assert.NotNil(c, gwc.Spec.ParametersRef, "expected ParametersRef to be set")
			originalParamsRef := original.Spec.ParametersRef
			assert.Equal(c, originalParamsRef.Group, gwc.Spec.ParametersRef.Group, "ParametersRef.Group should be restored")
			assert.Equal(c, originalParamsRef.Kind, gwc.Spec.ParametersRef.Kind, "ParametersRef.Kind should be restored")
			assert.Equal(c, originalParamsRef.Name, gwc.Spec.ParametersRef.Name, "ParametersRef.Name should be restored")
			if originalParamsRef.Namespace != nil {
				assert.NotNil(c, gwc.Spec.ParametersRef.Namespace, "ParametersRef.Namespace should be set")
				assert.Equal(c, *originalParamsRef.Namespace, *gwc.Spec.ParametersRef.Namespace, "ParametersRef.Namespace should be restored")
			}
		}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for ParametersRef to be restored for GatewayClass %s", selfManagedGatewayClassName)
	})
}

//
// Add test helpers below. All suite tests should be placed together above
//

// createGatewayWithOverlay creates a Gateway and the GatewayParameters it uses, both
// named by key. The GatewayParameters have the given bootstrap overlay. Both are
// deleted when the test ends.
func (s *ControllerSuite) createGatewayWithOverlay(key types.NamespacedName, overlayJSON string) {
	ctx := context.Background()

	// Build the GatewayParameters and the Gateway.
	gwp := &kgateway.GatewayParameters{
		ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
		Spec: kgateway.GatewayParametersSpec{
			Kube: &kgateway.KubernetesProxyConfig{
				EnvoyContainer: &kgateway.EnvoyContainer{Bootstrap: &kgateway.EnvoyBootstrap{}},
			},
		},
	}
	setBootstrapOverlay(gwp, overlayJSON)
	gw := &gwv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
		Spec: gwv1.GatewaySpec{
			GatewayClassName: gwv1.ObjectName(gatewayClassName),
			Infrastructure: &gwv1.GatewayInfrastructure{
				ParametersRef: &gwv1.LocalParametersReference{
					Group: kgateway.GroupName,
					Kind:  gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
					Name:  gwp.Name,
				},
			},
			Listeners: []gwv1.Listener{{
				Name:     "listener",
				Protocol: "HTTP",
				Port:     80,
			}},
		},
	}

	// Create them, and delete them when the test ends.
	s.T().Cleanup(func() {
		s.NoError(s.client.Delete(ctx, gw))
		s.NoError(s.client.Delete(ctx, gwp))
	})
	s.Require().NoError(s.client.Create(ctx, gwp))
	s.Require().NoError(s.client.Create(ctx, gw))
}

// updateGateway applies edit to the Gateway named by key and updates it, retrying on a conflict.
func (s *ControllerSuite) updateGateway(key types.NamespacedName, edit func(gw *gwv1.Gateway)) {
	ctx := context.Background()
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		gw := &gwv1.Gateway{}
		require.NoError(c, s.client.Get(ctx, key, gw))
		edit(gw)
		require.NoError(c, s.client.Update(ctx, gw))
	}, defaultPollTimeout, 500*time.Millisecond, "timed out updating Gateway")
}

// updateOverlay replaces the bootstrap overlay of the GatewayParameters named by key.
// An empty overlayJSON removes the overlay.
func (s *ControllerSuite) updateOverlay(key types.NamespacedName, overlayJSON string) {
	ctx := context.Background()
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		gwp := &kgateway.GatewayParameters{}
		require.NoError(c, s.client.Get(ctx, key, gwp))
		setBootstrapOverlay(gwp, overlayJSON)
		require.NoError(c, s.client.Update(ctx, gwp))
	}, defaultPollTimeout, 500*time.Millisecond, "timed out updating GatewayParameters")
}

// waitForBootstrapApplied waits until the deployer's verdict on the current generation of
// the Gateway named by key has both of these:
//   - The kgateway.dev/BootstrapApplied condition with status and reason. When status is
//     empty, the verdict removes the condition.
//   - A failure on the parameters when invalidParameters is set, and no failure otherwise.
//     The status writer reports a failure as Accepted=False/InvalidParameters.
//
// This suite does not run the status writer, so it checks the verdict. It also checks that
// the Gateway reconciler does not write the condition on the Gateway itself.
func (s *ControllerSuite) waitForBootstrapApplied(key types.NamespacedName, status metav1.ConditionStatus, reason string, invalidParameters bool) {
	ctx := context.Background()
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		gw := &gwv1.Gateway{}
		require.NoError(c, s.client.Get(ctx, key, gw))
		require.Nil(c, meta.FindStatusCondition(gw.Status.Conditions, conditions.KgatewayConditionBootstrapApplied),
			"only the status writer sets %s on the Gateway", conditions.KgatewayConditionBootstrapApplied)

		// Find the verdict on the current generation.
		verdict := s.verdictFor(key)
		require.NotNil(c, verdict, "the deployer should publish its verdict")
		require.Equal(c, gw.Generation, verdict.ObservedGeneration())

		// Check the bootstrap condition.
		conds := verdict.Conditions()
		require.Contains(c, conds.OwnedTypes, conditions.KgatewayConditionBootstrapApplied)
		cond := meta.FindStatusCondition(conds.Conditions, conditions.KgatewayConditionBootstrapApplied)
		if status == "" {
			require.Nil(c, cond, "expected no %s condition", conditions.KgatewayConditionBootstrapApplied)
		} else {
			require.NotNil(c, cond)
			require.Equal(c, status, cond.Status)
			require.Equal(c, reason, cond.Reason)
			require.Equal(c, gw.Generation, cond.ObservedGeneration)
		}

		// Check whether the deployer rejects the Gateway's parameters.
		if invalidParameters {
			require.NotEmpty(c, verdict.Err(), "the verdict should be a failure")
		} else {
			require.Empty(c, verdict.Err(), "the verdict should not be a failure")
		}
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for %s=%s/%s", conditions.KgatewayConditionBootstrapApplied, status, reason)
}

// waitForGatewayEvent waits until the Gateway named by key has a Warning event with
// reason whose note contains noteSubstring.
func (s *ControllerSuite) waitForGatewayEvent(key types.NamespacedName, reason, noteSubstring string) {
	ctx := context.Background()
	clientset, err := kubernetes.NewForConfig(s.env.Config)
	s.Require().NoError(err)

	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		// List the namespace's events.
		evts, err := clientset.EventsV1().Events(key.Namespace).List(ctx, metav1.ListOptions{})
		require.NoError(c, err)

		// Find one for the Gateway with the reason and note.
		found := slices.ContainsFunc(evts.Items, func(e eventsv1.Event) bool {
			return e.Regarding.Kind == wellknown.GatewayKind && e.Regarding.Name == key.Name &&
				e.Type == corev1.EventTypeWarning && e.Reason == reason && strings.Contains(e.Note, noteSubstring)
		})
		require.True(c, found, "no Warning event %s containing %q for Gateway %s", reason, noteSubstring, key)
	}, defaultPollTimeout, 500*time.Millisecond, "timed out waiting for event %s on Gateway %s", reason, key)
}

// gatewayEvents returns the events with reason that are recorded on the Gateway named by key.
func (s *ControllerSuite) gatewayEvents(key types.NamespacedName, reason string) []eventsv1.Event {
	// List the namespace's events.
	clientset, err := kubernetes.NewForConfig(s.env.Config)
	s.Require().NoError(err)
	evts, err := clientset.EventsV1().Events(key.Namespace).List(context.Background(), metav1.ListOptions{})
	s.Require().NoError(err)

	// Keep the ones for the Gateway with the reason.
	var recorded []eventsv1.Event
	for _, e := range evts.Items {
		if e.Regarding.Name == key.Name && e.Reason == reason {
			recorded = append(recorded, e)
		}
	}
	return recorded
}

// managedPathSeries returns the number of series that the bootstrap overlay managed paths
// metric has for the Gateway named by key.
func managedPathSeries(t require.TestingT, key types.NamespacedName) int {
	families, err := metrics.Registry().Gather()
	require.NoError(t, err)

	count := 0
	for _, family := range families {
		if family.GetName() != "kgateway_controller_bootstrap_overlay_managed_paths" {
			continue
		}
		for _, series := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range series.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["namespace"] == key.Namespace && labels["name"] == key.Name {
				count++
			}
		}
	}
	return count
}

// setBootstrapOverlay sets the bootstrap overlay of gwp. An empty overlayJSON removes it.
func setBootstrapOverlay(gwp *kgateway.GatewayParameters, overlayJSON string) {
	gwp.Spec.Kube.EnvoyContainer.Bootstrap.Overlay = nil
	if overlayJSON != "" {
		gwp.Spec.Kube.EnvoyContainer.Bootstrap.Overlay = &kgateway.BootstrapOverlay{
			MergeStrategy: kgateway.BootstrapMergeStrategyStructuredMerge,
			Value:         apiextensionsv1.JSON{Raw: []byte(overlayJSON)},
		}
	}
}

type fakeDiscoveryNamespaceFilter struct{}

func (f fakeDiscoveryNamespaceFilter) Filter(obj any) bool {
	// this is a fake filter, so we just return true
	return true
}

func (f fakeDiscoveryNamespaceFilter) AddHandler(func(selected, deselected istiosets.String)) {}

func generateKubeconfig(restconfig *rest.Config) (string, error) {
	clusters := make(map[string]*clientcmdapi.Cluster)
	authinfos := make(map[string]*clientcmdapi.AuthInfo)
	contexts := make(map[string]*clientcmdapi.Context)

	clusterName := "cluster"
	clusters[clusterName] = &clientcmdapi.Cluster{
		Server:                   restconfig.Host,
		CertificateAuthorityData: restconfig.CAData,
	}
	authinfos[clusterName] = &clientcmdapi.AuthInfo{
		ClientKeyData:         restconfig.KeyData,
		ClientCertificateData: restconfig.CertData,
	}
	contexts[clusterName] = &clientcmdapi.Context{
		Cluster:   clusterName,
		Namespace: "default",
		AuthInfo:  clusterName,
	}

	clientConfig := clientcmdapi.Config{
		Kind:           "Config",
		APIVersion:     "v1",
		Clusters:       clusters,
		Contexts:       contexts,
		CurrentContext: "cluster",
		AuthInfos:      authinfos,
	}
	// create temp file
	tmpfile, err := os.CreateTemp("", "kgw*_controller_test_kubeconfig.yaml")
	if err != nil {
		return "", fmt.Errorf("error creating tmp kubeconfig file: %w", err)
	}
	tmpfile.Close()
	err = clientcmd.WriteToFile(clientConfig, tmpfile.Name())
	if err != nil {
		return "", fmt.Errorf("error writing kubeconfig file: %w", err)
	}
	return tmpfile.Name(), nil
}

func (s *ControllerSuite) startController(
	ctx context.Context,
	cfg *rest.Config,
	scheme *runtime.Scheme,
	env *envtest.Environment,
) error {
	kubeClient, err := apiclient.New(cfg)
	if err != nil {
		return err
	}

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme: scheme,
		WebhookServer: webhook.NewServer(webhook.Options{
			Host:    env.WebhookInstallOptions.LocalServingHost,
			Port:    env.WebhookInstallOptions.LocalServingPort,
			CertDir: env.WebhookInstallOptions.LocalServingCertDir,
		}),
		Controller: config.Controller{
			// see https://github.com/kubernetes-sigs/controller-runtime/issues/2937
			// in short, our tests reuse the same name (reasonably so) and the controller-runtime
			// package does not reset the stack of controller names between tests, so we disable
			// the name validation here.
			SkipNameValidation: new(true),
		},
		Metrics: metricsserver.Options{
			BindAddress: "0",
		},
	})
	if err != nil {
		return err
	}

	if err := s.client.Create(ctx, &kgateway.GatewayParameters{
		ObjectMeta: metav1.ObjectMeta{
			Name:      selfManagedGatewayClassName,
			Namespace: "default",
		},
		Spec: kgateway.GatewayParametersSpec{
			SelfManaged: &kgateway.SelfManagedGateway{},
		},
	}); client.IgnoreAlreadyExists(err) != nil {
		return err
	}

	commonCols, err := newCommonCols(ctx, kubeClient)
	if err != nil {
		return err
	}
	s.paramsStatus = reports.NewGatewayParametersStatus()

	gwCfg := GatewayConfig{
		Client:         kubeClient,
		Mgr:            mgr,
		ControllerName: gatewayControllerName,
		ImageInfo: &deployer.ImageInfo{
			Registry: "ghcr.io/kgateway-dev",
			Tag:      "latest",
		},
		DiscoveryNamespaceFilter: fakeDiscoveryNamespaceFilter{},
		CommonCollections:        commonCols,
		GatewayParametersStatus:  s.paramsStatus,
	}

	supportedFeatures := deployer.GetSupportedFeaturesForStandardGateway(true)
	classConfigs := map[string]*deployer.GatewayClassInfo{
		altGatewayClassName: {
			Description:       "alt GatewayClass",
			ControllerName:    gwClassToController[altGatewayClassName],
			SupportedFeatures: supportedFeatures,
		},
		gatewayClassName: {
			Description:       "default GatewayClass",
			ControllerName:    gwClassToController[gatewayClassName],
			SupportedFeatures: supportedFeatures,
		},
		selfManagedGatewayClassName: {
			Description:    "self-managed GatewayClass",
			ControllerName: gwClassToController[selfManagedGatewayClassName],
			ParametersRef: &gwv1.ParametersReference{
				Group:     gwv1.Group(wellknown.GatewayParametersGVK.Group),
				Kind:      gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
				Name:      selfManagedGatewayClassName,
				Namespace: new(gwv1.Namespace("default")),
			},
			SupportedFeatures: supportedFeatures,
		},
	}

	if err := NewBaseGatewayController(ctx, gwCfg, classConfigs, nil, nil); err != nil {
		return err
	}
	kubeClient.RunAndWait(ctx.Done())

	s.kubeconfigPath, err = generateKubeconfig(cfg)
	if err != nil {
		return err
	}

	s.managerErr = make(chan error, 1)
	go func() {
		defer close(s.managerErr)
		mgr.GetLogger().Info("starting manager", "kubeconfig", s.kubeconfigPath)
		s.managerErr <- mgr.Start(ctx)
	}()

	// Wait for manager to be ready by checking if we can list GatewayClasses
	// This ensures the controller is fully started before tests run
	s.EventuallyWithT(func(c *assert.CollectT) {
		var gcList gwv1.GatewayClassList
		err := s.client.List(ctx, &gcList)
		assert.NoError(c, err, assert.NoError)
	}, defaultPollTimeout, 250*time.Millisecond, "timed out waiting for Manager to be ready")
	select {
	case err := <-s.managerErr:
		if err != nil {
			return fmt.Errorf("controller-manager exited before it was ready: %w", err)
		}
		return errors.New("controller-manager exited before it was ready")
	default:
	}

	return nil
}

func newCommonCols(ctx context.Context, kubeClient apiclient.Client) (*collections.CommonCollections, error) {
	krtopts := krtutil.NewKrtOptions(ctx.Done(), nil)

	settings, err := apisettings.BuildSettings()
	if err != nil {
		return nil, fmt.Errorf("error building Settings: %w", err)
	}
	commoncol, err := collections.NewCommonCollections(ctx, krtopts, kubeClient, gatewayControllerName, *settings)
	if err != nil {
		return nil, fmt.Errorf("error building CommonCollections: %w", err)
	}

	plugins := registry.Plugins(ctx, commoncol, *settings, nil)
	plugins = append(plugins, krtcollections.NewBuiltinPlugin(ctx))
	extensions := registry.MergePlugins(plugins...)

	commoncol.InitPlugins(ctx, extensions, *settings)
	return commoncol, nil
}
