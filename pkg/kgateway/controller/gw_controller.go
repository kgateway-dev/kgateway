package controller

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"unicode/utf8"

	"istio.io/istio/pkg/config/schema/gvk"
	"istio.io/istio/pkg/config/schema/gvr"
	"istio.io/istio/pkg/kube"
	"istio.io/istio/pkg/kube/controllers"
	"istio.io/istio/pkg/kube/kclient"
	"istio.io/istio/pkg/kube/krt"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/events"
	utilretry "k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/conditions"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/deployer"
	internaldeployer "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/deployer"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/logging"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils"
)

const (
	GatewayAutoDeployAnnotationKey = "gateway.kgateway.dev/auto-deploy"

	// maxEventNoteLength is the API server's limit, in bytes, on the note of an
	// events.k8s.io event.
	maxEventNoteLength = 1024
	// maxConditionMessageLength is the API server's limit, in characters, on a
	// condition message.
	maxConditionMessageLength = 32768
	// maxOverlayErrorLength is the most bytes of a bootstrap overlay error that a
	// condition message includes. Envoy's error names the rejected field first, and
	// can then include the whole rejected message.
	maxOverlayErrorLength = 4096
	// truncatedSuffix is appended to a text that truncateText shortens.
	truncatedSuffix = " ... (truncated; the controller log has the full text)"
)

var logger = logging.New("gateway-controller")

var _ manager.LeaderElectionRunnable = (*gatewayReconciler)(nil)

type gatewayReconciler struct {
	ctx            context.Context
	deployer       *deployer.Deployer
	gwParams       *internaldeployer.GatewayParameters
	scheme         *runtime.Scheme
	controllerName string

	gwClient         kclient.Client[*gwv1.Gateway]
	gwClassClient    kclient.Client[*gwv1.GatewayClass]
	gwParamClient    kclient.Client[*kgateway.GatewayParameters]
	nsClient         kclient.Client[*corev1.Namespace]
	svcClient        kclient.Client[*corev1.Service]
	deploymentClient kclient.Client[*appsv1.Deployment]
	svcAccountClient kclient.Client[*corev1.ServiceAccount]
	configMapClient  kclient.Client[*corev1.ConfigMap]

	controllerExtension pluginsdk.GatewayControllerExtension

	// recorder records the events the deployer reports on Gateways.
	recorder events.EventRecorder

	// runningBootstraps holds the bootstrap revisions that each Gateway's proxy pods
	// run. The deployer keeps these revisions in the generated ConfigMap. It is nil
	// when the GatewayIndex does not provide it.
	runningBootstraps krt.Collection[krtcollections.GatewayRunningBootstraps]

	// paramsStatus is where Reconcile reports whether each Gateway's objects could be built
	// from its parameters, and the other conditions the deployer reports, such as
	// kgateway.dev/BootstrapApplied. The Gateway status writer turns a failure into
	// Accepted=False/InvalidParameters and sets the other conditions. This controller never
	// writes a Gateway condition itself.
	paramsStatus *reports.GatewayParametersStatus

	queue controllers.Queue
}

