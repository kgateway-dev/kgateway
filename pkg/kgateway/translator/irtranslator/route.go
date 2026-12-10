package irtranslator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	envoy_type_matcher_v3 "github.com/envoyproxy/go-control-plane/envoy/type/matcher/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/conditions"
	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/routeutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	reportssdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
)

type httpRouteConfigurationTranslator struct {
	gw               ir.GatewayIR
	listener         ir.ListenerIR
	fc               ir.FilterChainCommon
	attachedPolicies ir.AttachedPolicies

	routeConfigName           string
	reporter                  reportssdk.Reporter
	requireTlsOnVirtualHosts  bool
	pluginPass                TranslationPassPlugins
	logger                    *slog.Logger
	validationLevel           apisettings.ValidationMode
	validator                 validator.Validator
	enableRouteSourceMetadata bool
}

const (
	// webSocketUpgradeType is the type of upgrade to use for WebSocket connections.
	webSocketUpgradeType = "websocket"
	// directResponseActionBody is the body of the direct response action for replaced
	// routes.
	directResponseActionBody = `invalid route configuration detected and replaced with a direct response.`
)

func (h *httpRouteConfigurationTranslator) ComputeRouteConfiguration(
	ctx context.Context,
	vhosts []*ir.VirtualHost,
) *envoyroutev3.RouteConfiguration {
	cfg := &envoyroutev3.RouteConfiguration{
		Name: h.routeConfigName,
	}

	// Compute virtual hosts from the IR. In listener merging scenarios, vhosts contains
	// all virtual hosts from multiple listeners that share the same port. Each distinct
	// hostname on each HTTPRoute attached to a listener will be a separate vhost.
	cfg.VirtualHosts = h.computeVirtualHosts(ctx, vhosts)

	// Gateway API spec requires that port values in HTTP Host headers be ignored when performing a match
	// See https://gateway-api.sigs.k8s.io/reference/spec/#gateway.networking.k8s.io/v1.HTTPRouteSpec - hostnames field
	cfg.IgnorePortInHostMatching = true

	// Combine policies by priority and specificity (listener policies first as they are more
	// specific and thus higher priority, then gateway policies) so policies with the same
	// GK end up in a single slice. This is necessary to make sure that merging attached
	// policies with the same GK across different levels of the config hierarchy works correctly.
	var attachedPolicies ir.AttachedPolicies
	attachedPolicies.Append(h.attachedPolicies, h.gw.AttachedHttpPolicies)

	// Apply plugins and report status for each GK attached to the route config.
	var errs []error
	typedPerFilterConfigRoute := ir.TypedFilterConfigMap(map[string]proto.Message{})
	for _, gk := range attachedPolicies.ApplyOrderedGroupKinds() {
		pols := attachedPolicies.Policies[gk]
		pass := h.pluginPass[gk]
		if pass == nil {
			continue
		}
		policies, mergeOrigins := mergePolicies(pass, pols)
		reportPolicyAcceptanceStatus(h.reporter, h.listener.PolicyAncestorRef, pols...)
		reportRouteConfigPolicyErrors(h.reporter, h.gw, h.listener, h.routeConfigName, pols...)
		for _, pol := range policies {
			if len(pol.Errors) > 0 {
				errs = append(errs, ir.WrapPolicyErrors(pol.PolicyRef, pol.Errors)...)
				continue
			}
			pass.ApplyRouteConfigPlugin(&ir.RouteConfigContext{
				FilterChainName:   h.fc.FilterChainName,
				TypedFilterConfig: typedPerFilterConfigRoute,
				Policy:            pol.PolicyIr,
				GatewayContext:    ir.GatewayContext{GatewayClassName: h.gw.GatewayClassName()},
			}, cfg)
		}
		cfg.Metadata = addMergeOriginsToFilterMetadata(gk, mergeOrigins, cfg.GetMetadata())
		reportPolicyAttachmentStatus(h.reporter, h.listener.PolicyAncestorRef, mergeOrigins, pols...)
	}
	if len(errs) > 0 {
		// Anytime we encounter any errors while computing the RC or there's invalid policy
		// attached to the RC (via Gateway or HTTPS listener), we need to replace the entire
		// RC with a synthetic vhost that returns a 500 error for all traffic.
		joined := errors.Join(errs...)
		h.logger.Error("error applying route config plugins", "error", joined)
		incRouteReplacementMetric(h.gw, joined)
		cfg.VirtualHosts = []*envoyroutev3.VirtualHost{setFallBackConfig("default", "*")}
		return cfg
	}
	cfg.TypedPerFilterConfig = typedPerFilterConfigRoute.ToAnyMap()

	return cfg
}

func (h *httpRouteConfigurationTranslator) computeVirtualHosts(
	ctx context.Context,
	virtualHosts []*ir.VirtualHost,
) []*envoyroutev3.VirtualHost {
	envoyVirtualHosts := make([]*envoyroutev3.VirtualHost, 0, len(virtualHosts))
	for _, virtualHost := range virtualHosts {
		envoyVirtualHosts = append(envoyVirtualHosts, h.computeVirtualHost(ctx, virtualHost))
	}
	return envoyVirtualHosts
}

