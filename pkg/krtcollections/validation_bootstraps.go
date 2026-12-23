package krtcollections

import (
	"cmp"
	"fmt"
	"slices"

	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/bootstrapoverlay"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/validate"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
	krtpkg "github.com/kgateway-dev/kgateway/v2/pkg/utils/krtutil"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils"
)

// GatewayValidation holds the inputs that the translator validates a Gateway's
// configuration with. They are read from the ValidationKey of the Gateway's
// generated bootstrap ConfigMap. They describe the bootstrap that new proxy pods
// start with.
type GatewayValidation struct {
	Gateway types.NamespacedName
	// Inputs is nil when the Gateway's bootstrap uses Envoy's defaults and listens
	// only on the default reserved ports.
	Inputs *ir.GatewayValidationInputs
}

func (g GatewayValidation) ResourceName() string {
	return g.Gateway.String()
}

// Equals compares the validation inputs, not the ConfigMap they are read from. A
// change to another key of the ConfigMap then does not update the collections that
// depend on this one.
func (g GatewayValidation) Equals(in GatewayValidation) bool {
	return g.Gateway == in.Gateway && g.Inputs.Equals(in.Inputs)
}

// GatewayRunningBootstraps lists the bootstrap revisions that a Gateway's proxy pods
// run. Pods that have exited are left out.
type GatewayRunningBootstraps struct {
	Gateway types.NamespacedName
	// Revisions holds the distinct bootstrapoverlay.ChecksumAnnotation values of the
	// Gateway's running pods, sorted.
	Revisions []string
}

func (g GatewayRunningBootstraps) ResourceName() string {
	return g.Gateway.String()
}

// Equals compares the revisions, not the pods they are read from. A pod becoming
// Ready then does not update the collections that depend on this one.
func (g GatewayRunningBootstraps) Equals(in GatewayRunningBootstraps) bool {
	return g.Gateway == in.Gateway && slices.Equal(g.Revisions, in.Revisions)
}

// newGatewayValidation builds each Gateway's validation inputs from
// the ValidationKey of the generated bootstrap ConfigMap the Gateway owns.
func newGatewayValidation(
	gateways krt.Collection[gatewaySpec],
	configMaps krt.Collection[*corev1.ConfigMap],
	krtOpts krtutil.KrtOptions,
) krt.Collection[GatewayValidation] {
	// Index the ConfigMaps that hold validation inputs by the Gateway that owns them.
	configMapsByGateway := krtpkg.UnnamedIndex(configMaps, func(cm *corev1.ConfigMap) []types.NamespacedName {
		if _, ok := cm.Data[bootstrapoverlay.ValidationKey]; !ok {
			return nil
		}
		var out []types.NamespacedName
		for _, ref := range cm.OwnerReferences {
			gv, err := schema.ParseGroupVersion(ref.APIVersion)
			if err == nil && gv.Group == wellknown.GatewayGroup && ref.Kind == wellknown.GatewayKind {
				out = append(out, types.NamespacedName{Namespace: cm.Namespace, Name: ref.Name})
			}
		}
		return out
	})

	return krt.NewCollection(gateways, func(kctx krt.HandlerContext, spec gatewaySpec) *GatewayValidation {
		gw := types.NamespacedName{Namespace: spec.gw.Namespace, Name: spec.gw.Name}
		configMaps := krt.Fetch(kctx, configMaps, krt.FilterIndex(configMapsByGateway, gw))
		return &GatewayValidation{Gateway: gw, Inputs: currentValidationInputs(gw, configMaps)}
	}, krtOpts.ToOptions("GatewayValidation")...)
}

// newGatewayRunningBootstraps builds each Gateway's running bootstrap revisions from
// the checksum annotations of its proxy pods.
func newGatewayRunningBootstraps(
	gateways krt.Collection[gatewaySpec],
	pods krt.Collection[WrappedPod],
	krtOpts krtutil.KrtOptions,
) krt.Collection[GatewayRunningBootstraps] {
	// Index pods by the Gateway name label that the proxy Deployment sets. The label
	// holds the Gateway's name, shortened to fit a label value.
	podsByGateway := krtpkg.UnnamedIndex(pods, func(pod WrappedPod) []types.NamespacedName {
		name, ok := pod.Labels[wellknown.GatewayNameLabel]
		if !ok {
			return nil
		}
		return []types.NamespacedName{{Namespace: pod.Namespace, Name: name}}
	})

	return krt.NewCollection(gateways, func(kctx krt.HandlerContext, spec gatewaySpec) *GatewayRunningBootstraps {
		gw := types.NamespacedName{Namespace: spec.gw.Namespace, Name: spec.gw.Name}
		podKey := types.NamespacedName{Namespace: gw.Namespace, Name: kubeutils.SafeGatewayLabelValue(gw.Name)}
		pods := krt.Fetch(kctx, pods, krt.FilterIndex(podsByGateway, podKey))
		return &GatewayRunningBootstraps{Gateway: gw, Revisions: runningRevisions(pods)}
	}, krtOpts.ToOptions("GatewayRunningBootstraps")...)
}

