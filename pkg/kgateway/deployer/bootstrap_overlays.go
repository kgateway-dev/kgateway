package deployer

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/conditions"
	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/deployer"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/bootstrapoverlay"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
)

const (
	// bootstrapConfigKey is the key of the Envoy bootstrap in the generated ConfigMap.
	// It holds the Gateway's current bootstrap. Each pod reads the key of its own
	// revision instead (see bootstrapRevisionKey).
	bootstrapConfigKey = "envoy.yaml"
	// A revision's key in the generated ConfigMap is bootstrapRevisionPrefix, then the
	// bootstrap's checksum, then bootstrapRevisionSuffix.
	bootstrapRevisionPrefix = "envoy-"
	bootstrapRevisionSuffix = ".yaml"
	// bootstrapMountPath is where the proxy container mounts the generated ConfigMap.
	bootstrapMountPath = "/etc/envoy"
	// bootstrapChecksumAnnotation is the pod template annotation that holds the
	// bootstrap's checksum. The Helm template sets it from the rendered bootstrap.
	bootstrapChecksumAnnotation = bootstrapoverlay.ChecksumAnnotation
	// inputConfigEnv is the proxy container's environment variable that names the
	// bootstrap file envoyinit reads. Without it, envoyinit reads envoy.yaml.
	inputConfigEnv = "INPUT_CONF"
	// maxConfigMapDataSize is the largest total size of a ConfigMap's values that the
	// API server accepts.
	maxConfigMapDataSize = 1024 * 1024

	// applyBootstrapOverlaysAction is the action of each bootstrap overlay event.
	applyBootstrapOverlaysAction = "ApplyBootstrapOverlays"
	// writeBootstrapRevisionAction is the action of the event for a generated bootstrap
	// ConfigMap that would exceed the API server's size limit.
	writeBootstrapRevisionAction = "WriteBootstrapRevision"
)

// BootstrapOverlayProvider is an optional interface for a HelmValuesGenerator set with
// GatewayParameters.WithHelmValuesGeneratorOverride. It chooses the bootstrap overlays
// for a Gateway. The controller then applies them the same way as without an override:
//   - It merges them into the rendered bootstrap and validates the result.
//   - It removes the ports the merged bootstrap listens on from the Service.
//   - It writes the xDS validation inputs.
//   - It reports the kgateway.dev/BootstrapApplied condition, events and metric.
//
// When the override also implements deployer.ObjectPostProcessor, the merge runs
// before its PostProcessObjects, so the post-processor sees the merged bootstrap.
//
// When the override implements deployer.ObjectPostProcessor but not this interface,
// no bootstrap overlays are applied and no condition is reported. Its post-processor
// runs in place of the object overlays. The controller still writes the Gateway's
// bootstrap as its own revision after the post-processor runs.
type BootstrapOverlayProvider interface {
	// BootstrapOverlays returns the overlays to merge into gw's bootstrap, in order.
	// When two overlays set the same field, the later one wins.
	// fromGatewayParameters holds the overlays of the GatewayParameters that gw's
	// GatewayClass and gw reference, GatewayClass first. An overlay from another kind
	// of resource sets Source.Kind, so status messages and events name that resource.
	BootstrapOverlays(ctx context.Context, gw *gwv1.Gateway, fromGatewayParameters []bootstrapoverlay.Overlay) ([]bootstrapoverlay.Overlay, error)
}

// BootstrapOverlayError reports bootstrap overlays that were not applied. None of the
// Gateway's objects are deployed. Unless Retry is set, retrying cannot succeed until
// the overlays, the controller's Deployment or its settings change.
type BootstrapOverlayError struct {
	// Reason is the kgateway.dev/BootstrapApplied reason to report.
	Reason string
	// ConfigMapName is the name of the Gateway's generated bootstrap ConfigMap. When it
	// does not exist yet, the Gateway has no proxy. It is empty when no bootstrap
	// ConfigMap was rendered.
	ConfigMapName string
	// ManagedPaths lists each path the control plane manages that the overlays set.
	// It is nil when the paths are unknown, such as when an overlay is invalid or the
	// controller fails.
	ManagedPaths []bootstrapoverlay.ManagedPath
	// managedPathsKnown is set when ManagedPaths lists the paths the overlays set,
	// including when there are none.
	managedPathsKnown bool
	// Retry is set when applying the overlays again can succeed without a change, for
	// example after Envoy was killed for memory or timed out while validating them.
	Retry bool
	// Proxy is the proxy the deployer rendered but did not deploy. The reconciler uses
	// it to report when the live proxy keeps running a different image.
	Proxy RenderedProxy
	// MountProblem is the result of BootstrapMountProblem for the objects the deployer
	// rendered but did not deploy. It is "" when the proxy reads the generated bootstrap
	// or the objects are unknown. When it is set, the proxy would not read the merged
	// bootstrap even if the overlays applied.
	MountProblem string
	// ObjectsErr is the error from post-processing the rendered objects, such as an
	// object overlay that fails to apply. It is nil when post-processing succeeds. The
	// reconciler uses it for the status of the Gateway's parameters, apart from the
	// bootstrap overlays.
	ObjectsErr error
	Err        error
}

