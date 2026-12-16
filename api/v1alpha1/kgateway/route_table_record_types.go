package kgateway

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// +kubebuilder:rbac:groups=gateway.kgateway.dev,resources=routetablerecords,verbs=get;list;watch;create;update;delete

// +kubebuilder:printcolumn:name="Route",type=string,JSONPath=".spec.routeRef.name",description="The route the record describes."
// +kubebuilder:printcolumn:name="Gateway Namespace",type=string,JSONPath=".spec.gatewayRef.namespace",description="The namespace of the Gateway the route is served on."
// +kubebuilder:printcolumn:name="Gateway",type=string,JSONPath=".spec.gatewayRef.name",description="The Gateway the route is served on."
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp",description="The age of the record."

// RouteTableRecord describes what the controller programmed on one Gateway for one
// route: the listeners and hostnames the route is served on, the action of each match,
// the order the proxy tries the matches in, and the policies that apply.
//
// The controller writes one RouteTableRecord per Gateway and route, in the route's
// namespace, when the route table mode is ANNOTATED or ALL. Users do not write it.
// Changes made by anyone else are overwritten.
//
// Note: This API is experimental and subject to breaking changes in future releases.
//
// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={app=kgateway,app.kubernetes.io/name=kgateway}
// +kubebuilder:resource:categories=kgateway,shortName=rtr
type RouteTableRecord struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec RouteTableRecordSpec `json:"spec"`
}

// +kubebuilder:object:root=true
type RouteTableRecordList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []RouteTableRecord `json:"items"`
}

// RouteTableRecordSpec is the record of one route on one Gateway.
type RouteTableRecordSpec struct {
	// RouteRef is the route the record describes. It is in the record's namespace.
	//
	// +required
	RouteRef RouteTableObjectReference `json:"routeRef"`
	// GatewayRef is the Gateway the route is served on.
	//
	// +required
	GatewayRef RouteTableObjectReference `json:"gatewayRef"`
	// Servers lists the listener hostnames that a match of the route is served on.
	//
	// +optional
	Servers []RouteTableServer `json:"servers,omitempty"`
	// Rules lists the rules of the route that reach the Gateway, directly or through
	// delegation.
	//
	// +optional
	Rules []RouteTableRule `json:"rules,omitempty"`
}

// RouteTableObjectReference identifies a Kubernetes object, and optionally a section
// of it.
type RouteTableObjectReference struct {
	// Group is the API group of the object. It is omitted for the core group.
	//
	// +optional
	Group *string `json:"group,omitempty"`
	// Kind is the kind of the object.
	//
	// +optional
	Kind *string `json:"kind,omitempty"`
	// Namespace is the namespace of the object.
	//
	// +optional
	Namespace *string `json:"namespace,omitempty"`
	// Name is the name of the object. It is omitted for a policy that has no object,
	// such as a Gateway API filter written inline in a route rule.
	//
	// +optional
	Name *string `json:"name,omitempty"`
	// SectionName is the name of a section of the object, such as a listener.
	//
	// +optional
	SectionName *string `json:"sectionName,omitempty"`
}

// RouteTableServer is one hostname on one listener.
type RouteTableServer struct {
	// Name identifies the server in the Gateway. Matches refer to it. Records of other
	// routes on the same Gateway use the same name for the same server.
	//
	// +required
	Name string `json:"name"`
	// Listener is the Gateway or ListenerSet that owns the listener, with the listener
	// name in sectionName.
	//
	// +required
	Listener RouteTableObjectReference `json:"listener"`
	// Hostname is the hostname the server answers for. "*" matches every host.
	//
	// +required
	Hostname string `json:"hostname"`
	// Port is the Gateway API listener port.
	//
	// +required
	Port int32 `json:"port"`
	// Protocol is the Gateway API listener protocol.
	//
	// +required
	Protocol string `json:"protocol"`
	// Policies are the policies applied at listener and Gateway scope, highest priority
	// first. They are not merged with route policies: for each proxy filter, the most
	// specific scope that configures it wins.
	//
	// +optional
	Policies []RouteTablePolicy `json:"policies,omitempty"`
	// Replaced is true when every request to this server gets a 500 response because
	// the listener or hostname configuration was invalid.
	//
	// +optional
	Replaced *bool `json:"replaced,omitempty"`
	// Message says why the server was replaced.
	//
	// +optional
	Message *string `json:"message,omitempty"`
}

// RouteTableRule is one rule of the route.
type RouteTableRule struct {
	// RuleIndex is the position of the rule in the route's spec.
	//
	// +required
	RuleIndex int32 `json:"ruleIndex"`
	// Name is the name of the rule, when it has one.
	//
	// +optional
	Name *string `json:"name,omitempty"`
	// Paths holds one entry per delegation chain the rule is reached through. A route
	// attached directly to the Gateway has one entry with no chain.
	//
	// +required
	// +kubebuilder:validation:MinItems=1
	Paths []RouteTablePath `json:"paths"`
}