func NewGatewayReconciler(
	cfg GatewayConfig,
	deployer *deployer.Deployer,
	gwParams *internaldeployer.GatewayParameters,
	controllerExtension pluginsdk.GatewayControllerExtension,
) *gatewayReconciler {
	filter := kclient.Filter{ObjectFilter: cfg.Client.ObjectFilter()}
	r := &gatewayReconciler{
		deployer:            deployer,
		gwParams:            gwParams,
		scheme:              cfg.Mgr.GetScheme(),
		controllerName:      cfg.ControllerName,
		controllerExtension: controllerExtension,
		recorder:            cfg.Mgr.GetEventRecorder(cfg.ControllerName),

		gwClient:         kclient.NewFilteredDelayed[*gwv1.Gateway](cfg.Client, gvr.KubernetesGateway, filter),
		gwClassClient:    kclient.NewFilteredDelayed[*gwv1.GatewayClass](cfg.Client, gvr.GatewayClass, filter),
		nsClient:         kclient.NewFiltered[*corev1.Namespace](cfg.Client, filter),
		svcClient:        kclient.NewFiltered[*corev1.Service](cfg.Client, filter),
		deploymentClient: kclient.NewFiltered[*appsv1.Deployment](cfg.Client, filter),
		svcAccountClient: kclient.NewFiltered[*corev1.ServiceAccount](cfg.Client, filter),
		configMapClient:  kclient.NewFiltered[*corev1.ConfigMap](cfg.Client, filter),
	}

	// Reuse the parameter client from the deployer to avoid duplicate watches.
	r.gwParamClient = gwParams.GetGatewayParametersClient()

	r.queue = controllers.NewQueue("GatewayController", controllers.WithReconciler(r.Reconcile), controllers.WithMaxAttempts(math.MaxInt), controllers.WithRateLimiter(rateLimiter))
	r.paramsStatus = cfg.GatewayParametersStatus

	// Gateway event handler
	r.gwClient.AddEventHandler(
		controllers.FromEventHandler(func(o controllers.Event) {
			switch o.Event {
			case controllers.EventAdd:
				logger.Debug("reconciling Gateway due to add event", "ref", kubeutils.NamespacedNameFrom(o.New))
				r.queue.AddObject(o.New)
			case controllers.EventUpdate:
				if o.New.GetGeneration() != o.Old.GetGeneration() {
					logger.Debug("reconciling Gateway due to generation change", "ref", kubeutils.NamespacedNameFrom(o.New))
					r.queue.AddObject(o.New)
					break
				}
				// TODO: check if we want to reconcile when labels change
				if !maps.Equal(o.New.GetAnnotations(), o.Old.GetAnnotations()) {
					logger.Debug("reconciling Gateway due to annotation change", "ref", kubeutils.NamespacedNameFrom(o.New))
					r.queue.AddObject(o.New)
					break
				}
				logger.Debug("skip reconciling Gateway with no relevant changes", "ref", kubeutils.NamespacedNameFrom(o.New))
			case controllers.EventDelete:
				logger.Debug("reconciling Gateway due to delete event", "ref", kubeutils.NamespacedNameFrom(o.Old))
				r.queue.AddObject(o.Old)
			}
		}))

	// GatewayClass event handler
	r.gwClassClient.AddEventHandler(controllers.ObjectHandler(func(o controllers.Object) {
		gwClass, ok := o.(*gwv1.GatewayClass)
		if !ok {
			// should not happen
			logger.Error("got unexpected type instead of GatewayClass", "kind", o.GetObjectKind())
			return
		}
		// If this GatewayClass is not ours, ignore it
		if gwClass.Spec.ControllerName != gwv1.GatewayController(r.controllerName) || wellknown.IsRetiredWaypointClass(gwClass) {
			return
		}
		for _, g := range r.gwClient.List(metav1.NamespaceAll, labels.Everything()) {
			if string(g.Spec.GatewayClassName) == o.GetName() {
				logger.Debug("reconciling Gateway due to GatewayClass change",
					"ref", kubeutils.NamespacedNameFrom(g), "gwclass", kubeutils.NamespacedNameFrom(gwClass))
				r.queue.AddObject(g)
			}
		}
	}))

	// GatewayParameters event handler
	gatewaysByParamsRef := kclient.CreateIndex(r.gwClient, "parametersRef", func(o *gwv1.Gateway) []types.NamespacedName {
		p := fetchGatewaysByParametersRef(o)
		if p == nil {
			return nil
		}
		return []types.NamespacedName{*p}
	})
	gatewaysByClass := kclient.CreateIndex(r.gwClient, "gatewayClass", func(o *gwv1.Gateway) []types.NamespacedName {
		p := fetchGatewaysByGatewayClass(o)
		return []types.NamespacedName{p}
	})
	// gwParamEventHandler is a handler that reconciles Gateways based on GatewayParameters changes
	gwParamEventHandler := controllers.ObjectHandler(func(o controllers.Object) {
		gwpName := o.GetName()
		gwpNamespace := o.GetNamespace()

		// 1. Look up Gateways directly using this GatewayParameters object (via spec.infrastructure.parametersRef)
		gateways := gatewaysByParamsRef.Lookup(types.NamespacedName{Namespace: gwpNamespace, Name: gwpName})
		for _, gw := range gateways {
			logger.Debug("reconciling Gateway due to GatewayParameters change",
				"ref", kubeutils.NamespacedNameFrom(gw), "gwparam", types.NamespacedName{Namespace: gwpNamespace, Name: gwpName})
			r.queue.AddObject(gw)
		}

		// 2. Look up GatewayClasses using this GatewayParameters object (via spec.parametersRef)
		gwClasses := r.gwClassClient.List(metav1.NamespaceAll, labels.Everything())
		// For each GatewayClass that references this parameter, find all Gateways using that class
		for _, gc := range gwClasses {
			// Only process GatewayClasses managed by our controller
			if gc.Spec.ControllerName != gwv1.GatewayController(r.controllerName) || wellknown.IsRetiredWaypointClass(gc) {
				continue
			}
			if gc.Spec.ParametersRef != nil &&
				gc.Spec.ParametersRef.Name == gwpName &&
				gc.Spec.ParametersRef.Namespace != nil && string(*gc.Spec.ParametersRef.Namespace) == gwpNamespace {
				// This GatewayClass references our GatewayParameters, find all Gateways using this class
				gateways := gatewaysByClass.Lookup(types.NamespacedName{Name: gc.Name})
				for _, gw := range gateways {
					logger.Debug("reconciling Gateway due to GatewayParameters change via GatewayClass",
						"ref", kubeutils.NamespacedNameFrom(gw), "gwparam", types.NamespacedName{Namespace: gwpNamespace, Name: gwpName},
						"gwclass", gc.Name)
					r.queue.AddObject(gw)
				}
			}
		}
	})
	r.gwParamClient.AddEventHandler(gwParamEventHandler)

	// Custom event handler for ListenerSet changes
	cfg.CommonCollections.GatewayIndex.GatewaysForDeployer.Register(func(o krt.Event[ir.GatewayForDeployer]) {
		gw := o.Latest()
		ref := types.NamespacedName{Namespace: gw.Namespace, Name: gw.Name}
		logger.Debug("reconciling Gateway due to ListenerSet change", "ref", ref)
		r.queue.Add(ref)
	})

	// Reconcile a Gateway when the bootstrap revisions that its proxy pods run change.
	// The reconcile can then remove a revision that no pod uses from the generated
	// ConfigMap.
	if running := cfg.CommonCollections.GatewayIndex.RunningBootstraps; running != nil {
		r.runningBootstraps = running
		running.Register(func(o krt.Event[krtcollections.GatewayRunningBootstraps]) {
			ref := o.Latest().Gateway
			logger.Debug("reconciling Gateway due to a change in the bootstraps its proxies run", "ref", ref)
			r.queue.Add(ref)
		})
	}

	// Add a handler to reconcile the parent Gateway when child objects (Deployment, Service, etc.)
	enqueueParent := controllers.EnqueueForParentHandler(r.queue, gvk.KubernetesGateway)
	parentHandler := controllers.ObjectHandler(enqueueParent)
	r.deploymentClient.AddEventHandler(parentHandler)
	r.svcAccountClient.AddEventHandler(parentHandler)
	r.svcClient.AddEventHandler(parentHandler)
	r.configMapClient.AddEventHandler(parentHandler)

	// Reconcile a proxy Deployment's Gateway when one of its ReplicaSets starts or stops
	// using a bootstrap revision, so the reconcile can remove revisions nothing uses.
	// A ReplicaSet's status updates during a rollout are ignored.
	r.gwParams.GetReplicaSetClient().AddEventHandler(controllers.FromEventHandler(func(e controllers.Event) {
		if !replicaSetRevisionChanged(e) {
			return
		}
		o := e.Latest()
		owner := metav1.GetControllerOf(o)
		if owner == nil || owner.Kind != wellknown.DeploymentGVK.Kind {
			return
		}
		if dep := r.deploymentClient.Get(owner.Name, o.GetNamespace()); dep != nil {
			enqueueParent(dep)
		}
	}))

	// Register controller extensions
	if controllerExtension != nil {
		controllerExtension.Register(r.queue, gwParamEventHandler)
	}

	// Add a handler to reconcile the Gateways when the xDS TLS certificate changes
	r.setupTLSCertificateWatch(cfg.CertWatcher)

	return r
}

