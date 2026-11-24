package bootstrapoverlay

import (
	"slices"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoyoverloadv3 "github.com/envoyproxy/go-control-plane/envoy/config/overload/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// namedEntry is an entry of a list in which Envoy requires each name to be unique.
type namedEntry interface {
	proto.Message
	GetName() string
}

// mergeOverlay merges overlay into base in place. It does not modify overlay. It
// merges as follows:
//
//   - A set scalar replaces the base value.
//   - A message merges field by field.
//   - A map entry replaces the base entry whole.
//   - A google.protobuf.Any, Duration, Timestamp or wrapper (such as UInt32Value) that
//     the overlay sets replaces the base value whole. proto.Merge alone would merge it
//     field by field and skip its zero fields. For example, a Duration of 5s would
//     keep the nanos of a base 1.5s, and a UInt32Value of 0 would keep the base value.
//   - A list has the overlay's entries first, then the base's. So in a list where
//     Envoy uses the first matching entry, such as
//     stats_config.histogram_bucket_settings, the overlay entry wins.
//   - static_resources.clusters, static_resources.listeners, static_resources.secrets
//     and overload_manager.resource_monitors merge by name. An overlay entry replaces
//     the base entry with the same name whole. Other overlay entries are appended.
//   - layered_runtime.layers are inserted just before the first admin layer, or at
//     the end when there is none. Values set through the admin endpoint
//     /runtime_modify still override them.
//
// The caller has already rejected an overlay runtime layer whose name is in base.
func mergeOverlay(base, overlay *envoybootstrapv3.Bootstrap) {
	// Remove the lists that have their own merge rules from a copy of the overlay.
	ov := proto.CloneOf(overlay)
	layers := ov.GetLayeredRuntime().GetLayers()
	ov.LayeredRuntime = nil
	clusters := ov.GetStaticResources().GetClusters()
	listeners := ov.GetStaticResources().GetListeners()
	secrets := ov.GetStaticResources().GetSecrets()
	if ov.StaticResources != nil {
		ov.StaticResources.Clusters = nil
		ov.StaticResources.Listeners = nil
		ov.StaticResources.Secrets = nil
	}
	monitors := ov.GetOverloadManager().GetResourceMonitors()
	if ov.OverloadManager != nil {
		ov.OverloadManager.ResourceMonitors = nil
	}

	// Clear each base value the overlay replaces whole. proto.Merge then copies the
	// overlay's value into an empty field.
	clearReplacedValues(base.ProtoReflect(), ov.ProtoReflect())

	// Merge everything else with proto.Merge. It appends the overlay's list entries,
	// so then move them to the front of each list.
	proto.Merge(base, ov)
	prependOverlayEntries(base.ProtoReflect(), ov.ProtoReflect())

	// Merge the named lists by name.
	if len(clusters)+len(listeners)+len(secrets) > 0 {
		if base.StaticResources == nil {
			base.StaticResources = &envoybootstrapv3.Bootstrap_StaticResources{}
		}
		base.StaticResources.Clusters = mergeByName(base.StaticResources.Clusters, clusters)
		base.StaticResources.Listeners = mergeByName(base.StaticResources.Listeners, listeners)
		base.StaticResources.Secrets = mergeByName(base.StaticResources.Secrets, secrets)
	}
	if len(monitors) > 0 {
		if base.OverloadManager == nil {
			base.OverloadManager = &envoyoverloadv3.OverloadManager{}
		}
		base.OverloadManager.ResourceMonitors = mergeByName(base.OverloadManager.ResourceMonitors, monitors)
	}

	// Insert the runtime layers before the first admin layer, or at the end if there is none.
	if len(layers) == 0 {
		return
	}
	if base.LayeredRuntime == nil {
		base.LayeredRuntime = &envoybootstrapv3.LayeredRuntime{}
	}
	baseLayers := base.LayeredRuntime.Layers
	insertAt := slices.IndexFunc(baseLayers, func(l *envoybootstrapv3.RuntimeLayer) bool { return l.GetAdminLayer() != nil })
	if insertAt < 0 {
		insertAt = len(baseLayers)
	}
	base.LayeredRuntime.Layers = slices.Insert(baseLayers, insertAt, layers...)
}

// wholeValueTypes are the message types an overlay value replaces whole. Each is one
// value, though proto.Merge sees a message with fields:
//   - google.protobuf.Any is the type of every typed_config field in Envoy's API.
//   - Duration and Timestamp hold seconds and nanos.
//   - Each wrapper holds a scalar whose zero value proto.Merge treats as unset.
var wholeValueTypes = map[protoreflect.FullName]bool{
	"google.protobuf.Any":         true,
	"google.protobuf.Duration":    true,
	"google.protobuf.Timestamp":   true,
	"google.protobuf.DoubleValue": true,
	"google.protobuf.FloatValue":  true,
	"google.protobuf.Int64Value":  true,
	"google.protobuf.UInt64Value": true,
	"google.protobuf.Int32Value":  true,
	"google.protobuf.UInt32Value": true,
	"google.protobuf.BoolValue":   true,
	"google.protobuf.StringValue": true,
	"google.protobuf.BytesValue":  true,
}

// clearReplacedValues clears each field in base whose type is in wholeValueTypes and
// that overlay also sets.
//
// It walks only singular message fields. proto.Merge appends list entries and
// replaces map values whole, so an overlay value in a list or map never merges into a
// base value.
func clearReplacedValues(base, overlay protoreflect.Message) {
	overlay.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		// Skip scalars, lists and maps.
		if fd.IsList() || fd.IsMap() || fd.Message() == nil {
			return true
		}

		// Clear the base's value, or walk into a message the base also sets.
		switch {
		case wholeValueTypes[fd.Message().FullName()]:
			base.Clear(fd)
		case base.Has(fd):
			clearReplacedValues(base.Mutable(fd).Message(), v.Message())
		}
		return true
	})
}

// prependOverlayEntries moves each list's overlay entries before its base entries.
// merged is the result of proto.Merge(base, overlay), which appends the overlay's
// entries to the end of each list. It visits only the fields that overlay sets. It
// descends only into singular message fields, because proto.Merge replaces map
// entries whole and appends list entries unchanged.
func prependOverlayEntries(merged, overlay protoreflect.Message) {
	overlay.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList():
			moveLastToFront(merged.Mutable(fd).List(), v.List().Len())
		case fd.IsMap():
		case fd.Message() != nil:
			prependOverlayEntries(merged.Mutable(fd).Message(), v.Message())
		}
		return true
	})
}

// moveLastToFront moves the last n entries of list, in order, to its front.
func moveLastToFront(list protoreflect.List, n int) {
	// Nothing moves when n is 0 or covers the whole list.
	total := list.Len()
	if n <= 0 || n >= total {
		return
	}

	// Rewrite the list as its last n entries followed by the rest.
	entries := make([]protoreflect.Value, total)
	for i := range total {
		entries[i] = list.Get(i)
	}
	for i, v := range slices.Concat(entries[total-n:], entries[:total-n]) {
		list.Set(i, v)
	}
}

// mergeByName replaces each base entry that has the name of an overlay entry. It
// appends the other overlay entries in order. An overlay entry with no name never
// replaces a base entry. It is appended, so Envoy reports it.
func mergeByName[T namedEntry](base, overlay []T) []T {
	out := slices.Clone(base)
	for _, entry := range overlay {
		i := -1
		if entry.GetName() != "" {
			i = slices.IndexFunc(out, func(b T) bool { return b.GetName() == entry.GetName() })
		}
		if i >= 0 {
			out[i] = entry
		} else {
			out = append(out, entry)
		}
	}
	return out
}