// computeVirtualHost translates one IR virtual host into an Envoy virtual host and
// applies HTTP-listener attached policies at vhost scope. In the case of shared HTTP
// ports, this is the isolation boundary: failures here replace only this vhost with
// a 500 direct response while preserving name and domains.
func (h *httpRouteConfigurationTranslator) computeVirtualHost(
	ctx context.Context,
	virtualHost *ir.VirtualHost,
) *envoyroutev3.VirtualHost {
	sanitizedName := utils.SanitizeForEnvoy(ctx, virtualHost.Name, "virtual host")

	var envoyRoutes []*envoyroutev3.Route
	var computedRoutes []computedHTTPRoute
	if virtualHost.MisdirectedRequest {
		envoyRoutes = append(envoyRoutes, misdirectedRequestRoute(virtualHost.Name))
	}
	for i, route := range virtualHost.Rules {
		var routeReport reportssdk.ParentRefReporter = &reports.ParentRefReport{}
		if route.Parent != nil {
			// route may be a fake one that we don't really report,
			// such as in the waypoint translator where we produce
			// synthetic routes if there none are attached to the Gateway/Service.
			routeReport = h.reporter.Route(route.Parent.SourceObject).ParentRef(&route.ParentRef)
		}
		generatedName := fmt.Sprintf("%s-route-%d", virtualHost.Name, i)
		computedRoute := h.envoyRoutes(routeReport, route, generatedName)
		if computedRoute != nil {
			envoyRoutes = append(envoyRoutes, computedRoute)
			computedRoutes = append(computedRoutes, computedHTTPRoute{
				in:          route,
				routeReport: routeReport,
				route:       computedRoute,
			})
		}
	}
	domains := []string{virtualHost.Hostname}
	if len(domains) == 0 || (len(domains) == 1 && domains[0] == "") {
		domains = []string{"*"}
	}
	var envoyRequireTls envoyroutev3.VirtualHost_TlsRequirementType
	if h.requireTlsOnVirtualHosts {
		// TODO (ilackarms): support external-only TLS
		envoyRequireTls = envoyroutev3.VirtualHost_ALL
	}

	out := &envoyroutev3.VirtualHost{
		Name:       sanitizedName,
		Domains:    domains,
		Routes:     envoyRoutes,
		RequireTls: envoyRequireTls,
	}

	typedPerFilterConfigRoute := ir.TypedFilterConfigMap(map[string]proto.Message{})
	// run any plugins attached to an HTTP-based listener on the computed vhost.
	if err := h.runVhostPlugins(virtualHost, out, typedPerFilterConfigRoute); err != nil {
		h.logger.Error("error running vhost plugins", "error", err)
		incRouteReplacementMetric(h.gw, err)
		reporter := virtualHost.ParentRef.GetParentReporter(h.reporter)
		reporter.Listener(&virtualHost.ParentRef.Listener).SetCondition(reportssdk.ListenerCondition{
			Type:    gwv1.ListenerConditionAccepted,
			Status:  metav1.ConditionFalse,
			Reason:  reportssdk.ListenerReplacedReason,
			Message: err.Error(),
		})
		// replace the computed vhost with a fallback that preserves the original vhost identity
		return setFallBackConfig(sanitizedName, domains[0])
	}
	out.TypedPerFilterConfig = typedPerFilterConfigRoute.ToAnyMap()

	out = h.validateStrictRouteBatch(ctx, virtualHost, out, computedRoutes)
	return out
}

// setFallBackConfig creates a synthetic, catch-all virtual host that returns 500 errors
// for all traffic that references this vhost.
// Note: the route created here does not carry dev.kgateway.route_source filter metadata.
// It is only used on error paths, where it replaces an entire RouteConfiguration or
// virtual host with a single catch-all route — so there is no single originating xRoute
// rule to attribute the source metadata to.
func setFallBackConfig(name, domain string) *envoyroutev3.VirtualHost {
	return &envoyroutev3.VirtualHost{
		Domains: []string{domain},
		Name:    name,
		Routes: []*envoyroutev3.Route{{
			Match: &envoyroutev3.RouteMatch{
				PathSpecifier: &envoyroutev3.RouteMatch_Prefix{
					Prefix: "/",
				},
			},
			Action: &envoyroutev3.Route_DirectResponse{
				DirectResponse: &envoyroutev3.DirectResponseAction{
					Status: http.StatusInternalServerError,
					Body: &envoycorev3.DataSource{
						Specifier: &envoycorev3.DataSource_InlineString{
							InlineString: directResponseActionBody,
						},
					},
				},
			},
		}},
	}
}

// misdirectedRequestRoute returns a route that answers every request with 421 Misdirected
// Request (RFC 9110, section 15.5.20), so a client that reused a connection for a hostname
// served by another filter chain retries on a new connection.
// Like setFallBackConfig, the route carries no dev.kgateway.route_source metadata: no xRoute
// rule produced it.
func misdirectedRequestRoute(vhostName string) *envoyroutev3.Route {
	return &envoyroutev3.Route{
		Name: vhostName + "-misdirected-request",
		Match: &envoyroutev3.RouteMatch{
			PathSpecifier: &envoyroutev3.RouteMatch_Prefix{
				Prefix: "/",
			},
		},
		Action: &envoyroutev3.Route_DirectResponse{
			DirectResponse: &envoyroutev3.DirectResponseAction{
				Status: http.StatusMisdirectedRequest,
			},
		},
	}
}

type backendConfigContext struct {
	typedPerFilterConfigRoute ir.TypedFilterConfigMap
	RequestHeadersToAdd       []*envoycorev3.HeaderValueOption
	RequestHeadersToRemove    []string
	ResponseHeadersToAdd      []*envoycorev3.HeaderValueOption
	ResponseHeadersToRemove   []string
}

