package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"istio.io/istio/pkg/config/schema/gvr"
	"istio.io/istio/pkg/kube"
	"istio.io/istio/pkg/kube/controllers"
	"istio.io/istio/pkg/kube/kclient"
	"k8s.io/apimachinery/pkg/api/meta"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	"github.com/kgateway-dev/kgateway/v2/pkg/deployer"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils"
)

var _ manager.LeaderElectionRunnable = (*gatewayClassReconciler)(nil)

// emptyGatewayClass is a sentinel value for an empty GatewayClass used to create
// the default GatewayClass
var emptyGatewayClass = types.NamespacedName{}

type gatewayClassReconciler struct {
	classInfo             map[string]*deployer.GatewayClassInfo
	defaultControllerName string
	ourControllers        sets.Set[string]
	gwClassClient         kclient.Client[*gwv1.GatewayClass]
	gwParamClient         kclient.Client[*kgateway.GatewayParameters]
	client                apiclient.Client
	queue                 controllers.Queue
}

func newGatewayClassReconciler(
	cfg GatewayConfig,
	classInfo map[string]*deployer.GatewayClassInfo,
) *gatewayClassReconciler {
	filter := kclient.Filter{ObjectFilter: cfg.Client.ObjectFilter()}
	r := &gatewayClassReconciler{
		defaultControllerName: cfg.ControllerName,
		classInfo:             classInfo,
		gwClassClient:         kclient.NewFilteredDelayed[*gwv1.GatewayClass](cfg.Client, gvr.GatewayClass, filter),
		gwParamClient:         kclient.NewFilteredDelayed[*kgateway.GatewayParameters](cfg.Client, wellknown.GatewayParametersGVR, kclient.Filter{ObjectFilter: cfg.Client.ObjectFilter()}),
		client:                cfg.Client,
	}
	r.queue = controllers.NewQueue("GatewayClassController", controllers.WithReconciler(r.reconcile), controllers.WithMaxAttempts(math.MaxInt), controllers.WithRateLimiter(rateLimiter))
	ourControllerNames := []string{cfg.ControllerName}
	for _, info := range classInfo {
		if info.ControllerName != "" {
			ourControllerNames = append(ourControllerNames, info.ControllerName)
		}
	}
	ourControllers := sets.New(ourControllerNames...)
	r.ourControllers = ourControllers

	r.gwClassClient.AddEventHandler(
		controllers.FromEventHandler(func(o controllers.Event) {
			switch o.Event {
			case controllers.EventAdd:
				logger.Debug("reconciling GatewayClass due to add event", "ref", kubeutils.NamespacedNameFrom(o.New))
				if isOurGatewayClass(o.New.(*gwv1.GatewayClass), ourControllers) {
					r.queue.AddObject(o.New)
				}
			case controllers.EventUpdate:
				if o.New.GetGeneration() != o.Old.GetGeneration() && isOurGatewayClass(o.New.(*gwv1.GatewayClass), ourControllers) {
					logger.Debug("reconciling GatewayClass due to generation change", "ref", kubeutils.NamespacedNameFrom(o.New))
					r.queue.AddObject(o.New)
					return
				}
				logger.Debug("skip reconciling GatewayClass with no relevant changes", "ref", kubeutils.NamespacedNameFrom(o.New))
			case controllers.EventDelete:
				logger.Debug("reconciling GatewayClass due to delete event", "ref", kubeutils.NamespacedNameFrom(o.Old))
				if isOurGatewayClass(o.Old.(*gwv1.GatewayClass), ourControllers) {
					r.queue.AddObject(o.Old)
				}
			}
		}))

	r.gwParamClient.AddEventHandler(controllers.ObjectHandler(func(o controllers.Object) {
		gwpName := o.GetName()
		gwpNamespace := o.GetNamespace()
		for _, gc := range r.gwClassClient.List(metav1.NamespaceAll, labels.Everything()) {
			if !isOurGatewayClass(gc, r.ourControllers) {
				continue
			}
			ref := gc.Spec.ParametersRef
			if ref == nil || ref.Name != gwpName || ref.Namespace == nil || string(*ref.Namespace) != gwpNamespace {
				continue
			}
			logger.Debug("reconciling GatewayClass due to GatewayParameters change",
				"gwclass", kubeutils.NamespacedNameFrom(gc),
				"gwparam", types.NamespacedName{Namespace: gwpNamespace, Name: gwpName})
			r.queue.AddObject(gc)
		}
	}))

	return r
}

// NeedLeaderElection returns true to ensure that the GatewayClass runs only on the leader
func (r *gatewayClassReconciler) NeedLeaderElection() bool {
	return true
}

// Start starts the GatewayClass reconciler and blocks until the stop channel is closed.
func (r *gatewayClassReconciler) Start(ctx context.Context) error {
	// Seed the queue with an initial event to ensure default GatewayClass creation
	r.queue.Add(emptyGatewayClass)

	// Wait for all caches to sync
	kube.WaitForCacheSync("GatewayClassController", ctx.Done(), r.gwClassClient.HasSynced, r.gwParamClient.HasSynced)
	r.queue.Run(ctx.Done())

	// Shutdown all the clients
	controllers.ShutdownAll(r.gwClassClient, r.gwParamClient)
	return nil
}