// MountNote returns a status sentence saying that the proxy does not read the
// generated bootstrap, and how to deploy the Gateway's other changes. It returns ""
// when MountProblem is empty.
func (e *BootstrapOverlayError) MountNote() string {
	if e.MountProblem == "" {
		return ""
	}
	return fmt.Sprintf("The proxy does not read the generated bootstrap (%s), so the overlay has no effect on it; remove the overlay, or fix it before removing that change, to deploy the Gateway's other changes.", e.MountProblem)
}

// Events returns the Warning events that report the failure.
func (e *BootstrapOverlayError) Events() []deployer.ReportEvent {
	// Report each denied path in its own event.
	if e.Reason == conditions.KgatewayReasonBootstrapPathsDenied {
		out := make([]deployer.ReportEvent, 0, len(e.ManagedPaths))
		for _, p := range e.ManagedPaths {
			out = append(out, bootstrapOverlayEvent(e.Reason,
				fmt.Sprintf("Applied no bootstrap overlay: an overlay sets %s, which kgateway manages, and KGW_BOOTSTRAP_OVERLAY_MANAGED_PATHS is REJECT.", p)))
		}
		return out
	}
	return []deployer.ReportEvent{bootstrapOverlayEvent(e.Reason, "Applied no bootstrap overlay: "+e.Error())}
}

// pathsKnown reports whether ManagedPaths lists the paths the overlays set.
func (e *BootstrapOverlayError) pathsKnown() bool {
	return e.managedPathsKnown
}

func (e *BootstrapOverlayError) Error() string {
	return e.Err.Error()
}

func (e *BootstrapOverlayError) Unwrap() error {
	return e.Err
}

// BootstrapOverlayOutcome describes bootstrap overlays that were applied.
type BootstrapOverlayOutcome struct {
	ConfigMapName    string
	ManagedPathsMode apisettings.BootstrapOverlayManagedPathsMode
	// ManagedPaths lists each path the control plane manages that the overlays set.
	// Under PRUNE, these paths were dropped from the overlays. Otherwise they applied.
	ManagedPaths []bootstrapoverlay.ManagedPath
	// BootstrapPorts lists the ports the merged bootstrap listens on, sorted. These are
	// the admin port and the port of each static listener address.
	BootstrapPorts []uint32
	// RemovedServicePorts lists the Gateway listener ports left off the Service because
	// the merged bootstrap listens on them. ReserveServicePorts sets it.
	RemovedServicePorts []int32

	// checksum is the hex SHA-256 of the merged bootstrap. The revision's key uses it.
	checksum string
	// bootstrap is the merged bootstrap, as written to the ConfigMap.
	bootstrap string
	// validationInputs is the content of the ConfigMap's validation key and the value
	// of the pod template's validation annotation.
	validationInputs string
}

// BootstrapOverlayConfig holds the settings ApplyBootstrapOverlays uses.
type BootstrapOverlayConfig struct {
	// ManagedPaths sets how overlays that set paths the control plane manages are handled.
	ManagedPaths apisettings.BootstrapOverlayManagedPathsMode
	// Validator validates the merged bootstrap with Envoy. When nil, the merged
	// bootstrap is not validated.
	Validator validator.BootstrapValidator
}

