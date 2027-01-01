package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	istiosets "istio.io/istio/pkg/util/sets"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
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

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	"github.com/kgateway-dev/kgateway/v2/pkg/deployer"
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
	deployStatus    *reports.GatewayDeployStatus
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
	s.Require().NoError(policyv1.AddToScheme(scheme))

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

// deployVerdictFor reads the deployer's apply verdict for gw from the status contributions it publishes.
func (s *ControllerSuite) deployVerdictFor(gw types.NamespacedName) *reports.GatewayDeployReport {
	for _, contribution := range s.deployStatus.Contributions().List() {
		if contribution.Target.NamespacedName == gw && contribution.GatewayDeploy != nil {
			return contribution.GatewayDeploy
		}
	}
	return nil
}

// TestRejectedServiceApplyContinuesAndReportsDeployStatus verifies that when the API server
// rejects applying a Gateway's proxy Service (e.g. an immutable field change), the deployer
// still updates the proxy Deployment, prunes removed resources, keeps Gateway status addresses
// updated, publishes a failed deploy verdict naming the Service, and clears it on recovery.
func (s *ControllerSuite) TestRejectedServiceApplyContinuesAndReportsDeployStatus() {
	ctx := context.Background()
	gwp := &kgateway.GatewayParameters{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "service-apply-err-gwp",
			Namespace: defaultNamespace,
		},
		Spec: kgateway.GatewayParametersSpec{
			Kube: &kgateway.KubernetesProxyConfig{
				Deployment: &kgateway.ProxyDeployment{
					Replicas: new(int32(1)),
				},
				Service: &kgateway.Service{
					Type: new(corev1.ServiceTypeClusterIP),
				},
				GatewayParametersOverlays: kgateway.GatewayParametersOverlays{
					PodDisruptionBudget: &shared.KubernetesResourceOverlay{},
				},
			},
		},
	}
	gw := &gwv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "service-apply-err-gw",
			Namespace: defaultNamespace,
		},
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
				Name:     "http",
				Protocol: gwv1.HTTPProtocolType,
				Port:     80,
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
	gwpNN := types.NamespacedName{Name: gwp.Name, Namespace: gwp.Namespace}

	// Wait for the initial proxy resources, Gateway address, and clean deploy verdict.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		var dep appsv1.Deployment
		require.NoError(c, s.client.Get(ctx, nn, &dep))
		require.NotNil(c, dep.Spec.Replicas)
		require.Equal(c, int32(1), *dep.Spec.Replicas)

		var pdb policyv1.PodDisruptionBudget
		require.NoError(c, s.client.Get(ctx, nn, &pdb))

		var curGW gwv1.Gateway
		require.NoError(c, s.client.Get(ctx, nn, &curGW))
		require.NotEmpty(c, curGW.Status.Addresses)

		verdict := s.deployVerdictFor(nn)
		require.NotNil(c, verdict)
		require.Empty(c, verdict.Err())
	}, defaultPollTimeout, 200*time.Millisecond, "initial Gateway deploy should succeed")

	// Request an immutable Service ipFamilies change alongside a Deployment replica bump
	// and PDB removal.
	s.Require().NoError(retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur kgateway.GatewayParameters
		if err := s.client.Get(ctx, gwpNN, &cur); err != nil {
			return err
		}
		cur.Spec.Kube.Service.IPFamilies = []corev1.IPFamily{corev1.IPv6Protocol}
		cur.Spec.Kube.Deployment.Replicas = new(int32(2))
		cur.Spec.Kube.PodDisruptionBudget = nil
		return s.client.Update(ctx, &cur)
	}))

	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		// Deployment must still be updated despite the rejected Service apply.
		var dep appsv1.Deployment
		require.NoError(c, s.client.Get(ctx, nn, &dep))
		require.NotNil(c, dep.Spec.Replicas)
		require.Equal(c, int32(2), *dep.Spec.Replicas)

		// Removed PDB must still be pruned.
		var pdb policyv1.PodDisruptionBudget
		err := s.client.Get(ctx, nn, &pdb)
		require.True(c, k8serrors.IsNotFound(err), "removed PDB should be pruned, got err=%v", err)

		// Failed deploy verdict must name the Service and API server rejection.
		verdict := s.deployVerdictFor(nn)
		require.NotNil(c, verdict)
		require.Contains(c, verdict.Err(), "Kind=Service")
		require.Contains(c, verdict.Err(), gw.Name)
	}, defaultPollTimeout, 200*time.Millisecond, "rejected Service apply should not block Deployment/pruning and should publish deploy error")

	// Revert the rejected Service change and verify the deploy verdict clears.
	s.Require().NoError(retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur kgateway.GatewayParameters
		if err := s.client.Get(ctx, gwpNN, &cur); err != nil {
			return err
		}
		cur.Spec.Kube.Service.IPFamilies = nil
		return s.client.Update(ctx, &cur)
	}))

	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		verdict := s.deployVerdictFor(nn)
		require.NotNil(c, verdict)
		require.Empty(c, verdict.Err(), "reverting the invalid Service change should clear the deploy error")
	}, defaultPollTimeout, 200*time.Millisecond, "deploy verdict should clear once Service apply succeeds")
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
	s.deployStatus = reports.NewGatewayDeployStatus()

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
		GatewayDeployStatus:      s.deployStatus,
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