type computedHTTPRoute struct {
	in          ir.HttpRouteRuleMatchIR
	routeReport reportssdk.ParentRefReporter
	route       *envoyroutev3.Route
}

func (h *httpRouteConfigurationTranslator) envoyRoutes(
	routeReport reportssdk.ParentRefReporter,
	in ir.HttpRouteRuleMatchIR,
	generatedName string,
) *envoyroutev3.Route {
	out := h.initRoutes(in, generatedName)

	if h.enableRouteSourceMetadata {
		out.Metadata = addRouteSourceMetadata(in, out.GetMetadata())
	}

	backendConfigCtx := backendConfigContext{typedPerFilterConfigRoute: ir.TypedFilterConfigMap(map[string]proto.Message{})}
	var backendPolicyErrs []error
	var backendPolicyErr error
	if len(in.Backends) == 1 {
		// If there's only one backend, we need to reuse typedPerFilterConfigRoute in both translateRouteAction and runRoutePlugins
		out.Action, backendPolicyErrs, backendPolicyErr = h.translateRouteAction(in, out, &backendConfigCtx)
	} else if len(in.Backends) > 0 {
		// If there is more than one backend, we translate the backends as WeightedClusters and each weighted cluster
		// will have a TypedPerFilterConfig that overrides the parent route-level config.
		out.Action, backendPolicyErrs, backendPolicyErr = h.translateRouteAction(in, out, nil)
	}

	if backendPolicyErr == nil && len(backendPolicyErrs) > 0 {
		partialErr := errors.Join(backendPolicyErrs...)
		routeReport.SetCondition(reportssdk.RouteCondition{
			Type:   gwv1.RouteConditionType(conditions.KgatewayConditionProgrammed),
			Status: metav1.ConditionFalse,
			Reason: reportssdk.BackendRefReplacedReason,
			Message: fmt.Sprintf("Replaced %d of %d backendRefs of Rule (%d): %s",
				len(backendPolicyErrs), len(in.Backends), in.MatchIndex, summarizeRuleErrors(partialErr)),
		})
		incRouteReplacementMetric(h.gw, partialErr)
	}

	// Run plugins here that may set action. Handle the routeProcessingErr error later.
	routeProcessingErr := errors.Join(backendPolicyErr, h.runRoutePlugins(in, out, backendConfigCtx.typedPerFilterConfigRoute))

	// Apply typed per filter config from translating route action and route plugins
	typedPerFilterConfig := backendConfigCtx.typedPerFilterConfigRoute.ToAnyMap()
	if out.GetTypedPerFilterConfig() == nil {
		out.TypedPerFilterConfig = typedPerFilterConfig
	} else {
		for k, v := range typedPerFilterConfig {
			if _, exists := out.GetTypedPerFilterConfig()[k]; !exists {
				out.GetTypedPerFilterConfig()[k] = v
			}
		}
	}

	// Apply the headers to the route
	out.RequestHeadersToAdd = append(out.GetRequestHeadersToAdd(), backendConfigCtx.RequestHeadersToAdd...)
	out.RequestHeadersToRemove = append(out.GetRequestHeadersToRemove(), backendConfigCtx.RequestHeadersToRemove...)
	out.ResponseHeadersToAdd = append(out.GetResponseHeadersToAdd(), backendConfigCtx.ResponseHeadersToAdd...)
	out.ResponseHeadersToRemove = append(out.GetResponseHeadersToRemove(), backendConfigCtx.ResponseHeadersToRemove...)

	// A delegating(parent) route does not need to have an output Action on itself,
	// so do not treat it as an error
	if !in.Delegates {
		// If routeProcessingErr is nil, check if the route has an action for non-delegating routes
		// to treat this as an error that should result in route replacement.
		if routeProcessingErr == nil && out.GetAction() == nil {
			routeProcessingErr = errors.New("no action specified")
		}
		// If there are no errors, validate the route will not be rejected by the xDS server.
		// Skip delegating routes as they have no action and are not propagated to envoy
		if routeProcessingErr == nil {
			routeProcessingErr = validateRoutePreEnvoy(out, h.validationLevel)
		}
	}

	return h.finalizeRoute(routeReport, in, out, routeProcessingErr)
}