// ApplyBootstrapOverlays merges overlays, in order, into the bootstrap in the rendered
// bootstrap ConfigMap. It validates the result with Envoy. It sets the Deployment's
// checksum annotation to the merged bootstrap's checksum, so the pods roll.
//
// Call it before applying the object overlays, so they can still change any object.
// Call WriteBootstrapRevision and ReserveServicePorts after the object overlays.
//
// When ctx ends, it returns an error that wraps ctx.Err(). Otherwise, when the
// overlays are not applied, it returns a *BootstrapOverlayError.
func ApplyBootstrapOverlays(
	ctx context.Context,
	rendered []client.Object,
	overlays []bootstrapoverlay.Overlay,
	cfg BootstrapOverlayConfig,
) (*BootstrapOverlayOutcome, error) {
	// controllerErr reports a failure in the controller. No change to the overlays
	// fixes it.
	cmName := ""
	controllerErr := func(err error) error {
		return &BootstrapOverlayError{
			Reason:        conditions.KgatewayReasonBootstrapValidationFailed,
			ConfigMapName: cmName,
			Err:           fmt.Errorf("the controller failed to apply the bootstrap overlay; this is a kgateway defect, not a problem with the overlay: %w", err),
		}
	}

	// Parse the generated bootstrap.
	cm := findBootstrapConfigMap(rendered)
	if cm == nil {
		return nil, controllerErr(errors.New("no bootstrap ConfigMap was rendered"))
	}
	cmName = cm.Name
	base, err := bootstrapoverlay.ParseBootstrap([]byte(cm.Data[bootstrapConfigKey]))
	if err != nil {
		return nil, controllerErr(fmt.Errorf("failed to parse the generated bootstrap: %w", err))
	}
	// invalid reports overlays that are not valid. The managed paths they set are
	// unknown.
	invalid := func(err error) *BootstrapOverlayError {
		return &BootstrapOverlayError{Reason: conditions.KgatewayReasonBootstrapValidationFailed, ConfigMapName: cm.Name, Err: err}
	}
	// rejected reports merged overlays that set the managed paths in paths.
	rejected := func(reason string, paths []bootstrapoverlay.ManagedPath, err error) *BootstrapOverlayError {
		return &BootstrapOverlayError{Reason: reason, ConfigMapName: cm.Name, ManagedPaths: paths, managedPathsKnown: true, Err: err}
	}

	// Merge the overlays into it.
	mode := cmp.Or(cfg.ManagedPaths, apisettings.BootstrapOverlayManagedPathsWarn)
	res, err := bootstrapoverlay.Apply(base, overlays, mode)
	if _, ok := errors.AsType[*bootstrapoverlay.InvalidOverlayError](err); ok {
		return nil, invalid(err)
	}
	if denied, ok := errors.AsType[*bootstrapoverlay.ManagedPathsDeniedError](err); ok {
		return nil, rejected(conditions.KgatewayReasonBootstrapPathsDenied, denied.Paths, denied)
	}
	if err != nil {
		return nil, controllerErr(err)
	}

	// Encode the runtime values from the merged bootstrap's static layers. The
	// translator validates xDS configuration with them. They are written to a pod
	// template annotation, so their size is limited.
	runtime, err := bootstrapoverlay.EncodeValidationRuntime(bootstrapoverlay.ValidationRuntime(res.Bootstrap))
	if err != nil {
		return nil, controllerErr(fmt.Errorf("failed to encode the validation runtime of the merged bootstrap: %w", err))
	}
	if len(runtime) > bootstrapoverlay.MaxValidationRuntimeSize {
		return nil, invalid(fmt.Errorf(
			"the static runtime layers of the merged bootstrap take %d bytes as JSON, more than the limit of %d; set fewer runtime values in static layers",
			len(runtime), bootstrapoverlay.MaxValidationRuntimeSize))
	}

	// Validate the merged bootstrap with Envoy. When ctx has ended, the controller is
	// stopping, so a failure is not reported as a problem with the overlays.
	if cfg.Validator != nil {
		err := cfg.Validator.ValidateBootstrap(ctx, res.Bootstrap)
		switch {
		case err == nil:
		case errors.Is(err, validator.ErrInvalidBootstrap):
			return nil, rejected(conditions.KgatewayReasonBootstrapValidationFailed, res.ManagedPaths, err)
		case ctx.Err() != nil:
			return nil, fmt.Errorf("stopped validating the merged bootstrap: %w", ctx.Err())
		case errors.Is(err, validator.ErrBootstrapValidatorUnavailable):
			return nil, rejected(conditions.KgatewayReasonBootstrapValidationFailed, res.ManagedPaths, fmt.Errorf(
				"%w; the controller retries after its Deployment or settings change", err))
		default:
			unavailable := rejected(conditions.KgatewayReasonBootstrapValidationFailed, res.ManagedPaths, fmt.Errorf(
				"could not validate the merged bootstrap: %w; the controller retries", err))
			unavailable.Retry = true
			return nil, unavailable
		}
	}

	// Write the merged bootstrap, and roll the pods when it changes.
	merged, err := bootstrapoverlay.Marshal(res.Bootstrap)
	if err != nil {
		return nil, controllerErr(fmt.Errorf("failed to marshal the merged bootstrap: %w", err))
	}
	cm.Data[bootstrapConfigKey] = string(merged)
	checksum := bootstrapChecksum(string(merged))
	setPodTemplateAnnotation(rendered, bootstrapChecksumAnnotation, checksum)

	// Encode the validation inputs. WriteBootstrapRevision writes them to the ConfigMap
	// and the pod template. They hold:
	//   - the runtime values from the static layers
	//   - the ports the bootstrap listens on, where Gateway listeners are rejected
	bootstrapPorts := bootstrapoverlay.ListenerPorts(res.Bootstrap)
	inputs, err := bootstrapoverlay.EncodeValidationInputs(runtime, bootstrapPorts)
	if err != nil {
		return nil, controllerErr(fmt.Errorf("failed to encode the bootstrap validation inputs: %w", err))
	}

	return &BootstrapOverlayOutcome{
		ConfigMapName:    cm.Name,
		ManagedPathsMode: mode,
		ManagedPaths:     res.ManagedPaths,
		BootstrapPorts:   bootstrapPorts,
		checksum:         checksum,
		bootstrap:        string(merged),
		validationInputs: inputs,
	}, nil
}

// ReserveServicePorts removes from the rendered Service each Gateway listener port in
// listenerPorts that the merged bootstrap listens on. It records the removed ports on
// outcome. A static listener in the bootstrap uses those ports, so the translator
// rejects the Gateway listeners on them. The default reserved ports are never on the
// Service.
//
// Call it after the object overlays, so a serviceOverlay cannot add a removed port
// back. Call it only when the proxy runs the merged bootstrap (see
// BootstrapMountProblem).
//
// It returns a *BootstrapOverlayError when this would leave the Service with no
// ports, because a Service with no ports cannot be applied.
func ReserveServicePorts(objs []client.Object, outcome *BootstrapOverlayOutcome, listenerPorts []int32) error {
	// Leave off the ports the merged bootstrap listens on.
	colliding := listenerPortsIn(listenerPorts, outcome.BootstrapPorts)
	removed, err := removeServicePorts(objs, colliding)

	// When the bootstrap uses every Service port, name the ports so the overlay can be
	// fixed. The proxy keeps running its current bootstrap.
	if errors.Is(err, ErrNoValidPorts) {
		return &BootstrapOverlayError{
			Reason:        conditions.KgatewayReasonBootstrapValidationFailed,
			ConfigMapName: outcome.ConfigMapName,
			Err: fmt.Errorf(
				"the merged bootstrap listens on every Gateway listener port (%s), which would leave the Gateway's Service with no ports; move the bootstrap's static listener or add a Gateway listener on another port",
				joinPorts(colliding)),
		}
	}
	if err != nil {
		return err
	}
	outcome.RemovedServicePorts = removed
	return nil
}

