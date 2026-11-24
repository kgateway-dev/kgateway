package bootstrapoverlay

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	"google.golang.org/protobuf/proto"
)

// Source is the resource that holds an overlay. Status messages and events name it.
type Source struct {
	// Kind is the resource's kind. Empty means GatewayParameters.
	Kind      string
	Namespace string
	Name      string
}

// String returns the source as "<kind> <namespace>/<name>".
func (s Source) String() string {
	return fmt.Sprintf("%s %s/%s", cmp.Or(s.Kind, "GatewayParameters"), s.Namespace, s.Name)
}

// Overlay is a partial bootstrap from one resource.
type Overlay struct {
	Source Source
	// Raw is the overlay as JSON.
	Raw []byte
}

// ManagedPath is a path that kgateway manages and that an overlay sets.
type ManagedPath struct {
	// Path is the field path, with list entries identified by name, for example
	// static_resources.clusters[name=xds_cluster].
	Path   string
	Source Source
}

func (p ManagedPath) String() string {
	return fmt.Sprintf("%s (%s)", p.Path, p.Source)
}

// Result is the outcome of applying overlays to a generated bootstrap.
type Result struct {
	Bootstrap *envoybootstrapv3.Bootstrap
	// ManagedPaths lists each managed path the overlays set.
	ManagedPaths []ManagedPath
}

// InvalidOverlayError reports an overlay that cannot be applied.
type InvalidOverlayError struct {
	Source Source
	Err    error
}

func (e *InvalidOverlayError) Error() string {
	return fmt.Sprintf("bootstrap overlay in %s: %v", e.Source, e.Err)
}

func (e *InvalidOverlayError) Unwrap() error {
	return e.Err
}

// Apply merges overlays, in order, onto a copy of base, the generated bootstrap. A
// later overlay wins a conflict with an earlier one. The result lists each managed
// path the overlays set.
//
// When an overlay is invalid, Apply applies nothing. The error is an errors.Join of
// one *InvalidOverlayError for each problem in each invalid overlay.
func Apply(base *envoybootstrapv3.Bootstrap, overlays []Overlay) (*Result, error) {
	// Map each runtime layer name to the source that defines it. An empty source
	// means the generated bootstrap.
	layerOwners := map[string]string{}
	for _, l := range base.GetLayeredRuntime().GetLayers() {
		layerOwners[l.GetName()] = ""
	}

	// Parse and check every overlay before merging any. The error then lists every
	// problem in every overlay. A problem in one overlay does not stop the checks of
	// the others.
	parsed := make([]*envoybootstrapv3.Bootstrap, 0, len(overlays))
	var managed []ManagedPath
	var invalid []error
	for _, o := range overlays {
		// Parse the overlay. If it does not parse, skip the other checks.
		ov, err := parseOverlay(o.Raw)
		if err != nil {
			invalid = append(invalid, &InvalidOverlayError{Source: o.Source, Err: err})
			continue
		}

		// Run every check, so that the error lists each problem in the overlay.
		problems := slices.Concat(
			checkReserved(ov),
			checkNewStaticNames(base, ov),
			claimLayers(ov, o.Source.String(), layerOwners),
		)
		for _, p := range problems {
			invalid = append(invalid, &InvalidOverlayError{Source: o.Source, Err: p})
		}
		if len(problems) > 0 {
			continue
		}

		// Record the managed paths it sets.
		for _, p := range managedPaths(base, ov) {
			managed = append(managed, ManagedPath{Path: p, Source: o.Source})
		}
		parsed = append(parsed, ov)
	}

	// Any invalid overlay stops the merge.
	if len(invalid) > 0 {
		return nil, errors.Join(invalid...)
	}

	// Merge the overlays in order.
	merged := proto.CloneOf(base)
	for _, ov := range parsed {
		mergeOverlay(merged, ov)
	}
	return &Result{Bootstrap: merged, ManagedPaths: managed}, nil
}