// replicaSetRevisionChanged reports whether e changes the bootstrap revision a
// ReplicaSet uses (see internaldeployer.ReplicaSetBootstrapRevision).
func replicaSetRevisionChanged(e controllers.Event) bool {
	revision := func(o controllers.Object) string {
		rs, _ := o.(*appsv1.ReplicaSet)
		return internaldeployer.ReplicaSetBootstrapRevision(rs)
	}
	return revision(e.Old) != revision(e.New)
}

// NeedLeaderElection returns true to ensure that the Gateway reconciler runs only on the leader
func (r *gatewayReconciler) NeedLeaderElection() bool {
	return true
}

// Start starts the Gateway reconciler and blocks until the stop channel is closed.
func (r *gatewayReconciler) Start(ctx context.Context) error {
	r.ctx = ctx
	// Add all clients handlers on gatewayReconciler
	hasSynced := []cache.InformerSynced{
		r.gwClient.HasSynced,
		r.gwClassClient.HasSynced,
		r.nsClient.HasSynced,
		r.deploymentClient.HasSynced,
		r.svcAccountClient.HasSynced,
		r.svcClient.HasSynced,
		r.configMapClient.HasSynced,
	}
	// Add GatewayParameters cache sync handlers
	hasSynced = append(hasSynced, r.gwParams.GetCacheSyncHandlers()...)

	// Also wait for the running bootstrap revisions. The deployer removes a revision
	// that no pod runs. Before this collection syncs, a reconcile would see no running
	// revisions and could remove ones that pods still use.
	if r.runningBootstraps != nil {
		hasSynced = append(hasSynced, r.runningBootstraps.HasSynced)
	}

	// Wait for all caches to sync
	kube.WaitForCacheSync("GatewayController", ctx.Done(), hasSynced...)
	if r.controllerExtension != nil {
		r.controllerExtension.Start(ctx)
	}
	r.queue.Run(ctx.Done())

	// Shutdown all the clients
	clients := []controllers.Shutdowner{
		r.gwClient,
		r.gwClassClient,
		r.gwParamClient,
		r.gwParams.GetReplicaSetClient(),
		r.nsClient,
		r.deploymentClient,
		r.svcAccountClient,
		r.svcClient,
		r.configMapClient,
	}
	controllers.ShutdownAll(clients...)
	if r.controllerExtension != nil {
		r.controllerExtension.Stop()
	}
	return nil
}