func (h *httpRouteConfigurationTranslator) finalizeRoute(
	routeReport reportssdk.ParentRefReporter,
	in ir.HttpRouteRuleMatchIR,
	out *envoyroutev3.Route,
	routeProcessingErr error,
) *envoyroutev3.Route {
	// routeAcceptanceErr is used to set the kgateway.dev/Programmed=false,Reason=RouteRuleDropped condition on the route
	routeAcceptanceErr := errors.Join(routeProcessingErr, in.RouteAcceptanceError)

	// routeReplacementErr is used to replace the route with a direct response
	routeReplacementErr := errors.Join(routeProcessingErr, in.RouteReplacementError, routeAcceptanceErr)

	// If this is a delegating(parent) route rule and it has no other errors
	// return a nil route since delegating parent route rules are expected to have no action set
	if in.Delegates && routeAcceptanceErr == nil && routeReplacementErr == nil {
		return nil
	}

	acceptanceMsg := summarizeRuleErrors(routeAcceptanceErr)

	// For invalid matchers, we drop the route entirely instead of replacing it with a synthetic matcher.
	if routeAcceptanceErr != nil && errors.Is(routeAcceptanceErr, ErrInvalidMatcher) {
		h.logger.Info("invalid matcher", "error", routeAcceptanceErr)
		routeReport.SetCondition(reportssdk.RouteCondition{
			Type:    gwv1.RouteConditionType(conditions.KgatewayConditionProgrammed),
			Status:  metav1.ConditionFalse,
			Reason:  reportssdk.RouteRuleDroppedReason,
			Message: fmt.Sprintf("Dropped Rule (%d): %s", in.MatchIndex, acceptanceMsg),
		})
		return nil
	}

	// If routeReplacementErr is set, we need to replace the route with a direct response
	if routeReplacementErr != nil {
		h.logger.Debug("invalid route", "error", routeReplacementErr)

		// If routeAcceptanceErr is set, report the appropriate conditions
		// Gateway API's Accepted condition only indicates the resource is valid not it has been successfully translated
		// So a new condition is introduced
		if routeAcceptanceErr != nil {
			routeReport.SetCondition(reportssdk.RouteCondition{
				Type:    gwv1.RouteConditionType(conditions.KgatewayConditionProgrammed),
				Status:  metav1.ConditionFalse,
				Reason:  reportssdk.RouteRuleReplacedReason,
				Message: fmt.Sprintf("Replaced Rule (%d): %s", in.MatchIndex, acceptanceMsg),
			})
		}

		if h.validationLevel == apisettings.ValidationStandard || h.validationLevel == apisettings.ValidationStrict {
			incRouteReplacementMetric(h.gw, routeReplacementErr)
			// Clear all headers and filter configs when the route is replaced with a direct response
			out.TypedPerFilterConfig = nil
			out.RequestHeadersToAdd = nil
			out.RequestHeadersToRemove = nil
			out.ResponseHeadersToAdd = nil
			out.ResponseHeadersToRemove = nil
			// Replace invalid route with a direct response
			out.Action = &envoyroutev3.Route_DirectResponse{
				DirectResponse: &envoyroutev3.DirectResponseAction{
					Status: http.StatusInternalServerError,
					Body: &envoycorev3.DataSource{
						Specifier: &envoycorev3.DataSource_InlineString{
							InlineString: directResponseActionBody,
						},
					},
				},
			}
			return out
		}
	}

	return out
}

func (h *httpRouteConfigurationTranslator) validateStrictRouteBatch(
	ctx context.Context,
	virtualHost *ir.VirtualHost,
	out *envoyroutev3.VirtualHost,
	computedRoutes []computedHTTPRoute,
) *envoyroutev3.VirtualHost {
	if h.validationLevel != apisettings.ValidationStrict || len(out.GetRoutes()) == 0 {
		return out
	}
	if err := validateFullRoutes(ctx, out.GetRoutes(), h.validator); err == nil {
		return out
	} else {
		h.logger.Debug("strict route batch validation failed; isolating invalid routes", "vhost", out.GetName(), "error", err)
	}

	isolatedRoutes := make([]*envoyroutev3.Route, 0, len(out.GetRoutes()))
	for _, computedRoute := range computedRoutes {
		routeValidationErr := validateRoute(ctx, computedRoute.route, h.validator, h.validationLevel)
		if routeValidationErr != nil {
			route := h.finalizeRoute(computedRoute.routeReport, computedRoute.in, computedRoute.route, routeValidationErr)
			if route != nil {
				isolatedRoutes = append(isolatedRoutes, route)
			}
			continue
		}
		isolatedRoutes = append(isolatedRoutes, computedRoute.route)
	}
	out.Routes = isolatedRoutes
	if len(out.GetRoutes()) == 0 {
		return out
	}
	if err := validateFullRoutes(ctx, out.GetRoutes(), h.validator); err != nil {
		h.logger.Error("strict route batch validation failed after invalid route isolation", "vhost", out.GetName(), "error", err)
		incRouteReplacementMetric(h.gw, err)
		if h.reporter != nil && virtualHost.ParentRef.Parent != nil {
			reporter := virtualHost.ParentRef.GetParentReporter(h.reporter)
			reporter.Listener(&virtualHost.ParentRef.Listener).SetCondition(reportssdk.ListenerCondition{
				Type:    gwv1.ListenerConditionAccepted,
				Status:  metav1.ConditionFalse,
				Reason:  reportssdk.ListenerReplacedReason,
				Message: err.Error(),
			})
		}
		domain := "*"
		if len(out.GetDomains()) > 0 {
			domain = out.GetDomains()[0]
		}
		return setFallBackConfig(out.GetName(), domain)
	}
	return out
}

