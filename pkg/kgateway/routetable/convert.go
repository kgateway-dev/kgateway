package routetable

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// Records splits a Gateway's route table into one RouteTableRecord per route. Each
// record is in its route's namespace, has the install label, and is owned by the route.
func Records(table ir.GatewayRouteTable, installNamespace string) []*kgateway.RouteTableRecord {
	// Group the table's entries by route, keeping the table's order.
	var routes []ir.RouteTableObjectRef
	entries := map[ir.RouteTableObjectRef][]ir.RouteTableRoute{}
	for _, entry := range table.Routes {
		if _, ok := entries[entry.Route]; !ok {
			routes = append(routes, entry.Route)
		}
		entries[entry.Route] = append(entries[entry.Route], entry)
	}

	// Build one record per route.
	records := make([]*kgateway.RouteTableRecord, 0, len(routes))
	for _, route := range routes {
		records = append(records, &kgateway.RouteTableRecord{
			ObjectMeta: metav1.ObjectMeta{
				Name:            recordName(installNamespace, table.Gateway, route),
				Namespace:       route.Namespace,
				Labels:          recordLabels(installNamespace),
				OwnerReferences: ownerReferences(route, entries[route][0].RouteUID),
			},
			Spec: recordSpec(table, route, entries[route]),
		})
	}
	return records
}

// ownerReferences makes the route the owner of its record, so the record is deleted
// with the route. A route of an unknown kind, or with no UID, gets no owner.
func ownerReferences(route ir.RouteTableObjectRef, uid types.UID) []metav1.OwnerReference {
	if uid == "" {
		return nil
	}
	for _, gvk := range []schema.GroupVersionKind{wellknown.HTTPRouteGVK, wellknown.GRPCRouteGVK} {
		if route.Group == gvk.Group && route.Kind == gvk.Kind {
			return []metav1.OwnerReference{{
				APIVersion: gvk.GroupVersion().String(),
				Kind:       gvk.Kind,
				Name:       route.Name,
				UID:        uid,
			}}
		}
	}
	return nil
}

func recordSpec(table ir.GatewayRouteTable, route ir.RouteTableObjectRef, entries []ir.RouteTableRoute) kgateway.RouteTableRecordSpec {
	spec := kgateway.RouteTableRecordSpec{
		RouteRef: objectReference(route),
		GatewayRef: objectReference(ir.RouteTableObjectRef{
			Group:     wellknown.GatewayGVK.Group,
			Kind:      wellknown.GatewayGVK.Kind,
			Namespace: table.Gateway.Namespace,
			Name:      table.Gateway.Name,
		}),
	}

	// Add each entry as a path of its rule, and note the servers its matches name.
	ruleIndex := map[int]int{}
	servers := sets.New[string]()
	for _, entry := range entries {
		idx, ok := ruleIndex[entry.RuleIndex]
		if !ok {
			idx = len(spec.Rules)
			ruleIndex[entry.RuleIndex] = idx
			spec.Rules = append(spec.Rules, kgateway.RouteTableRule{
				RuleIndex: int32(entry.RuleIndex), //nolint:gosec // G115: a rule index is at most 15
				Name:      optional(entry.RuleName),
			})
		}
		spec.Rules[idx].Paths = append(spec.Rules[idx].Paths, path(entry))
		for _, match := range entry.Matches {
			for _, server := range match.Servers {
				servers.Insert(server.Name)
			}
		}
	}

	// Keep only the servers this route is served on.
	for _, server := range table.Servers {
		if servers.Has(server.Name) {
			spec.Servers = append(spec.Servers, kgateway.RouteTableServer{
				Name:     server.Name,
				Listener: objectReference(server.Listener),
				Hostname: server.Hostname,
				Port:     server.Port,
				Protocol: server.Protocol,
				Policies: policies(server.Policies),
				Replaced: optional(server.Replaced),
				Message:  optional(server.Message),
			})
		}
	}
	return spec
}

func path(entry ir.RouteTableRoute) kgateway.RouteTablePath {
	out := kgateway.RouteTablePath{Policies: policies(entry.Policies)}
	for _, hop := range entry.Chain {
		out.Chain = append(out.Chain, kgateway.RouteTableHop{
			Route:      objectReference(hop.Route),
			RuleIndex:  int32(hop.RuleIndex), //nolint:gosec // G115: a rule index is at most 15
			RuleName:   optional(hop.RuleName),
			MatchIndex: int32(hop.MatchIndex), //nolint:gosec // G115: a match index is at most 63
		})
	}
	for _, backend := range entry.Backends {
		converted := kgateway.RouteTableBackend{
			Port:   optional(backend.Port),
			Weight: int32(backend.Weight), //nolint:gosec // G115: a backend weight is at most 1,000,000
			Error:  optional(backend.Error),
		}
		if backend.Ref != (ir.RouteTableObjectRef{}) {
			converted.Ref = new(objectReference(backend.Ref))
		}
		out.Backends = append(out.Backends, converted)
	}
	for _, match := range entry.Matches {
		out.Matches = append(out.Matches, routeMatch(match))
	}
	return out
}

