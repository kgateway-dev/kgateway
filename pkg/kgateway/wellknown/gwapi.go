package wellknown

import (
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"
	gwxv1a1 "sigs.k8s.io/gateway-api/apisx/v1alpha1"
)

const (
	// Group string for Gateway API resources
	GatewayGroup = gwv1.GroupName
	// ListenerSetGroup is the promoted ListenerSet API group.
	ListenerSetGroup = gwv1.GroupName
	// XListenerSetGroup is the legacy experimental ListenerSet API group.
	// TODO: Remove legacy XListenerSet support once the nightly matrix no longer targets
	// Gateway API releases that only serve gateway.networking.x-k8s.io XListenerSets.
	XListenerSetGroup = gwxv1a1.GroupName

	// Kind strings
	ServiceKind          = "Service"
	ConfigMapKind        = "ConfigMap"
	SecretKind           = "Secret"
	HTTPRouteKind        = "HTTPRoute"
	TCPRouteKind         = "TCPRoute"
	TLSRouteKind         = "TLSRoute"
	GRPCRouteKind        = "GRPCRoute"
	GatewayKind          = "Gateway"
	GatewayClassKind     = "GatewayClass"
	ReferenceGrantKind   = "ReferenceGrant"
	BackendTLSPolicyKind = "BackendTLSPolicy"

	// ListenerSetKind is the promoted ListenerSet kind.
	ListenerSetKind = "ListenerSet"
	// XListenerSetKind is the legacy experimental ListenerSet kind.
	// TODO: Remove legacy XListenerSet support once the nightly matrix no longer targets
	// Gateway API releases that only serve gateway.networking.x-k8s.io XListenerSets.
	XListenerSetKind = "XListenerSet"

	// List Kind strings
	HTTPRouteListKind      = "HTTPRouteList"
	GatewayListKind        = "GatewayList"
	GatewayClassListKind   = "GatewayClassList"
	ReferenceGrantListKind = "ReferenceGrantList"

	// Gateway API CRD names
	TCPRouteCRDName = "tcproutes.gateway.networking.k8s.io"
	TLSRouteCRDName = "tlsroutes.gateway.networking.k8s.io"

	// TLSRouteV1Alpha3Version names the v1alpha3 TLSRoute API. kgateway's
	// internal routing representation is *gwv1a2.TLSRoute — v1 and v1alpha3
	// are both converted into it on read — but status updates are written
	// back in whichever served version each object was read as, not
	// re-pivoted through v1alpha2. This symbol exists so we can discover,
	// watch (including via the dynamic/unstructured fallback when Istio's
	// CRDWatcher hides the v1alpha3 CRD from the typed client), and write
	// status on v1alpha3 objects.
	TLSRouteV1Alpha3Version = "v1alpha3"
)