func (r *gatewayClassReconciler) reconcile(req types.NamespacedName) (rErr error) {
	defer func() {
		recordReconciliation("gatewayclass", rErr)
	}()

	if req == emptyGatewayClass {
		// This is the initial reconciliation event to ensure the default GatewayClasses are created/updated
		return r.reconcileGatewayClasses()
	}
	// Reconcile spec if this GatewayClass is managed by us
	if info, ok := r.classInfo[req.Name]; ok {
		if err := r.reconcileGatewayClass(req.Name, info); err != nil {
			return fmt.Errorf("error reconciling GatewayClass spec: %w", err)
		}
	}

	gwClass := r.gwClassClient.Get(req.Name, req.Namespace)
	if gwClass == nil || gwClass.GetDeletionTimestamp() != nil {
		logger.Debug("gatewayclass not found, skipping status update", "ref", req)
		return nil
	}

	// Update status
	status := gwClass.Status
	accepted := metav1.Condition{
		Type:               string(gwv1.GatewayClassConditionStatusAccepted),
		Status:             metav1.ConditionTrue,
		Reason:             string(gwv1.GatewayClassReasonAccepted),
		ObservedGeneration: gwClass.Generation,
		Message:            reports.GatewayClassAcceptedMessage,
	}
	if err := r.validateParametersRef(gwClass); err != nil {
		accepted.Status = metav1.ConditionFalse
		accepted.Reason = string(gwv1.GatewayClassReasonInvalidParameters)
		accepted.Message = err.Error()
	}
	meta.SetStatusCondition(&status.Conditions, accepted)
	if i, ok := r.classInfo[gwClass.Name]; ok {
		status.SupportedFeatures = i.SupportedFeatures
	}

	_, err := r.gwClassClient.UpdateStatus(&gwv1.GatewayClass{
		ObjectMeta: pluginsdk.CloneObjectMetaForStatus(gwClass.ObjectMeta),
		Status:     status,
	})
	if err != nil {
		return fmt.Errorf("error updating GatewayClass status: %w", err)
	}

	return nil
}

// validateParametersRef checks that a GatewayClass's parametersRef resolves to a
// GatewayParameters object this controller can use.
func (r *gatewayClassReconciler) validateParametersRef(gwClass *gwv1.GatewayClass) error {
	ref := gwClass.Spec.ParametersRef
	if ref == nil {
		return nil
	}
	if string(ref.Group) != kgateway.GroupName || string(ref.Kind) != wellknown.GatewayParametersGVK.Kind {
		return fmt.Errorf("unsupported parametersRef group/kind %s/%s", ref.Group, ref.Kind)
	}
	if ref.Name == "" {
		return errors.New("parametersRef.name cannot be empty when parametersRef is specified")
	}
	if ref.Namespace == nil || *ref.Namespace == "" {
		return fmt.Errorf("parametersRef for GatewayParameters must specify a namespace")
	}
	if r.gwParamClient.Get(ref.Name, string(*ref.Namespace)) == nil {
		return errors.New("could not retrieve GatewayParameters: resource not found")
	}
	return nil
}

func (r *gatewayClassReconciler) reconcileGatewayClasses() error {
	var errs []error
	for name, info := range r.classInfo {
		// Validate the GatewayClass name using Kubernetes object name validation
		if validationErrs := apivalidation.NameIsDNSSubdomain(name, false); len(validationErrs) > 0 {
			errs = append(errs, fmt.Errorf("invalid GatewayClass name %q: %v", name, validationErrs))
			continue
		}
		if err := r.reconcileGatewayClass(name, info); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (r *gatewayClassReconciler) reconcileGatewayClass(name string, info *deployer.GatewayClassInfo) error {
	// Build desired GatewayClass with only fields we want to manage via SSA
	desired := r.buildDesiredGatewayClass(name, info)

	// Always apply using SSA - SSA is idempotent and will only update if needed
	logger.Debug("applying GatewayClass via SSA", "name", name)
	if err := r.applyGatewayClass(desired, r.getControllerName(name)); err != nil {
		return fmt.Errorf("error applying GatewayClass %s: %w", name, err)
	}
	return nil
}

func (r *gatewayClassReconciler) buildDesiredGatewayClass(name string, info *deployer.GatewayClassInfo) *gwv1.GatewayClass {
	gwc := &gwv1.GatewayClass{
		TypeMeta: metav1.TypeMeta{
			APIVersion: wellknown.GatewayClassGVK.GroupVersion().String(),
			Kind:       wellknown.GatewayClassKind,
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Annotations: info.Annotations,
			Labels:      info.Labels,
		},
		Spec: gwv1.GatewayClassSpec{
			ControllerName: gwv1.GatewayController(r.getControllerName(name)),
			ParametersRef:  info.ParametersRef,
		},
	}
	if info.Description != "" {
		gwc.Spec.Description = new(info.Description)
	}
	return gwc
}

func (r *gatewayClassReconciler) applyGatewayClass(gwc *gwv1.GatewayClass, controllerName string) error {
	gvr := gvr.GatewayClass
	c := r.client.Dynamic().Resource(gvr).Namespace(metav1.NamespaceNone)

	// Convert to unstructured for SSA
	u, err := kubeutils.ToUnstructured(gwc)
	if err != nil {
		return fmt.Errorf("error converting GatewayClass to unstructured: %w", err)
	}

	js, err := json.Marshal(u.Object)
	if err != nil {
		return fmt.Errorf("error marshaling GatewayClass: %w", err)
	}

	_, err = c.Patch(context.Background(), gwc.Name, types.ApplyPatchType, js, metav1.PatchOptions{
		Force:        new(true),
		FieldManager: controllerName,
	})
	return err
}

func isOurGatewayClass(gwc *gwv1.GatewayClass, ourControllers sets.Set[string]) bool {
	return ourControllers.Has(string(gwc.Spec.ControllerName)) && !wellknown.IsRetiredWaypointClass(gwc)
}

func (r *gatewayClassReconciler) getControllerName(gwc string) string {
	controllerName := r.defaultControllerName
	info, ok := r.classInfo[gwc]
	if ok && info.ControllerName != "" {
		controllerName = info.ControllerName
	}
	return controllerName
}