// currentValidationInputs returns the validation inputs in the ValidationKey of the
// Gateway's generated bootstrap ConfigMap. It returns nil when no ConfigMap has the
// key, when the key does not decode, or when the inputs set nothing. Envoy's
// defaults and the default reserved ports then apply.
func currentValidationInputs(gw types.NamespacedName, configMaps []*corev1.ConfigMap) *ir.GatewayValidationInputs {
	if len(configMaps) == 0 {
		return nil
	}

	// The deployer writes one generated ConfigMap per Gateway. If another ConfigMap
	// that the Gateway owns also has the key, use the first one by name.
	cm := slices.MinFunc(configMaps, func(a, b *corev1.ConfigMap) int { return cmp.Compare(a.Name, b.Name) })
	inputs, err := bootstrapoverlay.DecodeValidationInputs(cm.Data[bootstrapoverlay.ValidationKey])
	if err != nil {
		logger.Error("ignoring the bootstrap validation inputs; validating the Gateway's routes with Envoy's defaults",
			"gateway", gw, "configmap", cm.Name, "error", err)
		return nil
	}

	// A validation runtime that does not parse is replaced with Envoy's defaults. The
	// ports still apply.
	runtime, err := parseRuntime(string(inputs.Runtime))
	if err != nil {
		logger.Error("ignoring a bootstrap validation runtime that does not parse; validating with Envoy's defaults in its place",
			"gateway", gw, "configmap", cm.Name, "error", err)
	}
	if runtime.Encoded == "" && len(inputs.ReservedPorts) == 0 {
		return nil
	}
	return &ir.GatewayValidationInputs{Runtime: runtime, ReservedPorts: inputs.ReservedPorts}
}

// runningRevisions returns the distinct checksums of the pods that have not exited,
// sorted. A pod that has exited does not restart its containers, so its revision is
// not needed.
func runningRevisions(pods []WrappedPod) []string {
	var out []string
	for _, pod := range pods {
		if checksum := pod.Annotations[bootstrapoverlay.ChecksumAnnotation]; !pod.Terminal && checksum != "" {
			out = append(out, checksum)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// podValidationInputsFromAnnotations returns the LocalityPod.ValidationInputs of a
// pod with these annotations:
//   - Without the validation annotation, it returns nil.
//   - An annotation that does not decode gives Envoy's defaults and the default
//     reserved ports.
//   - A validation runtime that does not parse gives Envoy's defaults with the
//     annotation's ports.
//   - Otherwise, it returns the validation runtime and ports of the bootstrap that
//     the pod started with.
func podValidationInputsFromAnnotations(annotations map[string]string) *ir.PodValidationInputs {
	// The client uses defaultPodValidationInputs for a pod without the annotation.
	annotation, ok := annotations[bootstrapoverlay.ValidationAnnotation]
	if !ok {
		return nil
	}

	// An annotation that does not decode is ignored as a whole.
	inputs, err := bootstrapoverlay.DecodeValidationInputs(annotation)
	if err != nil {
		logger.Error("ignoring a pod's bootstrap validation annotation; comparing the pod as Envoy's defaults", "error", err)
		return defaultPodValidationInputs()
	}

	// A validation runtime that does not parse is replaced with Envoy's defaults.
	runtime, err := parseRuntime(string(inputs.Runtime))
	if err != nil {
		logger.Error("ignoring a pod's bootstrap validation runtime; comparing the pod as Envoy's defaults", "error", err)
	}
	return &ir.PodValidationInputs{Runtime: runtime.Encoded, Ports: inputs.ReservedPorts}
}

// defaultPodValidationInputs returns the validation inputs of a pod without the
// validation annotation. Such a pod uses Envoy's defaults and listens on the default
// reserved ports.
func defaultPodValidationInputs() *ir.PodValidationInputs {
	return &ir.PodValidationInputs{Ports: validate.DefaultReservedPorts()}
}

// parseRuntime normalizes and parses an encoded validation runtime. If the runtime
// does not parse, parseRuntime returns an empty runtime, which means Envoy's
// defaults, and the parse error.
func parseRuntime(runtime string) (ir.ValidationRuntime, error) {
	// A validation runtime that sets nothing needs no parsing.
	runtime = normalizeValidationRuntime(runtime)
	if runtime == "" {
		return ir.ValidationRuntime{}, nil
	}

	// Parse it.
	bs, err := bootstrapoverlay.ParseValidationRuntime(runtime)
	if err != nil {
		return ir.ValidationRuntime{}, fmt.Errorf("parsing the validation runtime: %w", err)
	}
	return ir.ValidationRuntime{Encoded: runtime, Bootstrap: bs}, nil
}

// normalizeValidationRuntime returns "" for a validation runtime that sets nothing.
func normalizeValidationRuntime(runtime string) string {
	if runtime == bootstrapoverlay.EmptyValidationRuntime {
		return ""
	}
	return runtime
}
