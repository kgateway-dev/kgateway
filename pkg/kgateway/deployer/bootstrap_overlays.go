package deployer

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/conditions"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/deployer"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/bootstrapoverlay"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
)

const (
	// bootstrapConfigKey is the key of the Envoy bootstrap in the generated ConfigMap.
	bootstrapConfigKey = "envoy.yaml"
	// bootstrapMountPath is where the proxy container mounts the generated ConfigMap.
	bootstrapMountPath = "/etc/envoy"
	// bootstrapChecksumAnnotation is the pod template annotation that holds the
	// bootstrap's checksum. The Helm template sets it from the rendered bootstrap.
	bootstrapChecksumAnnotation = bootstrapoverlay.ChecksumAnnotation
	// bootstrapValidatedByAnnotation is the generated ConfigMap's annotation that names
	// the controller version that validated the bootstrap in envoy.yaml.
	bootstrapValidatedByAnnotation = "kgateway.dev/bootstrap-validated-by"
	// inputConfigEnv is the proxy container's environment variable that names the
	// bootstrap file envoyinit reads. Without it, envoyinit reads envoy.yaml.
	inputConfigEnv = "INPUT_CONF"
	// maxConfigMapDataSize is the largest total size of a ConfigMap's values that the
	// API server accepts.
	maxConfigMapDataSize = 1024 * 1024
	// maxMergedBootstrapSize is the largest merged bootstrap that is deployed.
	// envoyinit passes the bootstrap to Envoy as one command-line argument, and Linux
	// limits one argument to 128 KiB with 4 KiB memory pages. The limit leaves 4 KiB for
	// the node locality and the system CA secret that envoyinit adds.
	maxMergedBootstrapSize = 128*1024 - 4*1024

	// applyBootstrapOverlaysAction is the action of each bootstrap overlay event.
	applyBootstrapOverlaysAction = "ApplyBootstrapOverlays"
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
// runs in place of the object overlays.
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
	// ConfigMapName is the name of the Gateway's generated bootstrap ConfigMap. It is
	// empty when no bootstrap ConfigMap was rendered.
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
	// Proxy is the proxy the deployer rendered but did not deploy.
	Proxy RenderedProxy
	// MountProblem is the result of BootstrapMountProblem for the objects the deployer
	// rendered but did not deploy. It is "" when the proxy reads the generated bootstrap
	// or the objects are unknown. When it is set, the proxy would not read the merged
	// bootstrap even if the overlays applied.
	MountProblem string
	// ObjectsErr is the error from post-processing the rendered objects, such as an
	// object overlay that fails to apply. It is nil when post-processing succeeds.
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
	ConfigMapName string
	// ManagedPaths lists each path the control plane manages that the overlays set.
	ManagedPaths []bootstrapoverlay.ManagedPath
	// BootstrapPorts lists the ports the merged bootstrap listens on, sorted. These are
	// the admin port and the port of each static listener address.
	BootstrapPorts []uint32
	// RemovedServicePorts lists the Gateway listener ports left off the Service because
	// the merged bootstrap listens on them. ReserveServicePorts sets it.
	RemovedServicePorts []int32

	// validationInputs is the content of the ConfigMap's validation key.
	validationInputs string
}

// BootstrapOverlayConfig holds the settings ApplyBootstrapOverlays uses.
type BootstrapOverlayConfig struct {
	// Validator validates the merged bootstrap with Envoy. When nil, the merged
	// bootstrap is not validated.
	Validator validator.BootstrapValidator
	// ControllerVersion is the controller's version. It also identifies the Envoy binary
	// that Validator runs, which ships with the controller. When it is empty, the merged
	// bootstrap is always validated.
	ControllerVersion string
	// Live is the generated bootstrap ConfigMap in the cluster, or nil.
	Live *corev1.ConfigMap
}

// alreadyValidated reports whether this controller version already validated merged. It
// did when Live holds merged in envoy.yaml and Live's bootstrapValidatedByAnnotation is
// ControllerVersion. The controller writes both only after Envoy accepts the bootstrap.
func (cfg BootstrapOverlayConfig) alreadyValidated(merged []byte) bool {
	return cfg.ControllerVersion != "" && cfg.Live != nil &&
		cfg.Live.Annotations[bootstrapValidatedByAnnotation] == cfg.ControllerVersion &&
		cfg.Live.Data[bootstrapConfigKey] == string(merged)
}