// BootstrapRevisions holds the live generated ConfigMap that stores a Gateway's
// bootstrap revisions, and the revisions in use.
type BootstrapRevisions struct {
	// Live is the Gateway's generated bootstrap ConfigMap in the cluster. It is nil
	// before the ConfigMap exists.
	Live *corev1.ConfigMap
	// InUse lists the checksums of the bootstrap revisions in use. They come from:
	//   - the Gateway's pods that have not exited
	//   - the ReplicaSets of its proxy Deployment with replicas above zero, which can
	//     still create a pod
	InUse []string
	// Previous is the checksum of the current revision in Live (see
	// currentBootstrapRevision), or "" when there is none. The proxy Deployment's
	// template can still name this revision. A ReplicaSet or pod created from that
	// template may not be in InUse yet. So the next ConfigMap written keeps this
	// revision when there is room for it. Previous is read from Live on each
	// reconcile, so after a write makes another revision current, Previous names
	// that one.
	Previous string
}

// currentBootstrapRevision returns the checksum of the revision key in cm whose
// content matches envoy.yaml. It returns "" when cm is nil or no key matches.
func currentBootstrapRevision(cm *corev1.ConfigMap) string {
	// Find the bootstrap.
	if cm == nil {
		return ""
	}
	bootstrap, ok := cm.Data[bootstrapConfigKey]
	if !ok {
		return ""
	}

	// Find the revision key that holds it.
	for _, key := range slices.Sorted(maps.Keys(cm.Data)) {
		sum, isRevision := strings.CutPrefix(key, bootstrapRevisionPrefix)
		if !isRevision {
			continue
		}
		sum, isRevision = strings.CutSuffix(sum, bootstrapRevisionSuffix)
		if isRevision && cm.Data[key] == bootstrap {
			return sum
		}
	}
	return ""
}

// bootstrapConfigMapTooLargeEventReason is the reason of the Warning event recorded on
// a Gateway without bootstrap overlays when its generated bootstrap ConfigMap would
// exceed the API server's size limit. That Gateway has no
// kgateway.dev/BootstrapApplied condition, so the event is the only report.
const bootstrapConfigMapTooLargeEventReason = "BootstrapConfigMapTooLarge"

// BootstrapConfigMapTooLargeError reports that the generated bootstrap ConfigMap, with
// the revisions it must keep, would exceed the API server's size limit. None of the
// Gateway's objects are deployed.
//   - For a Gateway with bootstrap overlays, it is wrapped in a *BootstrapOverlayError.
//   - For a Gateway without them, it is returned as is. The reconciler reports it as a
//     Warning event.
type BootstrapConfigMapTooLargeError struct {
	ConfigMapName string
	// Proxy is the proxy the deployer rendered but did not deploy.
	Proxy RenderedProxy
	Err   error
}

// Events returns the Warning event that reports the failure for a Gateway without
// bootstrap overlays.
func (e *BootstrapConfigMapTooLargeError) Events() []deployer.ReportEvent {
	return []deployer.ReportEvent{{
		Type:   corev1.EventTypeWarning,
		Reason: bootstrapConfigMapTooLargeEventReason,
		Action: writeBootstrapRevisionAction,
		Note:   "Deployed none of the Gateway's objects: " + e.Error(),
	}}
}

func (e *BootstrapConfigMapTooLargeError) Error() string {
	return e.Err.Error()
}

func (e *BootstrapConfigMapTooLargeError) Unwrap() error {
	return e.Err
}

// WriteBootstrapRevision writes the merged bootstrap from ApplyBootstrapOverlays as its
// own revision, under the envoy-<checksum>.yaml key of the generated ConfigMap. It
// points INPUT_CONF on the proxy container at that key. A pod then always reads the
// bootstrap that matches its checksum annotation, even when its container restarts
// during a rollout. It also writes the validation inputs to the ConfigMap's
// validation key and to the pod template.
//
// It keeps these earlier revisions from the live ConfigMap:
//   - each revision in revs.InUse that the live ConfigMap holds
//   - revs.Previous, when there is room for it
//
// It leaves out all other revisions, so applying the ConfigMap removes them.
//
// Call it after the object overlays, and only when the proxy mounts the generated
// ConfigMap (see BootstrapMountProblem). It returns a *BootstrapOverlayError when no
// bootstrap ConfigMap was rendered, or when the ConfigMap would exceed the API
// server's size limit.
func WriteBootstrapRevision(objs []client.Object, outcome *BootstrapOverlayOutcome, revs BootstrapRevisions) error {
	// Write the validation inputs.
	cm := findBootstrapConfigMap(objs)
	if cm == nil {
		return &BootstrapOverlayError{
			Reason: conditions.KgatewayReasonBootstrapValidationFailed,
			Err:    errors.New("the controller failed to apply the bootstrap overlay; this is a kgateway defect, not a problem with the overlay: no bootstrap ConfigMap was rendered"),
		}
	}
	cm.Data[bootstrapoverlay.ValidationKey] = outcome.validationInputs
	setPodTemplateAnnotation(objs, bootstrapoverlay.ValidationAnnotation, outcome.validationInputs)

	// Set the checksum annotation again. An object overlay may have replaced the value
	// that ApplyBootstrapOverlays set, and the annotation must match the revision key.
	setPodTemplateAnnotation(objs, bootstrapChecksumAnnotation, outcome.checksum)

	// Write this revision and the earlier ones in use.
	return outcome.wrapTooLarge(writeBootstrapRevisions(objs, cm, outcome.checksum, outcome.bootstrap, revs, true))
}