func (r *gatewayReconciler) Reconcile(req types.NamespacedName) (rErr error) {
	defer func() {
		recordReconciliation("gateway", rErr)
	}()

	gw := r.gwClient.Get(req.Name, req.Namespace)
	if gw == nil || gw.GetDeletionTimestamp() != nil {
		// ignore the event if the Gateway is not found. A subsequent event should handle this if needed
		logger.Debug("gateway not found, skipping reconciliation", "ref", req)
		internaldeployer.ForgetBootstrapOverlayMetrics(req)
		r.paramsStatus.Remove(req)
		return nil
	}

	// make sure we're the right controller for this
	gwc := r.gwClassClient.Get(string(gw.Spec.GatewayClassName), "")
	if gwc == nil {
		return fmt.Errorf("gatewayclass %s not found for gateway %s", gw.Spec.GatewayClassName, req)
	}

	// Only reconcile Gateways for our controller
	if gwc.Spec.ControllerName != gwv1.GatewayController(r.controllerName) {
		// Not our GatewayClass at all. The Gateway may have used one of our
		// GatewayClasses before, so remove what was reported for it.
		internaldeployer.ForgetBootstrapOverlayMetrics(req)
		r.paramsStatus.Remove(req)
		return nil
	}
	if wellknown.IsRetiredWaypointClass(gwc) {
		logger.Debug("ignoring Gateway of a retired waypoint GatewayClass", "ref", req, "gwclass", gwc.Name)
		internaldeployer.ForgetBootstrapOverlayMetrics(req)
		r.paramsStatus.Remove(req)
		return nil
	}

	logger.Info("reconciling Gateway", "ref", req)
	ctx := r.ctx
	objs, report, err := r.deployer.GetObjsToDeployWithReport(ctx, gw)
	if errors.Is(err, internaldeployer.ErrNoValidPorts) {
		// ErrNoValidPorts is returned only after the GatewayParameters resolve, so the
		// parameters are valid. The translator reports the status of the listener ports.
		// No objects are deployed, so the Gateway keeps its BootstrapApplied condition.
		r.applyGatewayConditions(gw, nil, reports.DeployerConditions{}, nil)
		return err
	}
	if err != nil {
		if ctx.Err() != nil {
			// The controller is stopping. The error is not a problem with the Gateway.
			return err
		}
		if errors.Is(err, internaldeployer.ErrBootstrapConfigMapUnreadable) {
			// A failed read from the API server is not a problem with the Gateway. Its
			// status and objects are left as they are, and the reconcile is retried.
			logger.Info("not deploying Gateway: could not read its generated bootstrap ConfigMap; retrying", "ref", req, "error", err)
			return err
		}
		if overlayErr, ok := errors.AsType[*internaldeployer.BootstrapOverlayError](err); ok {
			return r.reportBootstrapOverlayError(req, gw, overlayErr)
		}
		if tooLarge, ok := errors.AsType[*internaldeployer.BootstrapConfigMapTooLargeError](err); ok {
			// The deployer returns this error only for a Gateway without bootstrap
			// overlays, so there is no BootstrapApplied condition to report it in. Each
			// reconcile that hits it records a Warning event and leaves the objects as
			// they are. A change to the proxy's pods or ReplicaSets that frees an
			// earlier revision starts a new reconcile.
			logger.Info("not deploying Gateway: its generated bootstrap ConfigMap would be too large", "ref", req, "error", tooLarge)
			r.applyGatewayConditions(gw, nil, noBootstrapApplied(), nil)
			evts := tooLarge.Events()
			if heldBack := r.heldBackProxyImage(gw, tooLarge.Proxy); heldBack != "" {
				evts = append(evts, internaldeployer.HeldBackProxyImageEvent(heldBack))
			}
			r.recordEvents(gw, evts)
			return nil
		}

		// if we fail to either reference a valid GatewayParameters or
		// the GatewayParameters configuration leads to issues building the
		// objects, we want to set the status to InvalidParameters. No objects were
		// built, so no bootstrap overlay result is reported, and the
		// BootstrapApplied condition is removed. This includes a bootstrap overlay
		// that merged before the object overlays failed.
		r.applyGatewayConditions(gw, err, noBootstrapApplied(), nil)
		return err
	}

	// Deploy the objects. When that fails, the parameters are still valid, and the
	// Gateway keeps its BootstrapApplied condition, because the objects in the
	// deployer's report were not deployed.
	objs = r.deployer.SetNamespaceAndOwnerWithGVK(gw, wellknown.GatewayGVK, objs)
	if err := r.deployer.DeployObjsWithSource(ctx, objs, gw); err != nil {
		r.applyGatewayConditions(gw, nil, reports.DeployerConditions{}, nil)
		return err
	}

	// Now that the objects are deployed, apply the conditions and events in the
	// deployer's report. This runs before the prune, so the conditions are set even
	// when the prune fails. There is no report when kgateway deploys no proxy for the
	// Gateway, such as a self-managed Gateway. Then the BootstrapApplied condition and
	// the overlay metrics from an earlier reconcile are removed.
	if report != nil {
		r.applyGatewayConditions(gw, nil, reports.DeployerConditions{
			Conditions: report.Conditions,
			OwnedTypes: report.OwnedConditionTypes,
		}, report.Events)
	} else {
		internaldeployer.ForgetBootstrapOverlayMetrics(req)
		r.applyGatewayConditions(gw, nil, noBootstrapApplied(), nil)
	}

	// Prune any PDB/HPA/VPA resources that are no longer desired
	if err := r.deployer.PruneRemovedResources(ctx, gw, objs); err != nil {
		return fmt.Errorf("error pruning removed resources for Gateway %s: %w", req, err)
	}

	// find the name/ns of the service we own so we can grab addresses
	// from it for status
	var generatedSvc *metav1.ObjectMeta
	for _, obj := range objs {
		if svc, ok := obj.(*corev1.Service); ok {
			generatedSvc = &svc.ObjectMeta
			break
		}
	}
	// update status (whether we generated a service or not, for unmanaged)
	err = r.updateStatus(ctx, gw, generatedSvc)
	if err != nil {
		return fmt.Errorf("error updating status for Gateway %s: %w", req, err)
	}

	return nil
}