// ApplyBootstrapOverlays merges overlays, in order, into the bootstrap in the rendered
// bootstrap ConfigMap. It validates the result with Envoy. It sets the Deployment's
// checksum annotation to the merged bootstrap's checksum, so the pods roll. It adds a
// summary of the validation inputs to the merged bootstrap's node metadata (see
// bootstrapoverlay.NodeValidationKey).
//
// Call it before applying the object overlays, so they can still change any object.
// Call WriteValidationInputs and ReserveServicePorts after the object overlays.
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
	rejected := func(paths []bootstrapoverlay.ManagedPath, err error) *BootstrapOverlayError {
		return &BootstrapOverlayError{
			Reason:            conditions.KgatewayReasonBootstrapValidationFailed,
			ConfigMapName:     cm.Name,
			ManagedPaths:      paths,
			managedPathsKnown: true,
			Err:               err,
		}
	}

	// Merge the overlays into it.
	res, err := bootstrapoverlay.Apply(base, overlays)
	if _, ok := errors.AsType[*bootstrapoverlay.InvalidOverlayError](err); ok {
		return nil, invalid(err)
	}
	if err != nil {
		return nil, controllerErr(err)
	}

	// Encode the runtime values from the merged bootstrap's static layers. The
	// translator validates xDS configuration with them, so their size is limited.
	runtime, err := bootstrapoverlay.EncodeRuntimeLayers(bootstrapoverlay.RuntimeLayers(res.Bootstrap))
	if err != nil {
		return nil, controllerErr(fmt.Errorf("failed to encode the runtime layers of the merged bootstrap: %w", err))
	}
	if len(runtime) > bootstrapoverlay.MaxRuntimeLayersSize {
		return nil, invalid(fmt.Errorf(
			"the static runtime layers of the merged bootstrap take %d bytes as JSON, more than the limit of %d; set fewer runtime values in static layers",
			len(runtime), bootstrapoverlay.MaxRuntimeLayersSize))
	}

	// Encode the validation inputs for the ConfigMap's validation key. They hold:
	//   - the runtime values from the static layers
	//   - the ports the bootstrap listens on, where Gateway listeners are rejected
	bootstrapPorts := bootstrapoverlay.ListenerPorts(res.Bootstrap)
	inputs, err := bootstrapoverlay.EncodeValidationInputs(runtime, bootstrapPorts)
	if err != nil {
		return nil, controllerErr(fmt.Errorf("failed to encode the bootstrap validation inputs: %w", err))
	}

	// Add a summary of the validation inputs to the node metadata. The proxy sends it
	// when it connects, so the controller knows which bootstrap the proxy runs.
	bootstrapoverlay.SetNodeValidation(res.Bootstrap, runtime, bootstrapPorts)

	// Marshal the merged bootstrap.
	merged, err := bootstrapoverlay.Marshal(res.Bootstrap)
	if err != nil {
		return nil, controllerErr(fmt.Errorf("failed to marshal the merged bootstrap: %w", err))
	}

	// Check that Envoy can be started with the merged bootstrap. Validation does not
	// find this problem, because it passes the bootstrap to Envoy on stdin.
	if len(merged) > maxMergedBootstrapSize {
		return nil, rejected(res.ManagedPaths, fmt.Errorf(
			"the merged bootstrap takes %d bytes as YAML, more than the limit of %d that the proxy can start Envoy with; make the bootstrap overlay smaller",
			len(merged), maxMergedBootstrapSize))
	}

	// Validate the merged bootstrap with Envoy, unless this controller version already
	// validated it. When ctx has ended, the controller is stopping, so a failure is not
	// reported as a problem with the overlays.
	switch {
	case cfg.Validator == nil:
	case cfg.alreadyValidated(merged):
		logger.Debug("skipping bootstrap validation: this controller version already validated it", "configmap", cm.Namespace+"/"+cm.Name)
	default:
		err := cfg.Validator.ValidateBootstrap(ctx, res.Bootstrap)
		switch {
		case err == nil:
		case errors.Is(err, validator.ErrInvalidBootstrap):
			return nil, rejected(res.ManagedPaths, err)
		case ctx.Err() != nil:
			return nil, fmt.Errorf("stopped validating the merged bootstrap: %w", ctx.Err())
		case errors.Is(err, validator.ErrBootstrapValidatorUnavailable):
			return nil, rejected(res.ManagedPaths, fmt.Errorf(
				"%w; the controller retries after its Deployment or settings change", err))
		default:
			unavailable := rejected(res.ManagedPaths, fmt.Errorf(
				"could not validate the merged bootstrap: %w; the controller retries", err))
			unavailable.Retry = true
			return nil, unavailable
		}
	}

	// Write the merged bootstrap, and roll the pods when it changes. Record the
	// controller version that validated it.
	cm.Data[bootstrapConfigKey] = string(merged)
	if cfg.Validator != nil && cfg.ControllerVersion != "" {
		if cm.Annotations == nil {
			cm.Annotations = map[string]string{}
		}
		cm.Annotations[bootstrapValidatedByAnnotation] = cfg.ControllerVersion
	}
	setPodTemplateAnnotation(rendered, bootstrapChecksumAnnotation, bootstrapChecksum(string(merged)))

	return &BootstrapOverlayOutcome{
		ConfigMapName:    cm.Name,
		ManagedPaths:     res.ManagedPaths,
		BootstrapPorts:   bootstrapPorts,
		validationInputs: inputs,
	}, nil
}