// WriteGeneratedBootstrapRevision is WriteBootstrapRevision for a Gateway without
// bootstrap overlays. It writes the generated bootstrap as its own revision, named by
// the bootstrap's SHA-256, and points INPUT_CONF at it. It sets the pod template's
// checksum annotation to the same SHA-256. A proxy then reads its bootstrap from a
// revision key with or without overlays. It writes no validation inputs.
//
// It does nothing when no bootstrap ConfigMap is rendered. It returns a
// *BootstrapConfigMapTooLargeError when the ConfigMap would exceed the API server's
// size limit.
func WriteGeneratedBootstrapRevision(objs []client.Object, revs BootstrapRevisions) error {
	// Find the generated bootstrap.
	cm := findBootstrapConfigMap(objs)
	if cm == nil {
		return nil
	}

	// Name the revision by the bootstrap's SHA-256, and set the pod template's checksum
	// annotation to it, so the key matches the annotation on the pods. Helm sets the
	// annotation to the same value, but a pod annotation from the Gateway or its
	// GatewayParameters with the same name replaces Helm's.
	checksum := bootstrapChecksum(cm.Data[bootstrapConfigKey])
	setPodTemplateAnnotation(objs, bootstrapChecksumAnnotation, checksum)

	// Write this revision and the earlier ones in use.
	return writeBootstrapRevisions(objs, cm, checksum, cm.Data[bootstrapConfigKey], revs, false)
}

// KeepBootstrapRevisions is for a proxy that does not read the generated ConfigMap
// (see BootstrapMountProblem). It writes no revision for the current bootstrap and
// does not set INPUT_CONF. envoyinit then reads envoy.yaml from what the proxy mounts,
// or the file named by an INPUT_CONF from the GatewayParameters.
//
// It keeps these earlier revisions from the live ConfigMap, so pods that still mount
// the generated ConfigMap keep reading their own:
//   - each revision in revs.InUse that the live ConfigMap holds
//   - revs.Previous, when there is room for it
//
// No revision is made current, so revs.Previous stays the same on each reconcile
// until envoy.yaml changes.
//
// outcome is nil for a Gateway without bootstrap overlays. When the ConfigMap would
// exceed the API server's size limit, it returns a *BootstrapOverlayError, or a
// *BootstrapConfigMapTooLargeError for a Gateway without overlays.
func KeepBootstrapRevisions(objs []client.Object, outcome *BootstrapOverlayOutcome, revs BootstrapRevisions) error {
	cm := findBootstrapConfigMap(objs)
	if cm == nil {
		return nil
	}
	return outcome.wrapTooLarge(writeBootstrapRevisions(objs, cm, "", cm.Data[bootstrapConfigKey], revs, outcome != nil))
}

// writeBootstrapRevisions writes bootstrap under the revision key for checksum and
// points INPUT_CONF on the proxy container at it. With an empty checksum it does
// neither. It then copies these earlier revisions from revs.Live:
//   - each revision in revs.InUse
//   - revs.Previous, when there is room for it
//
// Last, it checks the API server's size limit. A revision in use is never dropped to
// make room, because a pod that reads it would wait for it when its container
// restarts. hasOverlays says whether the Gateway has bootstrap overlays. It changes
// only the error message.
func writeBootstrapRevisions(objs []client.Object, cm *corev1.ConfigMap, checksum, bootstrap string, revs BootstrapRevisions, hasOverlays bool) error {
	// Write this revision, and point the proxy at it.
	if checksum != "" {
		key := bootstrapRevisionKey(checksum)
		cm.Data[key] = bootstrap
		setProxyEnv(objs, inputConfigEnv, path.Join(bootstrapMountPath, key))
	}

	// Keep each earlier revision in use that the live ConfigMap holds.
	earlierCount, earlierSize := 0, 0
	for _, sum := range slices.Compact(slices.Sorted(slices.Values(revs.InUse))) {
		if sum == "" || sum == checksum || revs.Live == nil {
			continue
		}
		if prev, ok := revs.Live.Data[bootstrapRevisionKey(sum)]; ok {
			cm.Data[bootstrapRevisionKey(sum)] = prev
			earlierCount++
			earlierSize += len(prev)
		}
	}

	// Keep revs.Previous only when it fits under the size limit. No pod or ReplicaSet
	// is known to use it, so it is never the reason the size check fails.
	prevKey := bootstrapRevisionKey(revs.Previous)
	if _, written := cm.Data[prevKey]; revs.Previous != "" && !written && revs.Live != nil {
		if prev, ok := revs.Live.Data[prevKey]; ok && configMapDataSize(cm)+len(prev) <= maxConfigMapDataSize {
			cm.Data[prevKey] = prev
		}
	}

	// Check the API server's size limit.
	size := configMapDataSize(cm)
	if size <= maxConfigMapDataSize {
		return nil
	}
	msg := fmt.Sprintf("the generated ConfigMap %q would hold %d bytes, more than the %d bytes the API server allows; the new bootstrap takes %d bytes",
		cm.Name, size, maxConfigMapDataSize, len(bootstrap))
	switch {
	case earlierCount > 0:
		msg += fmt.Sprintf(", and %d earlier bootstrap revisions that proxy pods or ReplicaSets still use take %d bytes; the change applies once the rollout finishes, or once the Gateway's old ReplicaSets are scaled down or their pods deleted",
			earlierCount, earlierSize)
	case hasOverlays:
		msg += "; make the bootstrap overlay smaller"
	}
	return &BootstrapConfigMapTooLargeError{ConfigMapName: cm.Name, Err: errors.New(msg)}
}