// RouteTablePath is a rule reached through one delegation chain.
type RouteTablePath struct {
	// Chain lists the delegating parent rules, starting from the route attached to the
	// listener. It is empty for a route that is not delegated to.
	//
	// +optional
	Chain []RouteTableHop `json:"chain,omitempty"`
	// Backends are the backends of the rule.
	//
	// +optional
	Backends []RouteTableBackend `json:"backends,omitempty"`
	// Policies are the policies applied at route scope, highest priority first,
	// including those inherited from the delegation chain.
	//
	// +optional
	Policies []RouteTablePolicy `json:"policies,omitempty"`
	// Matches are the matches of the rule and what the proxy does with each.
	//
	// +required
	Matches []RouteTableMatch `json:"matches"`
}

// RouteTableHop is one delegating parent rule match.
type RouteTableHop struct {
	// Route is the delegating route.
	//
	// +required
	Route RouteTableObjectReference `json:"route"`
	// RuleIndex is the position of the delegating rule in the route's spec.
	//
	// +required
	RuleIndex int32 `json:"ruleIndex"`
	// RuleName is the name of the delegating rule, when it has one.
	//
	// +optional
	RuleName *string `json:"ruleName,omitempty"`
	// MatchIndex is the position of the delegating match in the rule's spec.
	//
	// +required
	MatchIndex int32 `json:"matchIndex"`
}

// RouteTableBackend is one backend of a rule.
type RouteTableBackend struct {
	// Ref is the backend object. It is omitted when the backend could not be resolved.
	//
	// +optional
	Ref *RouteTableObjectReference `json:"ref,omitempty"`
	// Port is the backend port.
	//
	// +optional
	Port *int32 `json:"port,omitempty"`
	// Weight is the weight of the backend in the rule.
	//
	// +required
	Weight int32 `json:"weight"`
	// Error says why the backend could not be resolved.
	//
	// +optional
	Error *string `json:"error,omitempty"`
}

// RouteTableAction says what the proxy does with requests for a match.
//
// +kubebuilder:validation:Enum=Forward;Redirect;DirectResponse;Replaced;Dropped;Shadowed
type RouteTableAction string

const (
	// RouteTableActionForward routes the request to the rule's backends.
	RouteTableActionForward RouteTableAction = "Forward"
	// RouteTableActionRedirect answers the request with a redirect.
	RouteTableActionRedirect RouteTableAction = "Redirect"
	// RouteTableActionDirectResponse answers the request with a configured direct response.
	RouteTableActionDirectResponse RouteTableAction = "DirectResponse"
	// RouteTableActionReplaced answers the request with a 500 response because the
	// route, its hostname or its listener configuration was invalid.
	RouteTableActionReplaced RouteTableAction = "Replaced"
	// RouteTableActionDropped means the match is not programmed on the proxy.
	RouteTableActionDropped RouteTableAction = "Dropped"
	// RouteTableActionShadowed means the match is programmed but gets no requests: an
	// earlier match on the same server matches every request this match would.
	RouteTableActionShadowed RouteTableAction = "Shadowed"
)

// RouteTableMatch is one match of a rule and what the proxy does with it. A match with
// different outcomes on different servers has one entry per outcome.
type RouteTableMatch struct {
	// MatchIndex is the position of the match in the rule's spec.
	//
	// +required
	MatchIndex int32 `json:"matchIndex"`
	// Match is the match as programmed. For a delegated route that inherits its parent's
	// matcher, the parent's matcher is merged in.
	//
	// +required
	Match RouteTableHTTPMatch `json:"match"`
	// Servers lists the servers this entry applies to.
	//
	// +required
	// +kubebuilder:validation:MinItems=1
	Servers []RouteTableMatchServer `json:"servers"`
	// Action says what the proxy does with requests for the match.
	//
	// +required
	Action RouteTableAction `json:"action"`
	// Message says why the match was replaced, dropped or shadowed.
	//
	// +optional
	Message *string `json:"message,omitempty"`
	// ShadowedBy is set when action is Shadowed. It identifies an earlier match on the
	// same servers that matches every request this match would. The controller reports
	// only the shadowing it can prove, so a match without this field can still be one
	// that never gets a request.
	//
	// +optional
	ShadowedBy *RouteTableMatchReference `json:"shadowedBy,omitempty"`
	// Rewrite is set when a forwarded request has its path or host rewritten.
	//
	// +optional
	Rewrite *RouteTableRewrite `json:"rewrite,omitempty"`
}