// WriteValidationInputs writes the validation inputs from ApplyBootstrapOverlays to
// the generated ConfigMap's validation key.
//
// Call it after the object overlays, and only when the proxy reads the generated
// ConfigMap (see BootstrapMountProblem). It returns a *BootstrapOverlayError when no
// bootstrap ConfigMap was rendered, or when the ConfigMap would exceed the API
// server's size limit.
func WriteValidationInputs(objs []client.Object, outcome *BootstrapOverlayOutcome) error {
	// Find the generated ConfigMap.
	cm := findBootstrapConfigMap(objs)
	if cm == nil {
		return &BootstrapOverlayError{
			Reason: conditions.KgatewayReasonBootstrapValidationFailed,
			Err:    errors.New("the controller failed to apply the bootstrap overlay; this is a kgateway defect, not a problem with the overlay: no bootstrap ConfigMap was rendered"),
		}
	}

	// Write the validation inputs, then check the API server's size limit.
	cm.Data[bootstrapoverlay.ValidationKey] = outcome.validationInputs
	if size := configMapDataSize(cm); size > maxConfigMapDataSize {
		return &BootstrapOverlayError{
			Reason:            conditions.KgatewayReasonBootstrapValidationFailed,
			ConfigMapName:     cm.Name,
			ManagedPaths:      outcome.ManagedPaths,
			managedPathsKnown: true,
			Err: fmt.Errorf("the generated ConfigMap %q would hold %d bytes, more than the %d bytes the API server allows; make the bootstrap overlay smaller",
				cm.Name, size, maxConfigMapDataSize),
		}
	}
	return nil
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

// BootstrapMountProblem returns why the proxy container of the Deployment in objs does
// not read the generated ConfigMap cmName at /etc/envoy, or "" when it does. In these
// cases, for example, the proxy does not run the merged bootstrap:
//   - An object overlay points the bootstrap volume at another ConfigMap, or mounts
//     another volume at /etc/envoy.
//   - An object overlay sets items on the bootstrap volume that leave out the
//     envoy.yaml key or put it at another file.
//   - The GatewayParameters env or an object overlay sets INPUT_CONF to a file other
//     than /etc/envoy/envoy.yaml. INPUT_CONF names the file envoyinit reads.
//   - The GatewayParameters extraVolumeMounts or an object overlay mounts another
//     volume at /etc/envoy/envoy.yaml.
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

	// Check that it is the generated ConfigMap, with the bootstrap at envoy.yaml.
	switch {
	case k < 0 || podSpec.Volumes[k].ConfigMap == nil:
		return fmt.Sprintf("a deploymentOverlay mounts volume %q at %s, which is not the generated ConfigMap %q", mount.Name, bootstrapMountPath, cmName)
	case podSpec.Volumes[k].ConfigMap.Name != cmName:
		return fmt.Sprintf("a deploymentOverlay mounts ConfigMap %q at %s instead of the generated ConfigMap %q",
			podSpec.Volumes[k].ConfigMap.Name, bootstrapMountPath, cmName)
	case mount.SubPath != "" || mount.SubPathExpr != "":
		return fmt.Sprintf("a deploymentOverlay mounts only part of the generated ConfigMap %q at %s", cmName, bootstrapMountPath)
	case !itemsKeepBootstrapKey(podSpec.Volumes[k].ConfigMap.Items):
		return fmt.Sprintf("a deploymentOverlay sets items on the volume of the generated ConfigMap %q, and they do not put its %s key at %s",
			cmName, bootstrapConfigKey, path.Join(bootstrapMountPath, bootstrapConfigKey))
	}

	// Check that the proxy reads /etc/envoy/envoy.yaml. The container's env can set
	// INPUT_CONF through the GatewayParameters env or an object overlay. When it is set
	// more than once, the last value applies. An empty value is treated as the
	// default, /etc/envoy/envoy.yaml.
	bootstrapFile := path.Join(bootstrapMountPath, bootstrapConfigKey)
	var inputConf *corev1.EnvVar
	for n := range container.Env {
		if container.Env[n].Name == inputConfigEnv {
			inputConf = &container.Env[n]
		}
	}
	switch {
	case inputConf == nil:
	case inputConf.ValueFrom != nil:
		return fmt.Sprintf("the %s container's env sets %s with valueFrom, so the proxy may not read its bootstrap from %s in the generated ConfigMap %q",
			wellknown.KgatewayContainerName, inputConfigEnv, bootstrapFile, cmName)
	case inputConf.Value == "":
	case path.Clean(inputConf.Value) != bootstrapFile:
		return fmt.Sprintf("the %s container's env sets %s to %s, so the proxy reads its bootstrap from that file and not from %s in the generated ConfigMap %q",
			wellknown.KgatewayContainerName, inputConfigEnv, inputConf.Value, bootstrapFile, cmName)
	}

	// Check that no other volume is mounted at /etc/envoy/envoy.yaml. Other mounts
	// inside /etc/envoy do not cover the file.
	for n, m := range container.VolumeMounts {
		if n != j && path.Clean(m.MountPath) == bootstrapFile {
			return fmt.Sprintf("the %s container mounts volume %q at %s, so the proxy reads its bootstrap from that volume and not from the generated ConfigMap %q",
				wellknown.KgatewayContainerName, m.Name, bootstrapFile, cmName)
		}
	}
	return ""
}