func (h *httpRouteConfigurationTranslator) runVhostPlugins(
	virtualHost *ir.VirtualHost,
	out *envoyroutev3.VirtualHost,
	typedPerFilterConfig ir.TypedFilterConfigMap,
) error {
	// Apply HTTP-listener-attached policies at vhost scope. On shared HTTP ports,
	// this is the isolation boundary: failures here replace only this vhost with
	// a 500 direct response (preserving Name and Domains). Policies that require
	// HCM/global knobs must be handled at RouteConfiguration scope instead.
	//
	// Use virtualHost.ParentRef.PolicyAncestorRef, not h.listener.PolicyAncestorRef:
	// on a shared HTTP port, h.listener represents the whole merged filter chain and
	// its PolicyAncestorRef is fixed to whichever Gateway/ListenerSet happened to be
	// first in the merge, which misattributes status for every other parent sharing
	// the port. virtualHost.ParentRef is the listener that actually won this vhost.
	ancestorRef := virtualHost.ParentRef.PolicyAncestorRef
	var errs []error
	for _, gk := range virtualHost.AttachedPolicies.ApplyOrderedGroupKinds() {
		pols := virtualHost.AttachedPolicies.Policies[gk]
		pass := h.pluginPass[gk]
		if pass == nil {
			continue
		}
		reportPolicyAcceptanceStatus(h.reporter, ancestorRef, pols...)
		policies, mergeOrigins := mergePolicies(pass, pols)
		for _, pol := range policies {
			if len(pol.Errors) > 0 {
				errs = append(errs, ir.WrapPolicyErrors(pol.PolicyRef, pol.Errors)...)
				continue
			}
			pctx := &ir.VirtualHostContext{
				Policy:            pol.PolicyIr,
				TypedFilterConfig: typedPerFilterConfig,
				FilterChainName:   h.fc.FilterChainName,
				GatewayContext:    ir.GatewayContext{GatewayClassName: h.gw.GatewayClassName()},
			}
			pass.ApplyVhostPlugin(pctx, out)
		}
		out.Metadata = addMergeOriginsToFilterMetadata(gk, mergeOrigins, out.GetMetadata())
		reportPolicyAttachmentStatus(h.reporter, ancestorRef, mergeOrigins, pols...)
	}
	return errors.Join(errs...)
}

func (h *httpRouteConfigurationTranslator) runRoutePlugins(
	in ir.HttpRouteRuleMatchIR,
	out *envoyroutev3.Route,
	typedPerFilterConfig ir.TypedFilterConfigMap,
) error {
	// all policies up to listener have been applied as vhost polices; we need to apply the httproute policies and below
	//
	// NOTE: AttachedPolicies must have policies in the ordered by hierarchy from leaf to root in the delegation chain where
	// each level has policies ordered by rule level policies before entire route level policies.
	// A policy appearing earlier in the list has a higher priority than a policy appearing later in the list during merging.

	var attachedPolicies ir.AttachedPolicies

	// rule-level policies in priority order (high to low)
	attachedPolicies.Append(in.ExtensionRefs, in.AttachedPolicies)

	// route-level policy
	if in.Parent != nil {
		attachedPolicies.Append(in.Parent.AttachedPolicies)
	}

	hierarchicalPriority := 0
	delegatingParent := in.DelegatingParent
	for delegatingParent != nil {
		// parent policies are lower in priority by default, so mark them with their relative priority
		hierarchicalPriority--
		attachedPolicies.AppendWithPriority(hierarchicalPriority,
			delegatingParent.ExtensionRefs, delegatingParent.AttachedPolicies, delegatingParent.Parent.AttachedPolicies)
		delegatingParent = delegatingParent.DelegatingParent
	}

	var errs []error
	for _, gk := range attachedPolicies.ApplyOrderedGroupKinds() {
		pols := attachedPolicies.Policies[gk]
		pass := h.pluginPass[gk]
		if pass == nil {
			// TODO: should never happen, log error and report condition
			continue
		}
		pctx := &ir.RouteContext{
			GatewayContext:    ir.GatewayContext{GatewayClassName: h.gw.GatewayClassName()},
			FilterChainName:   h.fc.FilterChainName,
			In:                in,
			TypedFilterConfig: typedPerFilterConfig,
			ListenerPort:      h.listener.BindPort,
			ListenerHasTLS:    h.fc.TLS != nil,
		}
		ancestorRef := routeAncestorRef(in, h.listener.PolicyAncestorRef)
		reportPolicyAcceptanceStatus(h.reporter, ancestorRef, pols...)
		policies, mergeOrigins := mergePolicies(pass, pols)
		for _, pol := range policies {
			// Builtin policies use InheritedPolicyPriority
			pctx.InheritedPolicyPriority = pol.InheritedPolicyPriority

			// skip plugin application if we encountered any errors while constructing
			// the policy IR.
			if len(pol.Errors) > 0 {
				errs = append(errs, ir.WrapPolicyErrors(pol.PolicyRef, pol.Errors)...)
				continue
			}

			pctx.Policy = pol.PolicyIr
			err := pass.ApplyForRoute(pctx, out)
			if err != nil {
				errs = append(errs, err)
			}
		}
		out.Metadata = addMergeOriginsToFilterMetadata(gk, mergeOrigins, out.GetMetadata())
		reportPolicyAttachmentStatus(h.reporter, ancestorRef, mergeOrigins, pols...)
	}

	return errors.Join(errs...)
}

// routeAncestorRef returns the ancestor to report route-attached policy status
// against: the route's own ListenerParentRef (the Gateway/ListenerSet it actually
// attaches to, taken from its own spec.parentRefs and already defaulted at the
// query layer -- see query.defaultParentRef), not fallbackRef
// (h.listener.PolicyAncestorRef), which is fixed to whichever Gateway/ListenerSet
// happened to build the merged HTTP filter chain first and misattributes status
// for every other parent sharing the port. Falls back when ListenerParentRef is
// unset, e.g. for synthetic routes that have no source HTTPRoute.
func routeAncestorRef(in ir.HttpRouteRuleMatchIR, fallbackRef gwv1.ParentReference) gwv1.ParentReference {
	if in.ListenerParentRef.Name == "" {
		return fallbackRef
	}
	return in.ListenerParentRef
}