func (r *gatewayReconciler) updateStatus(ctx context.Context, gw *gwv1.Gateway, svcMeta *metav1.ObjectMeta) error {
	var svc *corev1.Service
	if svcMeta != nil {
		svcnns := client.ObjectKey{
			Namespace: svcMeta.Namespace,
			Name:      svcMeta.Name,
		}

		svc = r.svcClient.Get(svcnns.Name, svcnns.Namespace)
		if svc == nil {
			return fmt.Errorf("Service %s not found for Gateway %s", svcnns, kubeutils.NamespacedNameFrom(gw))
		}

		// make sure we own this service
		controller := metav1.GetControllerOf(svc)
		if controller == nil {
			return nil
		}

		if gw.UID != controller.UID {
			return nil
		}
	}

	// update gateway addresses in the status
	desiredAddresses := getDesiredAddresses(gw, svc)
	return updateGatewayAddresses(ctx, r.gwClient, client.ObjectKeyFromObject(gw), desiredAddresses)
}

func getDesiredAddresses(gw *gwv1.Gateway, svc *corev1.Service) []gwv1.GatewayStatusAddress {
	var ret []gwv1.GatewayStatusAddress
	seen := sets.New[gwv1.GatewayStatusAddress]()

	if svc != nil && svc.Spec.Type == corev1.ServiceTypeLoadBalancer {
		if len(svc.Status.LoadBalancer.Ingress) == 0 {
			return nil
		}
		for _, ing := range svc.Status.LoadBalancer.Ingress {
			if addr, ok := convertIngressAddr(ing); ok {
				seen.Insert(addr)
				ret = append(ret, addr)
			}
		}

		return ret
	} else if svc != nil {
		t := gwv1.IPAddressType
		if len(svc.Spec.ClusterIPs) != 0 {
			for _, ip := range svc.Spec.ClusterIPs {
				ret = append(ret, gwv1.GatewayStatusAddress{
					Type:  &t,
					Value: ip,
				})
			}
		} else if svc.Spec.ClusterIP != "" {
			ret = append(ret, gwv1.GatewayStatusAddress{
				Type:  &t,
				Value: svc.Spec.ClusterIP,
			})
		}
	}

	for _, specAddr := range gw.Spec.Addresses {
		addr := gwv1.GatewayStatusAddress{
			Type:  specAddr.Type,
			Value: specAddr.Value,
		}
		if !seen.Has(addr) {
			ret = append(ret, addr)
		}
	}

	return ret
}