// wrapTooLarge wraps err in a *BootstrapOverlayError when err is a
// *BootstrapConfigMapTooLargeError and the Gateway has bootstrap overlays (o is not
// nil). The failure is then reported on the kgateway.dev/BootstrapApplied condition.
// Otherwise it returns err unchanged.
func (o *BootstrapOverlayOutcome) wrapTooLarge(err error) error {
	tooLarge, ok := errors.AsType[*BootstrapConfigMapTooLargeError](err)
	if !ok || o == nil {
		return err
	}
	return &BootstrapOverlayError{
		Reason:            conditions.KgatewayReasonBootstrapValidationFailed,
		ConfigMapName:     tooLarge.ConfigMapName,
		ManagedPaths:      o.ManagedPaths,
		managedPathsKnown: true,
		Err:               tooLarge,
	}
}

// BootstrapMountProblem returns why the proxy container of the Deployment in objs does
// not read the generated ConfigMap cmName at /etc/envoy, or "" when it does. In these
// cases, for example, the proxy does not run the merged bootstrap:
//   - An object overlay points the bootstrap volume at another ConfigMap, or mounts
//     another volume at /etc/envoy.
//   - The GatewayParameters env or an object overlay sets INPUT_CONF to a path outside
//     /etc/envoy. INPUT_CONF names the file envoyinit reads.
//   - The GatewayParameters extraVolumeMounts or an object overlay mounts another
//     volume inside /etc/envoy, over the file envoyinit reads.
//
// Call it before the controller sets INPUT_CONF on the container.
func BootstrapMountProblem(objs []client.Object, cmName string) string {
	// Find the proxy container.
	dep := findDeployment(objs)
	if dep == nil {
		return "no proxy Deployment is rendered"
	}
	podSpec := dep.Spec.Template.Spec
	i := slices.IndexFunc(podSpec.Containers, func(c corev1.Container) bool { return c.Name == wellknown.KgatewayContainerName })
	if i < 0 {
		return fmt.Sprintf("a deploymentOverlay removes the %s container", wellknown.KgatewayContainerName)
	}
	container := podSpec.Containers[i]

	// Find what the container mounts at /etc/envoy.
	j := slices.IndexFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool { return path.Clean(m.MountPath) == bootstrapMountPath })
	if j < 0 {
		return fmt.Sprintf("a deploymentOverlay removes the %s container's mount at %s", wellknown.KgatewayContainerName, bootstrapMountPath)
	}
	mount := container.VolumeMounts[j]
	k := slices.IndexFunc(podSpec.Volumes, func(v corev1.Volume) bool { return v.Name == mount.Name })

	// Check that it is the whole generated ConfigMap.
	switch {
	case k < 0 || podSpec.Volumes[k].ConfigMap == nil:
		return fmt.Sprintf("a deploymentOverlay mounts volume %q at %s, which is not the generated ConfigMap %q", mount.Name, bootstrapMountPath, cmName)
	case podSpec.Volumes[k].ConfigMap.Name != cmName:
		return fmt.Sprintf("a deploymentOverlay mounts ConfigMap %q at %s instead of the generated ConfigMap %q",
			podSpec.Volumes[k].ConfigMap.Name, bootstrapMountPath, cmName)
	case mount.SubPath != "" || mount.SubPathExpr != "":
		return fmt.Sprintf("a deploymentOverlay mounts only part of the generated ConfigMap %q at %s", cmName, bootstrapMountPath)
	case len(podSpec.Volumes[k].ConfigMap.Items) > 0:
		return fmt.Sprintf("a deploymentOverlay mounts only some keys of the generated ConfigMap %q at %s", cmName, bootstrapMountPath)
	}

	// Find the file the proxy reads without the controller's INPUT_CONF. It is
	// /etc/envoy/envoy.yaml, unless the container sets INPUT_CONF. The rendered
	// Deployment has no INPUT_CONF, so one here comes from the GatewayParameters env or
	// an object overlay. When it is set more than once, the last value applies. An
	// INPUT_CONF set with valueFrom has an empty Value, which path.Clean turns into
	// ".", a path outside /etc/envoy.
	bootstrapFile := path.Join(bootstrapMountPath, bootstrapConfigKey)
	for _, e := range container.Env {
		if e.Name == inputConfigEnv {
			bootstrapFile = path.Clean(e.Value)
		}
	}

	// Check that the file is inside /etc/envoy.
	if !strings.HasPrefix(bootstrapFile, bootstrapMountPath+"/") {
		return fmt.Sprintf("the %s container's env sets %s to a path outside %s, so the proxy reads its bootstrap from that file and not from the generated ConfigMap %q",
			wellknown.KgatewayContainerName, inputConfigEnv, bootstrapMountPath, cmName)
	}

	// Check that no other volume mounted inside /etc/envoy holds the file. Such a
	// volume is mounted at the file's path or at a directory above it. Other mounts
	// inside /etc/envoy do not cover the file, and the controller later replaces the
	// container's INPUT_CONF with its own.
	for n, m := range container.VolumeMounts {
		mountPath := path.Clean(m.MountPath)
		inside := strings.HasPrefix(mountPath, bootstrapMountPath+"/")
		holdsFile := bootstrapFile == mountPath || strings.HasPrefix(bootstrapFile, mountPath+"/")
		if n != j && inside && holdsFile {
			return fmt.Sprintf("the %s container mounts volume %q at %s, so the proxy reads its bootstrap file %s from that volume and not from the generated ConfigMap %q",
				wellknown.KgatewayContainerName, m.Name, mountPath, bootstrapFile, cmName)
		}
	}
	return ""
}