func routeMatch(match ir.RouteTableMatch) kgateway.RouteTableMatch {
	out := kgateway.RouteTableMatch{
		MatchIndex: int32(match.MatchIndex), //nolint:gosec // G115: a match index is at most 63
		Match:      httpMatch(match.Match),
		Action:     kgateway.RouteTableAction(match.Action),
		Message:    optional(match.Message),
	}
	for _, server := range match.Servers {
		converted := kgateway.RouteTableMatchServer{Name: server.Name}
		if server.Order != nil {
			converted.Order = new(int32(*server.Order)) //nolint:gosec // G115: a position in a virtual host's route list
		}
		out.Servers = append(out.Servers, converted)
	}
	if by := match.ShadowedBy; by != nil {
		out.ShadowedBy = &kgateway.RouteTableMatchReference{
			Route:      objectReference(by.Route),
			RuleIndex:  int32(by.RuleIndex),  //nolint:gosec // G115: a rule index is at most 15
			MatchIndex: int32(by.MatchIndex), //nolint:gosec // G115: a match index is at most 63
		}
	}
	if rewrite := match.Rewrite; rewrite != nil {
		out.Rewrite = &kgateway.RouteTableRewrite{
			PathType:          optional(kgateway.RouteTableRewritePathType(rewrite.PathType)),
			PathValue:         optional(rewrite.PathValue),
			RegexPattern:      optional(rewrite.RegexPattern),
			RegexSubstitution: optional(rewrite.RegexSubstitution),
			Hostname:          optional(rewrite.Hostname),
		}
	}
	return out
}

// httpMatch converts a Gateway API match. It writes out the Gateway API defaults: a
// PathPrefix path of "/", and the Exact type for headers and query parameters.
func httpMatch(in gwv1.HTTPRouteMatch) kgateway.RouteTableHTTPMatch {
	out := kgateway.RouteTableHTTPMatch{
		Path: kgateway.RouteTablePathMatch{Type: string(gwv1.PathMatchPathPrefix), Value: "/"},
	}
	if in.Path != nil && in.Path.Type != nil {
		out.Path.Type = string(*in.Path.Type)
	}
	if in.Path != nil && in.Path.Value != nil {
		out.Path.Value = *in.Path.Value
	}
	for _, header := range in.Headers {
		matchType := gwv1.HeaderMatchExact
		if header.Type != nil {
			matchType = *header.Type
		}
		out.Headers = append(out.Headers, kgateway.RouteTableValueMatch{
			Type:  string(matchType),
			Name:  string(header.Name),
			Value: optional(header.Value),
		})
	}
	for _, param := range in.QueryParams {
		matchType := gwv1.QueryParamMatchExact
		if param.Type != nil {
			matchType = *param.Type
		}
		out.QueryParams = append(out.QueryParams, kgateway.RouteTableValueMatch{
			Type:  string(matchType),
			Name:  string(param.Name),
			Value: optional(param.Value),
		})
	}
	if in.Method != nil {
		out.Method = new(string(*in.Method))
	}
	return out
}

func policies(in []ir.RouteTablePolicy) []kgateway.RouteTablePolicy {
	var out []kgateway.RouteTablePolicy
	for _, policy := range in {
		out = append(out, kgateway.RouteTablePolicy{
			Ref:    objectReference(policy.Ref),
			Fields: append([]string(nil), policy.Fields...),
			Error:  optional(policy.Error),
		})
	}
	return out
}

func objectReference(ref ir.RouteTableObjectRef) kgateway.RouteTableObjectReference {
	return kgateway.RouteTableObjectReference{
		Group:       optional(ref.Group),
		Kind:        optional(ref.Kind),
		Namespace:   optional(ref.Namespace),
		Name:        optional(ref.Name),
		SectionName: optional(ref.SectionName),
	}
}

// optional returns nil for a zero value, so the field is left out of the object.
func optional[T comparable](value T) *T {
	var zero T
	if value == zero {
		return nil
	}
	return &value
}