// checkReserved returns one error for each of these problems in the overlay:
//   - A static secret has the name the proxy reserves.
//   - A runtime layer is not a static layer.
//   - A name repeats within a list where Envoy requires unique names.
func checkReserved(ov *envoybootstrapv3.Bootstrap) []error {
	var errs []error

	// envoyinit adds this secret in the pod. A second secret with this name fails
	// there as a duplicate.
	if containsName(ov.GetStaticResources().GetSecrets(), systemCASecretName) {
		errs = append(errs, fmt.Errorf("static secret %q is reserved: the proxy adds it for the OS CA bundle", systemCASecretName))
	}

	// Allow only static layers:
	//   - A static layer has its values in the bootstrap, so route validation and
	//     status can use them.
	//   - A disk or RTDS layer reads its values from outside the bootstrap.
	//   - Envoy allows one admin layer, and the generated bootstrap already has it.
	for _, l := range ov.GetLayeredRuntime().GetLayers() {
		if l.GetStaticLayer() == nil {
			errs = append(errs, fmt.Errorf("runtime layer %q sets %s instead of static_layer; a bootstrap overlay can add only static runtime layers", l.GetName(), runtimeLayerKind(l)))
		}
	}

	// Reject a name repeated within one overlay. In a static resource or resource
	// monitor list, the second entry would replace the first. Envoy rejects duplicate
	// runtime layer names at startup.
	sr := ov.GetStaticResources()
	for _, check := range []struct {
		field string
		dups  []string
	}{
		{"static_resources.clusters", duplicates(sr.GetClusters())},
		{"static_resources.listeners", duplicates(sr.GetListeners())},
		{"static_resources.secrets", duplicates(sr.GetSecrets())},
		{"overload_manager.resource_monitors", duplicates(ov.GetOverloadManager().GetResourceMonitors())},
		{"layered_runtime.layers", duplicates(ov.GetLayeredRuntime().GetLayers())},
	} {
		for _, name := range check.dups {
			errs = append(errs, fmt.Errorf("%s has more than one entry named %q", check.field, name))
		}
	}
	return errs
}

// claimLayers records each of the overlay's runtime layer names in owners. It returns
// one error for each name that the generated bootstrap or an earlier overlay already
// uses. Envoy rejects duplicate layer names at startup. A name repeated within the
// overlay is reported by checkReserved, not here.
func claimLayers(ov *envoybootstrapv3.Bootstrap, source string, owners map[string]string) []error {
	var errs []error
	for _, l := range ov.GetLayeredRuntime().GetLayers() {
		owner, taken := owners[l.GetName()]
		switch {
		case !taken:
			owners[l.GetName()] = source
		case owner == "":
			errs = append(errs, fmt.Errorf("runtime layer %q has the name of a layer in the generated bootstrap; give it another name", l.GetName()))
		case owner != source:
			errs = append(errs, fmt.Errorf("runtime layer %q is also defined in %s; give one of them another name", l.GetName(), owner))
		}
	}
	return errs
}

// duplicates returns each non-empty name that appears more than once, once each, in
// the order of its second appearance.
func duplicates[T namedEntry](entries []T) []string {
	counts := map[string]int{}
	var dups []string
	for _, e := range entries {
		name := e.GetName()
		if name == "" {
			continue
		}
		counts[name]++
		if counts[name] == 2 {
			dups = append(dups, name)
		}
	}
	return dups
}

// runtimeLayerKind returns the name of the field that sets l's values, such as
// disk_layer.
func runtimeLayerKind(l *envoybootstrapv3.RuntimeLayer) string {
	switch {
	case l.GetDiskLayer() != nil:
		return "disk_layer"
	case l.GetRtdsLayer() != nil:
		return "rtds_layer"
	case l.GetAdminLayer() != nil:
		return "admin_layer"
	}
	return "no layer type"
}