// RouteTableHTTPMatch is the request match of a route, with the field names of a
// Gateway API HTTPRouteMatch. Every type is written out, including the Gateway API
// defaults.
type RouteTableHTTPMatch struct {
	// Path is the path the request must have.
	//
	// +required
	Path RouteTablePathMatch `json:"path"`
	// Headers lists the headers the request must have.
	//
	// +optional
	Headers []RouteTableValueMatch `json:"headers,omitempty"`
	// QueryParams lists the query parameters the request must have.
	//
	// +optional
	QueryParams []RouteTableValueMatch `json:"queryParams,omitempty"`
	// Method is the HTTP method the request must have. It is omitted when the match
	// accepts every method.
	//
	// +optional
	Method *string `json:"method,omitempty"`
}

// RouteTablePathMatch is the path condition of a match.
type RouteTablePathMatch struct {
	// Type is the Gateway API path match type: Exact, PathPrefix or RegularExpression.
	//
	// +required
	Type string `json:"type"`
	// Value is the path, prefix or regular expression.
	//
	// +required
	Value string `json:"value"`
}

// RouteTableValueMatch is a header or query parameter condition of a match.
type RouteTableValueMatch struct {
	// Type is the Gateway API match type: Exact or RegularExpression.
	//
	// +required
	Type string `json:"type"`
	// Name is the name of the header or query parameter.
	//
	// +required
	Name string `json:"name"`
	// Value is the value or regular expression. It is omitted when the header or query
	// parameter only has to be present.
	//
	// +optional
	Value *string `json:"value,omitempty"`
}

// RouteTableMatchServer is one server a match is served on.
type RouteTableMatchServer struct {
	// Name is the name of an entry in spec.servers.
	//
	// +required
	Name string `json:"name"`
	// Order is the position of the match in the server's route list. The proxy tries
	// the routes of a server in ascending order and uses the first that matches the
	// request. To get the evaluation order for a server, sort the matches of every
	// record of the Gateway that names the server. Positions are not contiguous. Order
	// is omitted when the match is not programmed on the server.
	//
	// +optional
	Order *int32 `json:"order,omitempty"`
}

// RouteTableMatchReference identifies one match of a route rule.
type RouteTableMatchReference struct {
	// Route is the route that has the match.
	//
	// +required
	Route RouteTableObjectReference `json:"route"`
	// RuleIndex is the position of the rule in the route's spec.
	//
	// +required
	RuleIndex int32 `json:"ruleIndex"`
	// MatchIndex is the position of the match in the rule's spec.
	//
	// +required
	MatchIndex int32 `json:"matchIndex"`
}

// RouteTableRewritePathType says how the path of a forwarded request is rewritten.
//
// +kubebuilder:validation:Enum=ReplacePrefixMatch;ReplaceFullPath;RegexReplace
type RouteTableRewritePathType string

const (
	// RouteTableRewriteReplacePrefixMatch replaces the matched path prefix with pathValue.
	RouteTableRewriteReplacePrefixMatch RouteTableRewritePathType = "ReplacePrefixMatch"
	// RouteTableRewriteReplaceFullPath replaces the whole path with pathValue.
	RouteTableRewriteReplaceFullPath RouteTableRewritePathType = "ReplaceFullPath"
	// RouteTableRewriteRegexReplace replaces the part of the path that regexPattern
	// matches with regexSubstitution.
	RouteTableRewriteRegexReplace RouteTableRewritePathType = "RegexReplace"
)

// RouteTableRewrite is the URL rewrite applied to a forwarded request.
type RouteTableRewrite struct {
	// PathType says how the path is rewritten. It is omitted when the path is not
	// rewritten.
	//
	// +optional
	PathType *RouteTableRewritePathType `json:"pathType,omitempty"`
	// PathValue is the replacement for ReplacePrefixMatch and ReplaceFullPath.
	//
	// +optional
	PathValue *string `json:"pathValue,omitempty"`
	// RegexPattern is the pattern for RegexReplace.
	//
	// +optional
	RegexPattern *string `json:"regexPattern,omitempty"`
	// RegexSubstitution is the substitution for RegexReplace.
	//
	// +optional
	RegexSubstitution *string `json:"regexSubstitution,omitempty"`
	// Hostname is the replacement Host header, when it is rewritten to a fixed value.
	//
	// +optional
	Hostname *string `json:"hostname,omitempty"`
}

// RouteTablePolicy is one policy that applies to a route or server.
type RouteTablePolicy struct {
	// Ref identifies the policy. Only group and kind are set for a policy that has no
	// object, such as a Gateway API filter written inline in a route rule.
	//
	// +required
	Ref RouteTableObjectReference `json:"ref"`
	// Fields lists the top-level policy fields this policy supplied to the merged
	// result. It is empty for policy kinds that are not merged, where the whole policy
	// applies.
	//
	// +optional
	Fields []string `json:"fields,omitempty"`
	// Error is the policy's own error, if it has one.
	//
	// +optional
	Error *string `json:"error,omitempty"`
}