// bootstrapChecksum returns the hex SHA-256 of a bootstrap. It names the bootstrap's
// revision key, and it is the value of the pod template's checksum annotation.
func bootstrapChecksum(bootstrap string) string {
	sum := sha256.Sum256([]byte(bootstrap))
	return hex.EncodeToString(sum[:])
}

// bootstrapRevisionKey returns the generated ConfigMap's key for the bootstrap with
// checksum sum.
func bootstrapRevisionKey(sum string) string {
	return bootstrapRevisionPrefix + sum + bootstrapRevisionSuffix
}

// configMapDataSize returns the total size of the values in cm's Data and BinaryData.
// The API server limits this size.
func configMapDataSize(cm *corev1.ConfigMap) int {
	size := 0
	for _, v := range cm.Data {
		size += len(v)
	}
	for _, v := range cm.BinaryData {
		size += len(v)
	}
	return size
}

// listenerPortsIn returns each of listenerPorts that is in ports, in order.
func listenerPortsIn(listenerPorts []int32, ports []uint32) []int32 {
	var out []int32
	for _, p := range listenerPorts {
		if slices.Contains(ports, uint32(p)) { //nolint:gosec // G115: listener ports are positive
			out = append(out, p)
		}
	}
	return out
}

// bootstrapOverlays returns the bootstrap overlays of the resolved GatewayParameters,
// GatewayClass first, so that the Gateway's overlay wins a conflict.
func (r *resolvedKgatewayParameters) bootstrapOverlays() []bootstrapoverlay.Overlay {
	var out []bootstrapoverlay.Overlay
	for _, gwp := range []*kgateway.GatewayParameters{r.gatewayClassGWP, r.gatewayGWP} {
		if gwp == nil {
			continue
		}
		overlay := gwp.Spec.GetKube().GetEnvoyContainer().GetBootstrap().GetOverlay()
		if overlay == nil {
			continue
		}

		// A GatewayParameters referenced by both the GatewayClass and the Gateway applies once.
		source := bootstrapoverlay.Source{Namespace: gwp.Namespace, Name: gwp.Name}
		if slices.ContainsFunc(out, func(o bootstrapoverlay.Overlay) bool { return o.Source == source }) {
			continue
		}
		out = append(out, bootstrapoverlay.Overlay{Source: source, Raw: overlay.Value.Raw})
	}
	return out
}

// bootstrapAppliedCondition returns the kgateway.dev/BootstrapApplied condition for
// overlays that were applied. mountProblem is the result of BootstrapMountProblem for
// the final objects, after the object overlays.
func bootstrapAppliedCondition(gw *gwv1.Gateway, outcome *BootstrapOverlayOutcome, mountProblem string) metav1.Condition {
	cond := metav1.Condition{
		Type:               conditions.KgatewayConditionBootstrapApplied,
		ObservedGeneration: gw.Generation,
	}

	// When the proxy does not read the generated ConfigMap, the overlays have no effect.
	if mountProblem != "" {
		cond.Status = metav1.ConditionFalse
		cond.Reason = conditions.KgatewayReasonBootstrapNotMounted
		cond.Message = fmt.Sprintf("The bootstrap overlay is not in effect: %s. Routes are validated against Envoy's defaults, not the overlay.", mountProblem)
		return cond
	}

	// Report the managed paths the overlays set. Under PRUNE they were dropped.
	// Otherwise they applied.
	cond.Status = metav1.ConditionTrue
	cond.Reason = conditions.KgatewayReasonBootstrapApplied
	msg := []string{"The bootstrap overlay is applied."}
	switch {
	case len(outcome.ManagedPaths) == 0:
	case outcome.ManagedPathsMode == apisettings.BootstrapOverlayManagedPathsPrune:
		cond.Reason = conditions.KgatewayReasonBootstrapPathsIgnored
		msg = append(msg, fmt.Sprintf(
			"These paths were dropped from it because kgateway manages them: %s.",
			joinManagedPaths(outcome.ManagedPaths)))
	default:
		cond.Reason = conditions.KgatewayReasonBootstrapManagedPathsOverridden
		msg = append(msg, fmt.Sprintf(
			"It sets paths kgateway manages, which can disconnect the proxy from the controller or break its probes: %s.",
			joinManagedPaths(outcome.ManagedPaths)))
	}

	// Report each listener port left off the Service.
	if len(outcome.RemovedServicePorts) > 0 {
		msg = append(msg, fmt.Sprintf(
			"A static listener in the bootstrap uses Gateway listener port(s) %s, so those ports are left off the Service and the Gateway listeners on them are rejected.",
			joinPorts(outcome.RemovedServicePorts)))
	}
	cond.Message = strings.Join(msg, " ")
	return cond
}