// itemsKeepBootstrapKey reports whether a ConfigMap volume with these items has the
// ConfigMap's envoy.yaml key at the file envoy.yaml. A volume without items has every
// key at a file of the same name.
func itemsKeepBootstrapKey(items []corev1.KeyToPath) bool {
	if len(items) == 0 {
		return true
	}
	kept := false
	for _, item := range items {
		if path.Clean(item.Path) != bootstrapConfigKey {
			continue
		}
		if item.Key != bootstrapConfigKey {
			return false
		}
		kept = true
	}
	return kept
}

// bootstrapChecksum returns the hex SHA-256 of a bootstrap. It is the value of the pod
// template's checksum annotation.
func bootstrapChecksum(bootstrap string) string {
	sum := sha256.Sum256([]byte(bootstrap))
	return hex.EncodeToString(sum[:])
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

	// Report the managed paths the overlays set.
	cond.Status = metav1.ConditionTrue
	cond.Reason = conditions.KgatewayReasonBootstrapApplied
	msg := []string{"The bootstrap overlay is applied."}
	if len(outcome.ManagedPaths) > 0 {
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

// removeServicePorts removes each Service port that sends traffic to one of ports on
// the proxy pod (see targetPort). It returns each removed target port once, in order. It
// returns ErrNoValidPorts when that leaves a Service with no ports.
func removeServicePorts(objs []client.Object, ports []int32) ([]int32, error) {
	if len(ports) == 0 {
		return nil, nil
	}
	dep := findDeployment(objs)
	var removed []int32
	for _, obj := range objs {
		svc, ok := obj.(*corev1.Service)
		if !ok {
			continue
		}
		svc.Spec.Ports = slices.DeleteFunc(svc.Spec.Ports, func(p corev1.ServicePort) bool {
			target := targetPort(p, dep)
			if !slices.Contains(ports, target) {
				return false
			}
			if !slices.Contains(removed, target) {
				removed = append(removed, target)
			}
			return true
		})
		if len(svc.Spec.Ports) == 0 {
			return nil, ErrNoValidPorts
		}
	}
	return removed, nil
}

// targetPort returns the pod port that p sends traffic to, as Kubernetes resolves it:
//   - An unset target port defaults to the Service port.
//   - A named target port resolves to the container port in dep with that name and
//     protocol, or to 0 when there is none.
func targetPort(p corev1.ServicePort, dep *appsv1.Deployment) int32 {
	// Resolve an unset or numeric target port.
	switch {
	case p.TargetPort == intstr.IntOrString{} || p.TargetPort == intstr.FromString(""):
		return p.Port
	case p.TargetPort.Type == intstr.Int:
		return p.TargetPort.IntVal
	case dep == nil:
		return 0
	}

	// Resolve a named target port. An unset protocol defaults to TCP.
	protocol := cmp.Or(p.Protocol, corev1.ProtocolTCP)
	for _, c := range dep.Spec.Template.Spec.Containers {
		for _, cp := range c.Ports {
			if cp.Name == p.TargetPort.StrVal && cmp.Or(cp.Protocol, corev1.ProtocolTCP) == protocol {
				return cp.ContainerPort
			}
		}
	}
	return 0
}