// updateGatewayStatusWithRetryFunc updates a Gateway's status with retry logic.
// The updateFunc receives the latest Gateway and should modify its status as needed.
// If updateFunc returns false, the update is skipped (no changes needed).
func updateGatewayStatusWithRetryFunc(
	_ context.Context,
	cli kclient.Client[*gwv1.Gateway],
	gwNN types.NamespacedName,
	updateFunc func(*gwv1.Gateway) (gwv1.GatewayStatus, bool),
) error {
	err := utilretry.RetryOnConflict(utilretry.DefaultRetry, func() error {
		gw := cli.Get(gwNN.Name, gwNN.Namespace)
		if gw == nil {
			// If the Gateway no longer exists, there's nothing to update.
			logger.Warn("gateway not found during status update", "ref", gwNN)
			return nil
		}
		status, needsUpdate := updateFunc(gw)
		if !needsUpdate {
			return nil
		}
		_, err := cli.UpdateStatus(&gwv1.Gateway{
			ObjectMeta: pluginsdk.CloneObjectMetaForStatus(gw.ObjectMeta),
			Status:     status,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("failed to update gateway status: %w", err)
	}

	return nil
}

// updateGatewayAddresses updates the addresses of a Gateway resource.
func updateGatewayAddresses(
	ctx context.Context,
	cli kclient.Client[*gwv1.Gateway],
	gwNN types.NamespacedName,
	desired []gwv1.GatewayStatusAddress,
) error {
	return updateGatewayStatusWithRetryFunc(
		ctx,
		cli,
		gwNN,
		func(gw *gwv1.Gateway) (gwv1.GatewayStatus, bool) {
			// Check if an update is needed
			if slices.Equal(desired, gw.Status.Addresses) {
				return gw.Status, false
			}
			newStatus := gw.Status.DeepCopy()
			newStatus.Addresses = desired
			return *newStatus, true
		},
	)
}

// noBootstrapApplied returns deployer conditions that remove the Gateway's
// kgateway.dev/BootstrapApplied condition.
func noBootstrapApplied() reports.DeployerConditions {
	return reports.DeployerConditions{OwnedTypes: []string{conditions.KgatewayConditionBootstrapApplied}}
}

// reportBootstrapOverlayError sets the Gateway's BootstrapApplied=False condition
// and events for a bootstrap overlay that was not applied. No objects are deployed.
// It returns overlayErr when applying the overlays again can succeed, so the
// reconcile is retried. Otherwise it returns nil, and the Gateway is reconciled
// again when its GatewayParameters or GatewayClass change, or when the controller
// restarts.
func (r *gatewayReconciler) reportBootstrapOverlayError(req types.NamespacedName, gw *gwv1.Gateway, overlayErr *internaldeployer.BootstrapOverlayError) error {
	// Log the whole error. The condition message includes only the start of the
	// error, so the sentences added after it are not cut.
	logger.Info("not deploying Gateway: its bootstrap overlay was not applied", "ref", req, "reason", overlayErr.Reason, "retry", overlayErr.Retry, "error", overlayErr)
	overlayMsg := truncateText(overlayErr.Error(), maxOverlayErrorLength)
	cond := metav1.Condition{
		Type:               conditions.KgatewayConditionBootstrapApplied,
		Status:             metav1.ConditionFalse,
		ObservedGeneration: gw.Generation,
		Reason:             overlayErr.Reason,
		Message:            overlayMsg,
	}

	// Add a note when the proxy does not read the generated bootstrap, so the
	// overlay has no effect on it.
	if note := overlayErr.MountNote(); note != "" {
		cond.Message += " " + note
	}

	evts := overlayErr.Events()

	// Decide whether to report the Gateway's parameters as failed. The status
	// writer turns a failure into Accepted=False/InvalidParameters.
	//   - When the bootstrap ConfigMap does not exist yet, the Gateway has no
	//     proxy. A failure is reported.
	//   - When the ConfigMap name is empty, the Gateway is treated as having a
	//     proxy. Only a controller bug leaves the name empty.
	//   - Otherwise the existing proxy keeps running its last applied bootstrap,
	//     and the overlay error is not reported as a parameters failure. The
	//     error from building the other objects is reported, or nil. This
	//     replaces a failure from an earlier reconcile of the same generation.
	paramsErr := overlayErr.ObjectsErr
	hasProxy := overlayErr.ConfigMapName == "" || r.configMapClient.Get(overlayErr.ConfigMapName, gw.Namespace) != nil
	if !hasProxy {
		paramsErr = errors.New("No proxy is deployed until the bootstrap overlay applies: " + overlayMsg)
	}

	// The existing proxy also keeps running its current image. When the objects
	// that were not deployed use a different image, name both images in the
	// condition and in an event.
	if heldBack := r.heldBackProxyImage(gw, overlayErr.Proxy); hasProxy && heldBack != "" {
		cond.Message += " " + heldBack
		evts = append(evts, internaldeployer.HeldBackProxyImageEvent(heldBack))
	}
	r.applyGatewayConditions(gw, paramsErr, reports.DeployerConditions{
		Conditions: []metav1.Condition{cond},
		OwnedTypes: []string{conditions.KgatewayConditionBootstrapApplied},
	}, evts)

	if overlayErr.Retry {
		return overlayErr
	}
	return nil
}

// applyGatewayConditions sets the Gateway's conditions for its current generation in
// paramsStatus. The status writer then updates the Gateway's status from them. This
// function does not write the Gateway's status.
//   - paramsErr is why the Gateway's objects could not be built from its parameters, or nil.
//     The status writer reports it as Accepted=False/InvalidParameters.
//   - conds are the other conditions the deployer reports on the Gateway. When conds is
//     empty, paramsStatus keeps the conditions last set for the Gateway.
//
// It records evts on the Gateway only when the status, reason or message of a condition in
// conds changes. A retry, or a change to only the observed generation, does not record the
// events again.
func (r *gatewayReconciler) applyGatewayConditions(gw *gwv1.Gateway, paramsErr error, conds reports.DeployerConditions, evts []deployer.ReportEvent) {
	key := client.ObjectKeyFromObject(gw)

	// Cut each message to the API server's limit, so a long message does not fail the
	// status update. Cut it before the comparison below. The message set in paramsStatus is
	// the cut one, so comparing the full message would find a change every time.
	conds.Conditions = slices.Clone(conds.Conditions)
	for i := range conds.Conditions {
		if cut := truncateText(conds.Conditions[i].Message, maxConditionMessageLength); cut != conds.Conditions[i].Message {
			logger.Info("truncated a Gateway condition message to the API server's limit", "ref", key, "type", conds.Conditions[i].Type, "message", conds.Conditions[i].Message)
			conds.Conditions[i].Message = cut
		}
	}

	// Compare each condition with the one last set in paramsStatus. When none was set, such
	// as after a controller restart, compare it with the Gateway's status.
	eventsDue := false
	for _, c := range conds.Conditions {
		prev, published := r.paramsStatus.OwnedCondition(key, c.Type)
		if !published {
			prev = meta.FindStatusCondition(gw.Status.Conditions, c.Type)
		}
		if prev == nil || prev.Status != c.Status || prev.Reason != c.Reason || prev.Message != c.Message {
			eventsDue = true
		}
	}

	// Set the conditions, and record the events that go with a changed condition.
	r.paramsStatus.Set(key, gw.Generation, paramsErr, conds)
	if eventsDue {
		r.recordEvents(gw, evts)
	}
}

// heldBackProxyImage returns a sentence that names the image that gw's proxy
// Deployment runs in the cluster, and the image of rendered, which was not deployed.
// It returns "" when the two images are the same or either is unknown.
func (r *gatewayReconciler) heldBackProxyImage(gw *gwv1.Gateway, rendered internaldeployer.RenderedProxy) string {
	if rendered.DeploymentName == "" {
		return ""
	}
	return internaldeployer.HeldBackProxyImage(r.deploymentClient.Get(rendered.DeploymentName, gw.Namespace), rendered)
}

// recordEvents records evts on gw. The API server rejects an event whose note is over
// its limit, so such a note is cut to the limit. The full note is logged.
func (r *gatewayReconciler) recordEvents(gw *gwv1.Gateway, evts []deployer.ReportEvent) {
	for _, e := range evts {
		note := truncateText(e.Note, maxEventNoteLength)
		if note != e.Note {
			logger.Info("truncated a Gateway event note to the API server's limit", "ref", client.ObjectKeyFromObject(gw), "reason", e.Reason, "note", e.Note)
		}
		r.recorder.Eventf(gw, nil, e.Type, e.Reason, e.Action, "%s", note)
	}
}

// truncateText returns s when it is at most limit bytes. Otherwise it returns the start
// of s followed by truncatedSuffix, at most limit bytes in all. When truncatedSuffix
// does not fit in limit, it returns the start of s alone. It does not split a
// multi-byte character.
func truncateText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}

	// Leave room for the suffix when it fits.
	suffix := truncatedSuffix
	if limit < len(suffix) {
		suffix = ""
	}

	// Cut before the first byte of a character.
	cut := max(limit-len(suffix), 0)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}

// setupTLSCertificateWatch configures a watch for xDS TLS certificate changes.
// When certificates are rotated, all Gateways managed by this controller will be reconciled
// to update the proxy CA certificates.
func (r *gatewayReconciler) setupTLSCertificateWatch(certWatcher *certwatcher.CertWatcher) {
	if certWatcher == nil {
		return
	}

	// Register callback to send events when certificate changes
	certWatcher.RegisterCallback(func(_ tls.Certificate) {
		logger.Info("xDS TLS certificate changed, triggering Gateway reconciliation")
		gateways := r.gwClient.List(metav1.NamespaceAll, labels.Everything())
		for _, gw := range gateways {
			gwClass := r.gwClassClient.Get(string(gw.Spec.GatewayClassName), "")
			ref := kubeutils.NamespacedNameFrom(gw)
			if gwClass == nil {
				logger.Error("error getting GatewayClass for Gateway during certificate change", "ref", ref)
				continue
			}
			if gwClass.Spec.ControllerName == gwv1.GatewayController(r.controllerName) && !wellknown.IsRetiredWaypointClass(gwClass) {
				logger.Debug("enqueueing Gateway for reconciliation due to certificate change", "ref", ref)
				r.queue.AddObject(gw)
			}
		}
	})
}

func convertIngressAddr(ing corev1.LoadBalancerIngress) (gwv1.GatewayStatusAddress, bool) {
	if ing.Hostname != "" {
		t := gwv1.HostnameAddressType
		return gwv1.GatewayStatusAddress{
			Type:  &t,
			Value: ing.Hostname,
		}, true
	}
	if ing.IP != "" {
		t := gwv1.IPAddressType
		return gwv1.GatewayStatusAddress{
			Type:  &t,
			Value: ing.IP,
		}, true
	}
	return gwv1.GatewayStatusAddress{}, false
}

func fetchGatewaysByParametersRef(
	gw *gwv1.Gateway,
) *types.NamespacedName {
	if gw.Spec.Infrastructure != nil && gw.Spec.Infrastructure.ParametersRef != nil {
		pr := gw.Spec.Infrastructure.ParametersRef
		return &types.NamespacedName{
			Namespace: gw.Namespace,
			Name:      pr.Name,
		}
	}
	return nil
}

func fetchGatewaysByGatewayClass(gw *gwv1.Gateway) types.NamespacedName {
	return types.NamespacedName{
		Name: string(gw.Spec.GatewayClassName),
	}
}