// bootstrapOverlayEvents returns the Warning events for the
// kgateway.dev/BootstrapApplied condition cond. When the proxy does not read the
// generated ConfigMap, it returns one event with the condition's message. Otherwise it
// returns one event for each managed path the overlays set.
func bootstrapOverlayEvents(cond metav1.Condition, outcome *BootstrapOverlayOutcome) []deployer.ReportEvent {
	// When the proxy does not read the overlays, report only that.
	if cond.Reason == conditions.KgatewayReasonBootstrapNotMounted {
		return []deployer.ReportEvent{bootstrapOverlayEvent(cond.Reason, cond.Message)}
	}

	// Report each managed path the overlays set.
	var out []deployer.ReportEvent
	for _, p := range outcome.ManagedPaths {
		if outcome.ManagedPathsMode == apisettings.BootstrapOverlayManagedPathsPrune {
			out = append(out, bootstrapOverlayEvent(conditions.KgatewayReasonBootstrapPathsIgnored,
				fmt.Sprintf("Dropped %s from the bootstrap overlay because kgateway manages it.", p)))
			continue
		}
		out = append(out, bootstrapOverlayEvent(conditions.KgatewayReasonBootstrapManagedPathsOverridden,
			fmt.Sprintf("Applied a bootstrap overlay that sets %s, which kgateway manages.", p)))
	}
	return out
}

func bootstrapOverlayEvent(reason, note string) deployer.ReportEvent {
	return deployer.ReportEvent{
		Type:   corev1.EventTypeWarning,
		Reason: reason,
		Action: applyBootstrapOverlaysAction,
		Note:   note,
	}
}

// joinPorts returns ports as a comma-separated list.
func joinPorts(ports []int32) string {
	out := make([]string, 0, len(ports))
	for _, p := range ports {
		out = append(out, strconv.Itoa(int(p)))
	}
	return strings.Join(out, ", ")
}

func joinManagedPaths(paths []bootstrapoverlay.ManagedPath) string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, p.String())
	}
	return strings.Join(out, ", ")
}

// findBootstrapConfigMap returns the rendered ConfigMap that holds the bootstrap.
func findBootstrapConfigMap(objs []client.Object) *corev1.ConfigMap {
	for _, obj := range objs {
		if cm, ok := obj.(*corev1.ConfigMap); ok {
			if _, ok := cm.Data[bootstrapConfigKey]; ok {
				return cm
			}
		}
	}
	return nil
}

// findDeployment returns the first rendered Deployment, which is the proxy Deployment.
func findDeployment(objs []client.Object) *appsv1.Deployment {
	for _, obj := range objs {
		if dep, ok := obj.(*appsv1.Deployment); ok {
			return dep
		}
	}
	return nil
}

// setProxyEnv sets the environment variable name to value on the proxy container of
// each rendered Deployment, replacing any value it has.
func setProxyEnv(objs []client.Object, name, value string) {
	for _, obj := range objs {
		dep, ok := obj.(*appsv1.Deployment)
		if !ok {
			continue
		}
		for i := range dep.Spec.Template.Spec.Containers {
			c := &dep.Spec.Template.Spec.Containers[i]
			if c.Name != wellknown.KgatewayContainerName {
				continue
			}
			c.Env = slices.DeleteFunc(c.Env, func(e corev1.EnvVar) bool { return e.Name == name })
			c.Env = append(c.Env, corev1.EnvVar{Name: name, Value: value})
		}
	}
}

// setPodTemplateAnnotation sets an annotation on each rendered Deployment's pod template.
func setPodTemplateAnnotation(objs []client.Object, key, value string) {
	for _, obj := range objs {
		dep, ok := obj.(*appsv1.Deployment)
		if !ok {
			continue
		}
		if dep.Spec.Template.Annotations == nil {
			dep.Spec.Template.Annotations = map[string]string{}
		}
		dep.Spec.Template.Annotations[key] = value
	}
}

// removeServicePorts removes each Service port whose target port is in ports, and
// returns the removed ports in order. It returns ErrNoValidPorts when that leaves a
// Service with no ports.
func removeServicePorts(objs []client.Object, ports []int32) ([]int32, error) {
	if len(ports) == 0 {
		return nil, nil
	}
	var removed []int32
	for _, obj := range objs {
		svc, ok := obj.(*corev1.Service)
		if !ok {
			continue
		}
		svc.Spec.Ports = slices.DeleteFunc(svc.Spec.Ports, func(p corev1.ServicePort) bool {
			if slices.Contains(ports, p.TargetPort.IntVal) {
				removed = append(removed, p.TargetPort.IntVal)
				return true
			}
			return false
		})
		if len(svc.Spec.Ports) == 0 {
			return nil, ErrNoValidPorts
		}
	}
	return removed, nil
}