var (
	GatewayGVK = schema.GroupVersionKind{
		Group:   GatewayGroup,
		Version: gwv1.GroupVersion.Version,
		Kind:    GatewayKind,
	}
	GatewayGVR = schema.GroupVersionResource{
		Group:    GatewayGroup,
		Version:  gwv1.GroupVersion.Version,
		Resource: "gateways",
	}
	GatewayClassGVK = schema.GroupVersionKind{
		Group:   GatewayGroup,
		Version: gwv1.GroupVersion.Version,
		Kind:    GatewayClassKind,
	}
	GatewayClassGVR = schema.GroupVersionResource{
		Group:    GatewayGroup,
		Version:  gwv1.GroupVersion.Version,
		Resource: "gatewayclasses",
	}
	HTTPRouteGVK = schema.GroupVersionKind{
		Group:   GatewayGroup,
		Version: gwv1.GroupVersion.Version,
		Kind:    HTTPRouteKind,
	}
	HTTPRouteGVR = schema.GroupVersionResource{
		Group:    GatewayGroup,
		Version:  gwv1.GroupVersion.Version,
		Resource: "httproutes",
	}
	TLSRouteV1GVR = schema.GroupVersionResource{
		Group:    GatewayGroup,
		Version:  gwv1.GroupVersion.Version,
		Resource: "tlsroutes",
	}
	TLSRouteV1GVK = schema.GroupVersionKind{
		Group:   GatewayGroup,
		Version: gwv1.GroupVersion.Version,
		Kind:    TLSRouteKind,
	}
	TLSRouteGVK = schema.GroupVersionKind{
		Group:   GatewayGroup,
		Version: gwv1a2.GroupVersion.Version,
		Kind:    TLSRouteKind,
	}
	TLSRouteGVR = schema.GroupVersionResource{
		Group:    GatewayGroup,
		Version:  gwv1a2.GroupVersion.Version,
		Resource: "tlsroutes",
	}
	TLSRouteV1Alpha3GVK = schema.GroupVersionKind{
		Group:   GatewayGroup,
		Version: TLSRouteV1Alpha3Version,
		Kind:    TLSRouteKind,
	}
	TLSRouteV1Alpha3GVR = schema.GroupVersionResource{
		Group:    GatewayGroup,
		Version:  TLSRouteV1Alpha3Version,
		Resource: "tlsroutes",
	}
	TCPRouteV1GVK = schema.GroupVersionKind{
		Group:   GatewayGroup,
		Version: gwv1.GroupVersion.Version,
		Kind:    TCPRouteKind,
	}
	TCPRouteV1GVR = schema.GroupVersionResource{
		Group:    GatewayGroup,
		Version:  gwv1.GroupVersion.Version,
		Resource: "tcproutes",
	}
	TCPRouteGVK = schema.GroupVersionKind{
		Group:   GatewayGroup,
		Version: gwv1a2.GroupVersion.Version,
		Kind:    TCPRouteKind,
	}
	TCPRouteGVR = schema.GroupVersionResource{
		Group:    GatewayGroup,
		Version:  gwv1a2.GroupVersion.Version,
		Resource: "tcproutes",
	}
	GRPCRouteGVK = schema.GroupVersionKind{
		Group:   GatewayGroup,
		Version: gwv1.GroupVersion.Version,
		Kind:    GRPCRouteKind,
	}
	GRPCRouteGVR = schema.GroupVersionResource{
		Group:    GatewayGroup,
		Version:  gwv1.GroupVersion.Version,
		Resource: "grpcroutes",
	}
	ReferenceGrantGVK = schema.GroupVersionKind{
		Group:   GatewayGroup,
		Version: gwv1b1.GroupVersion.Version,
		Kind:    ReferenceGrantKind,
	}
	ReferenceGrantGVR = schema.GroupVersionResource{
		Group:    GatewayGroup,
		Version:  gwv1b1.GroupVersion.Version,
		Resource: "referencegrants",
	}
	BackendTLSPolicyGVK = schema.GroupVersionKind{
		Group:   GatewayGroup,
		Version: gwv1.GroupVersion.Version,
		Kind:    BackendTLSPolicyKind,
	}
	BackendTLSPolicyGVR = schema.GroupVersionResource{
		Group:    GatewayGroup,
		Version:  gwv1.GroupVersion.Version,
		Resource: "backendtlspolicies",
	}

	TCPRouteCRD = apiextv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name: TCPRouteCRDName,
		},
	}

	ListenerSetGVK = schema.GroupVersionKind{
		Group:   ListenerSetGroup,
		Version: gwv1.GroupVersion.Version,
		Kind:    ListenerSetKind,
	}
	ListenerSetGVR = schema.GroupVersionResource{
		Group:    ListenerSetGroup,
		Version:  gwv1.GroupVersion.Version,
		Resource: "listenersets",
	}

	// XListenerSetGVK is the legacy experimental ListenerSet GVK.
	// TODO: Remove legacy XListenerSet support once the nightly matrix no longer targets
	// Gateway API releases that only serve gateway.networking.x-k8s.io XListenerSets.
	XListenerSetGVK = schema.GroupVersionKind{
		Group:   XListenerSetGroup,
		Version: gwxv1a1.GroupVersion.Version,
		Kind:    XListenerSetKind,
	}
	// XListenerSetGVR is the legacy experimental ListenerSet GVR.
	// TODO: Remove legacy XListenerSet support once the nightly matrix no longer targets
	// Gateway API releases that only serve gateway.networking.x-k8s.io XListenerSets.
	XListenerSetGVR = schema.GroupVersionResource{
		Group:    XListenerSetGroup,
		Version:  gwxv1a1.GroupVersion.Version,
		Resource: "xlistenersets",
	}
)

// ListenerParentGVK preserves explicit kinds, including legacy XListenerSets.
// Typed informers may omit TypeMeta on Gateways and promoted ListenerSets.
func ListenerParentGVK(parent runtime.Object) schema.GroupVersionKind {
	gvk := parent.GetObjectKind().GroupVersionKind()
	if !gvk.Empty() {
		return gvk
	}
	switch parent.(type) {
	case *gwv1.Gateway:
		return GatewayGVK
	case *gwv1.ListenerSet:
		return ListenerSetGVK
	}
	return gvk
}

func IsListenerSetGVK(gvk schema.GroupVersionKind) bool {
	return gvk == ListenerSetGVK || gvk == XListenerSetGVK
}

func AllListenerSetGVKs() []schema.GroupVersionKind {
	return []schema.GroupVersionKind{ListenerSetGVK, XListenerSetGVK}
}

// RetiredWaypointClassName is the GatewayClass kgateway created when it could run as
// an Istio ambient waypoint. That support was removed, but the class object and its
// Gateways can outlive an upgrade.
const RetiredWaypointClassName = "kgateway-waypoint"

// waypointInboundBindingAnnotation was set on the waypoint GatewayClass, whatever
// name it was configured with.
const waypointInboundBindingAnnotation = "ambient.istio.io/waypoint-inbound-binding"

// IsRetiredWaypointClass reports whether gwc is a waypoint GatewayClass left over
// from before waypoint support was removed. Its Gateways are ignored rather than
// reconciled as ingress gateways, which would replace their ClusterIP Service with
// a LoadBalancer and drop the waypoint port and pod settings.
func IsRetiredWaypointClass(gwc *gwv1.GatewayClass) bool {
	if gwc.Name == RetiredWaypointClassName {
		return true
	}
	_, ok := gwc.Annotations[waypointInboundBindingAnnotation]
	return ok
}
