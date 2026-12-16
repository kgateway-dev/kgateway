package ir

import (
	"reflect"

	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// Actions a RouteTableMatch can report.
const (
	// RouteTableActionForward routes the request to the rule's backends.
	RouteTableActionForward = "Forward"
	// RouteTableActionRedirect answers the request with a redirect.
	RouteTableActionRedirect = "Redirect"
	// RouteTableActionDirectResponse answers the request with a configured direct response.
	RouteTableActionDirectResponse = "DirectResponse"
	// RouteTableActionReplaced answers the request with a 500 because the route, its
	// virtual host or its route configuration was invalid.
	RouteTableActionReplaced = "Replaced"
	// RouteTableActionDropped means the match is not programmed on the proxy.
	RouteTableActionDropped = "Dropped"
	// RouteTableActionShadowed means the match is programmed but gets no requests: an
	// earlier match on the same server matches every request this match would.
	RouteTableActionShadowed = "Shadowed"
)

// RouteTableShadowedMessage is the message of a shadowed match.
const RouteTableShadowedMessage = "an earlier match on the same server matches every request this match would"

// Path rewrite types a RouteTableRewrite can report.
const (
	RouteTableRewriteReplacePrefixMatch = "ReplacePrefixMatch"
	RouteTableRewriteReplaceFullPath    = "ReplaceFullPath"
	RouteTableRewriteRegexReplace       = "RegexReplace"
)

// GatewayRouteTable describes what one Gateway's translation programmed for each
// HTTPRoute rule: the listeners and hostnames it is served on, its delegation chain,
// the action it takes, and the policies that apply to it.
type GatewayRouteTable struct {
	Gateway types.NamespacedName
	// Servers holds one entry per listener and virtual host that a route is served on.
	Servers []RouteTableServer
	// Routes holds one entry per route rule and delegation chain.
	Routes []RouteTableRoute
}

func (t GatewayRouteTable) ResourceName() string {
	return t.Gateway.String()
}

func (t GatewayRouteTable) Equals(o GatewayRouteTable) bool {
	return t.Gateway == o.Gateway &&
		reflect.DeepEqual(t.Servers, o.Servers) &&
		reflect.DeepEqual(t.Routes, o.Routes)
}

// RouteTableObjectRef identifies a Kubernetes object, and optionally a section of it.
type RouteTableObjectRef struct {
	Group       string `json:"group,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Namespace   string `json:"namespace,omitempty"`
	Name        string `json:"name,omitempty"`
	SectionName string `json:"sectionName,omitempty"`
}

// RouteTableServer is one hostname on one listener.
type RouteTableServer struct {
	// Name is unique within the table. RouteTableMatch.Servers refers to it.
	Name string `json:"name"`
	// Listener is the Gateway or ListenerSet that owns the listener, with the listener
	// name in SectionName.
	Listener RouteTableObjectRef `json:"listener"`
	// Hostname is the virtual host's domain. "*" matches every host.
	Hostname string `json:"hostname"`
	// Port is the Gateway API listener port.
	Port int32 `json:"port"`
	// Protocol is the Gateway API listener protocol.
	Protocol string `json:"protocol"`
	// Policies are the policies applied at listener and gateway scope, highest
	// priority first. They are not merged with route policies: for each proxy filter
	// the most specific scope that configures it wins.
	Policies []RouteTablePolicy `json:"policies,omitempty"`
	// Replaced is true when every request to this server gets a 500 because its
	// virtual host or route configuration was invalid.
	Replaced bool `json:"replaced,omitempty"`
	// Message says why the server was replaced.
	Message string `json:"message,omitempty"`
}

// RouteTableRoute is one rule of an HTTPRoute, reached through one delegation chain.
type RouteTableRoute struct {
	Route RouteTableObjectRef `json:"route"`
	// RouteUID is the UID of the route object.
	RouteUID types.UID `json:"routeUID,omitempty"`
	// RuleIndex is the position of the rule in the route's spec.
	RuleIndex int    `json:"ruleIndex"`
	RuleName  string `json:"ruleName,omitempty"`
	// Chain lists the delegating parent rules, starting from the route attached to
	// the listener. It is empty for a route that is not delegated to.
	Chain    []RouteTableHop     `json:"chain,omitempty"`
	Backends []RouteTableBackend `json:"backends,omitempty"`
	// Policies are the policies applied at route scope, highest priority first,
	// including those inherited from the delegation chain.
	Policies []RouteTablePolicy `json:"policies,omitempty"`
	Matches  []RouteTableMatch  `json:"matches"`
}

// RouteTableHop is one delegating parent rule match.
type RouteTableHop struct {
	Route      RouteTableObjectRef `json:"route"`
	RuleIndex  int                 `json:"ruleIndex"`
	RuleName   string              `json:"ruleName,omitempty"`
	MatchIndex int                 `json:"matchIndex"`
}

// RouteTableBackend is one backend of a rule.
type RouteTableBackend struct {
	Ref    RouteTableObjectRef `json:"ref"`
	Port   int32               `json:"port,omitempty"`
	Weight uint32              `json:"weight"`
	// Error says why the backend could not be resolved.
	Error string `json:"error,omitempty"`
}

// RouteTableMatch is one match of a rule and what the proxy does with it.
type RouteTableMatch struct {
	// MatchIndex is the position of the match in the rule's spec.
	MatchIndex int `json:"matchIndex"`
	// Match is the match as programmed. For a delegated route that inherits its
	// parent's matcher, the parent's matcher is merged in.
	Match gwv1.HTTPRouteMatch `json:"match"`
	// Servers lists the RouteTableServers this entry applies to.
	Servers []RouteTableMatchServer `json:"servers"`
	// Action is one of the RouteTableAction constants.
	Action string `json:"action"`
	// Message says why the match was replaced, dropped or shadowed.
	Message string `json:"message,omitempty"`
	// ShadowedBy is set when Action is Shadowed. It identifies an earlier match on the
	// same servers that matches every request this match would.
	ShadowedBy *RouteTableMatchRef `json:"shadowedBy,omitempty"`
	// Rewrite is set when a forwarded request has its path or host rewritten.
	Rewrite *RouteTableRewrite `json:"rewrite,omitempty"`
}

// RouteTableMatchServer is one server a match is served on.
type RouteTableMatchServer struct {
	// Name is the RouteTableServer.Name.
	Name string `json:"name"`
	// Order is the position of the match in the server's route list. The proxy tries
	// the routes of a server in ascending order and uses the first that matches the
	// request. Positions are not contiguous: routes that are not recorded also have
	// one. Order is nil when the match is not programmed on the server.
	Order *int `json:"order,omitempty"`
}

// RouteTableMatchRef identifies one match of a route rule.
type RouteTableMatchRef struct {
	Route RouteTableObjectRef `json:"route"`
	// RuleIndex and MatchIndex are positions in the route's spec.
	RuleIndex  int `json:"ruleIndex"`
	MatchIndex int `json:"matchIndex"`
}

// RouteTableRewrite is the URL rewrite applied to a forwarded request.
type RouteTableRewrite struct {
	// PathType is one of the RouteTableRewrite constants, or empty when the path is
	// not rewritten.
	PathType string `json:"pathType,omitempty"`
	// PathValue is the replacement for ReplacePrefixMatch and ReplaceFullPath.
	PathValue string `json:"pathValue,omitempty"`
	// RegexPattern and RegexSubstitution are set for RegexReplace.
	RegexPattern      string `json:"regexPattern,omitempty"`
	RegexSubstitution string `json:"regexSubstitution,omitempty"`
	// Hostname is the replacement Host header, when it is rewritten to a fixed value.
	Hostname string `json:"hostname,omitempty"`
}

// RouteTablePolicy is one policy that applies to a route or server.
type RouteTablePolicy struct {
	// Ref identifies the policy. Only Group and Kind are set for policies that have
	// no object, such as Gateway API filters written inline in a route rule.
	Ref RouteTableObjectRef `json:"ref"`
	// Fields lists the merge keys this policy supplied to the merged result. It is
	// empty for policy kinds that are not merged, where the whole policy applies.
	Fields []string `json:"fields,omitempty"`
	// Error is the policy's own error, if it has one.
	Error string `json:"error,omitempty"`
}