func mergePolicies(pass *TranslationPass, policies []ir.PolicyAtt) ([]ir.PolicyAtt, ir.MergeOrigins) {
	if pass.MergePolicies != nil {
		mergedPolicy := pass.MergePolicies(policies)
		merged := [1]ir.PolicyAtt{mergedPolicy}
		return merged[:], mergedPolicy.MergeOrigins
	}

	return policies, nil
}

func (h *httpRouteConfigurationTranslator) runBackendPolicies(in ir.HttpBackend, ancestorRef gwv1.ParentReference, pCtx *ir.RouteBackendContext) error {
	var errs []error
	for _, gk := range in.AttachedPolicies.ApplyOrderedGroupKinds() {
		pols := in.AttachedPolicies.Policies[gk]
		pass := h.pluginPass[gk]
		if pass == nil {
			// TODO: should never happen, log error and report condition
			continue
		}
		reportPolicyAcceptanceStatus(h.reporter, ancestorRef, pols...)
		policies, _ := mergePolicies(pass, pols)
		for _, pol := range policies {
			// skip plugin application if we encountered any errors while constructing
			// the policy IR.
			if len(pol.Errors) > 0 {
				errs = append(errs, ir.WrapPolicyErrors(pol.PolicyRef, pol.Errors)...)
				continue
			}

			// Policy on extension ref
			err := pass.ApplyForRouteBackend(pol.PolicyIr, pCtx)
			if err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// runBackend lets the plugin of the backend's kind contribute to the route. Unlike policies, it
// may change outRoute, which is shared with the rule's other backends.
func (h *httpRouteConfigurationTranslator) runBackend(in ir.HttpBackend, pCtx *ir.RouteBackendContext, outRoute *envoyroutev3.Route) error {
	if in.Backend.BackendObject == nil {
		return nil
	}
	backendPass := h.pluginPass[in.Backend.BackendObject.GetGroupKind()]
	if backendPass == nil {
		return nil
	}
	// TODO: check return value, if error returned, log error and report condition
	return backendPass.ApplyForBackend(pCtx, in, outRoute)
}

// translateRouteAction translates the route's backends to its route action. A backend whose
// policies fail is routed to the blackhole cluster without its per-backend config and without
// running its backend plugin, so that only its share of traffic fails closed, as for an invalid
// backendRef. It returns one error per such backend, and an error for the whole route when it
// must fail closed instead: when no other backend is left to receive traffic, or when a backend
// plugin set the route's cluster specifier, which would bypass the blackhole cluster.
func (h *httpRouteConfigurationTranslator) translateRouteAction(
	in ir.HttpRouteRuleMatchIR,
	outRoute *envoyroutev3.Route,
	parentBackendConfigCtx *backendConfigContext,
) (*envoyroutev3.Route_Route, []error, error) {
	// Create the route action before running backend plugins, so that a plugin that changes it
	// keeps the 500 for traffic to the blackhole cluster.
	if outRoute.GetRoute() == nil {
		outRoute.Action = &envoyroutev3.Route_Route{
			Route: &envoyroutev3.RouteAction{
				ClusterNotFoundResponseCode: envoyroutev3.RouteAction_INTERNAL_SERVER_ERROR,
			},
		}
	}

	var clusters []*envoyroutev3.WeightedCluster_ClusterWeight
	var backendPolicyErrs []error
	backendsLeft := 0
	for _, backend := range in.Backends {
		clusterName := backend.Backend.ClusterName

		// get backend for ref - we must do it to make sure we have permissions to access it.
		// also we need the service so we can translate its name correctly.
		cw := &envoyroutev3.WeightedCluster_ClusterWeight{
			Name:   clusterName,
			Weight: wrapperspb.UInt32(backend.Backend.Weight),
		}

		backendConfigCtx := parentBackendConfigCtx
		if parentBackendConfigCtx == nil {
			backendConfigCtx = &backendConfigContext{typedPerFilterConfigRoute: ir.TypedFilterConfigMap(map[string]proto.Message{})}
		}

		pCtx := ir.RouteBackendContext{
			GatewayContext:    ir.GatewayContext{GatewayClassName: h.gw.GatewayClassName()},
			FilterChainName:   h.fc.FilterChainName,
			Backend:           backend.Backend.BackendObject,
			TypedFilterConfig: backendConfigCtx.typedPerFilterConfigRoute,
		}

		ancestorRef := routeAncestorRef(in, h.listener.PolicyAncestorRef)
		reportBackendObjectPolicyStatus(h.reporter, ancestorRef, h.pluginPass, backend.Backend.BackendObject)

		// Policies only change the backend's own context, so they run before the backend plugin,
		// which changes the route shared with the rule's other backends. A backend whose
		// backendRef policies fail is cut off before its backend plugin runs.
		err := h.runBackendPolicies(
			backend,
			ancestorRef,
			&pCtx,
		)
		if err := errors.Join(backend.FiltersErr, err); err != nil {
			backendPolicyErrs = append(backendPolicyErrs, err)
			cw.Name = wellknown.BlackholeClusterName
			clusters = append(clusters, cw)
			continue
		}

		// non attached policy translation
		if err := h.runBackend(
			backend,
			&pCtx,
			outRoute,
		); err != nil {
			// TODO: error on status
			h.logger.Error("error processing backends", "error", err)
		}
		if receivesTraffic(backend.Backend) {
			backendsLeft++
		}

		backendConfigCtx.RequestHeadersToAdd = pCtx.RequestHeadersToAdd
		backendConfigCtx.RequestHeadersToRemove = pCtx.RequestHeadersToRemove
		backendConfigCtx.ResponseHeadersToAdd = pCtx.ResponseHeadersToAdd
		backendConfigCtx.ResponseHeadersToRemove = pCtx.ResponseHeadersToRemove

		// Translating weighted clusters needs the typed per filter config on each cluster
		cw.TypedPerFilterConfig = backendConfigCtx.typedPerFilterConfigRoute.ToAnyMap()
		cw.RequestHeadersToAdd = backendConfigCtx.RequestHeadersToAdd
		cw.RequestHeadersToRemove = backendConfigCtx.RequestHeadersToRemove
		cw.ResponseHeadersToAdd = backendConfigCtx.ResponseHeadersToAdd
		cw.ResponseHeadersToRemove = backendConfigCtx.ResponseHeadersToRemove
		clusters = append(clusters, cw)
	}

	action := outRoute.GetRoute()
	routeAction := &envoyroutev3.Route_Route{
		Route: action,
	}

	var routeErr error
	if len(backendPolicyErrs) > 0 && (backendsLeft == 0 || action.GetClusterSpecifier() != nil) {
		// No backend is left to receive traffic, or a backend plugin set the cluster specifier so
		// the blackhole cluster would not be used: the route fails closed, like route-level policy errors.
		routeErr = errors.Join(backendPolicyErrs...)
	}
	switch len(clusters) {
	// case 0:
	// TODO: we should never get here
	case 1:
		// Only set the cluster name if unspecified since a plugin may have set it.
		if action.GetClusterSpecifier() == nil {
			action.ClusterSpecifier = &envoyroutev3.RouteAction_Cluster{
				Cluster: clusters[0].GetName(),
			}
		}
		// Skip setting the typed per filter config here, set it in the envoyRoutes() after runRoutePlugins runs

	default:
		// Only set weighted clusters if unspecified since a plugin may have set it.
		if action.GetClusterSpecifier() == nil {
			action.ClusterSpecifier = &envoyroutev3.RouteAction_WeightedClusters{
				WeightedClusters: &envoyroutev3.WeightedCluster{
					Clusters: clusters,
				},
			}
		}
	}

	for _, backend := range in.Backends {
		if back := backend.Backend.BackendObject; back != nil && back.AppProtocol == ir.WebSocketAppProtocol {
			// add websocket upgrade if not already present
			if !slices.ContainsFunc(action.GetUpgradeConfigs(), func(uc *envoyroutev3.RouteAction_UpgradeConfig) bool {
				return uc.GetUpgradeType() == webSocketUpgradeType
			}) {
				action.UpgradeConfigs = append(action.GetUpgradeConfigs(), &envoyroutev3.RouteAction_UpgradeConfig{
					UpgradeType: webSocketUpgradeType,
				})
			}
		}
	}
	return routeAction, backendPolicyErrs, routeErr
}

// receivesTraffic reports whether a backend that translated without errors receives a share of
// the route's traffic: it is resolved and has a non-zero weight.
func receivesTraffic(backend ir.BackendRefIR) bool {
	return backend.Err == nil && backend.ClusterName != wellknown.BlackholeClusterName && backend.Weight > 0
}

// creates Envoy routes for each matcher provided on our Gateway route
func (h *httpRouteConfigurationTranslator) initRoutes(
	in ir.HttpRouteRuleMatchIR,
	generatedName string,
) *envoyroutev3.Route {
	out := &envoyroutev3.Route{
		Match: translateMatcher(in.Match),
	}
	name := in.Name
	if name != "" {
		out.Name = fmt.Sprintf("%s-%s-matcher-%d", generatedName, name, in.MatchIndex)
	} else {
		out.Name = fmt.Sprintf("%s-matcher-%d", generatedName, in.MatchIndex)
	}

	return out
}

func translateMatcher(matcher gwv1.HTTPRouteMatch) *envoyroutev3.RouteMatch {
	match := &envoyroutev3.RouteMatch{
		Headers:         envoyHeaderMatcher(matcher.Headers),
		QueryParameters: envoyQueryMatcher(matcher.QueryParams),
	}
	if matcher.Method != nil {
		match.Headers = append(match.GetHeaders(), &envoyroutev3.HeaderMatcher{
			Name: ":method",
			HeaderMatchSpecifier: &envoyroutev3.HeaderMatcher_StringMatch{
				StringMatch: &envoy_type_matcher_v3.StringMatcher{
					MatchPattern: &envoy_type_matcher_v3.StringMatcher_Exact{
						Exact: string(*matcher.Method),
					},
				},
			},
		})
	}

	setEnvoyPathMatcher(matcher, match)
	return match
}

var separatedPathRegex = regexp.MustCompile("^[^?#]+[^?#/]$")

func isValidPathSeparated(path string) bool {
	// see envoy docs:
	//	Expect the value to not contain "?" or "#" and not to end in "/"
	return separatedPathRegex.MatchString(path)
}

func setEnvoyPathMatcher(match gwv1.HTTPRouteMatch, out *envoyroutev3.RouteMatch) {
	pathType, pathValue := routeutils.ParsePath(match.Path)
	switch pathType {
	case gwv1.PathMatchPathPrefix:
		if len(pathValue) > 1 {
			// per Gateway API spec, a trailing slash on a PathPrefix value is ignored.
			pathValue = strings.TrimSuffix(pathValue, "/")
		}
		if !isValidPathSeparated(pathValue) {
			out.PathSpecifier = &envoyroutev3.RouteMatch_Prefix{
				Prefix: pathValue,
			}
		} else {
			out.PathSpecifier = &envoyroutev3.RouteMatch_PathSeparatedPrefix{
				PathSeparatedPrefix: pathValue,
			}
		}
	case gwv1.PathMatchExact:
		out.PathSpecifier = &envoyroutev3.RouteMatch_Path{
			Path: pathValue,
		}
	case gwv1.PathMatchRegularExpression:
		out.PathSpecifier = &envoyroutev3.RouteMatch_SafeRegex{
			SafeRegex: &envoy_type_matcher_v3.RegexMatcher{
				Regex: pathValue,
			},
		}
	}
}

func envoyHeaderMatcher(in []gwv1.HTTPHeaderMatch) []*envoyroutev3.HeaderMatcher {
	var out []*envoyroutev3.HeaderMatcher
	for _, matcher := range in {
		envoyMatch := &envoyroutev3.HeaderMatcher{
			Name: string(matcher.Name),
		}
		regex := false
		if matcher.Type != nil && *matcher.Type == gwv1.HeaderMatchRegularExpression {
			regex = true
		}

		// TODO: not sure if we should do PresentMatch according to the spec.
		if matcher.Value == "" {
			envoyMatch.HeaderMatchSpecifier = &envoyroutev3.HeaderMatcher_PresentMatch{
				PresentMatch: true,
			}
		} else {
			if regex {
				envoyMatch.HeaderMatchSpecifier = &envoyroutev3.HeaderMatcher_StringMatch{
					StringMatch: &envoy_type_matcher_v3.StringMatcher{
						MatchPattern: &envoy_type_matcher_v3.StringMatcher_SafeRegex{
							SafeRegex: &envoy_type_matcher_v3.RegexMatcher{
								Regex: matcher.Value,
							},
						},
					},
				}
			} else {
				envoyMatch.HeaderMatchSpecifier = &envoyroutev3.HeaderMatcher_StringMatch{
					StringMatch: &envoy_type_matcher_v3.StringMatcher{
						MatchPattern: &envoy_type_matcher_v3.StringMatcher_Exact{
							Exact: matcher.Value,
						},
					},
				}
			}
		}
		out = append(out, envoyMatch)
	}
	return out
}

func envoyQueryMatcher(in []gwv1.HTTPQueryParamMatch) []*envoyroutev3.QueryParameterMatcher {
	var out []*envoyroutev3.QueryParameterMatcher
	for _, matcher := range in {
		envoyMatch := &envoyroutev3.QueryParameterMatcher{
			Name: string(matcher.Name),
		}
		regex := false
		if matcher.Type != nil && *matcher.Type == gwv1.QueryParamMatchRegularExpression {
			regex = true
		}

		// TODO: not sure if we should do PresentMatch according to the spec.
		if matcher.Value == "" {
			envoyMatch.QueryParameterMatchSpecifier = &envoyroutev3.QueryParameterMatcher_PresentMatch{
				PresentMatch: true,
			}
		} else {
			if regex {
				envoyMatch.QueryParameterMatchSpecifier = &envoyroutev3.QueryParameterMatcher_StringMatch{
					StringMatch: &envoy_type_matcher_v3.StringMatcher{
						MatchPattern: &envoy_type_matcher_v3.StringMatcher_SafeRegex{
							SafeRegex: &envoy_type_matcher_v3.RegexMatcher{
								Regex: matcher.Value,
							},
						},
					},
				}
			} else {
				envoyMatch.QueryParameterMatchSpecifier = &envoyroutev3.QueryParameterMatcher_StringMatch{
					StringMatch: &envoy_type_matcher_v3.StringMatcher{
						MatchPattern: &envoy_type_matcher_v3.StringMatcher_Exact{
							Exact: matcher.Value,
						},
					},
				}
			}
		}
		out = append(out, envoyMatch)
	}
	return out
}

// summarizeRuleErrors renders err for a route status condition: flattens
// errors.Join trees, dedupes and sorts on (PolicyRef.IDWithSectionName, msg)
// for deterministic status output. err itself is not modified, so
// callers can still errors.Is/As against it.
func summarizeRuleErrors(err error) string {
	if err == nil {
		return ""
	}
	// Flatten any nested errors.
	flatErrs := ir.FlattenJoinedErr(err)

	type key struct{ refID, msg string }
	seen := make(map[key]struct{}, len(flatErrs))
	type item struct {
		refID, msg, rendered string
	}
	items := make([]item, 0, len(flatErrs))

	for _, flatErr := range flatErrs {
		// Extract key.
		var refID, msg string
		var pe *ir.PolicyError
		if errors.As(flatErr, &pe) {
			if pe.Ref != nil {
				refID = pe.Ref.IDWithSectionName()
			}
			if pe.Err != nil {
				msg = pe.Err.Error()
			}
		} else {
			msg = flatErr.Error()
		}
		// Dedupe on (refID, msg).
		k := key{refID, msg}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		items = append(items, item{
			refID:    refID,
			msg:      msg,
			rendered: flatErr.Error(),
		})
	}
	// Sort on (refID, msg) for deterministic status message.
	slices.SortFunc(items, func(a, b item) int {
		if c := strings.Compare(a.refID, b.refID); c != 0 {
			return c
		}
		return strings.Compare(a.msg, b.msg)
	})

	// Build the status message.
	var b strings.Builder
	for i, it := range items {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(it.rendered)
	}
	return b.String()
}
