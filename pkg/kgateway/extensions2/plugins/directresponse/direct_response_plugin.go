package directresponse

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"time"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	"istio.io/istio/pkg/kube/kclient"
	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/pluginutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	pluginsdkutils "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/utils"
)

type directResponse struct {
	// +noKrtEquals
	ct   time.Time
	spec kgateway.DirectResponseSpec
}

// in case multiple policies attached to the same resource, we sort by policy creation time.
func (d *directResponse) CreationTime() time.Time {
	return d.ct
}

func (d *directResponse) Equals(in any) bool {
	d2, ok := in.(*directResponse)
	if !ok {
		return false
	}
	// DirectResponseSpec contains pointer fields (Body, BodyFormat), so a struct
	// `==` would compare those by pointer identity. Because the IR is rebuilt from
	// a freshly decoded object on every recompute, equal specs get distinct
	// pointers and `==` would spuriously report inequality, triggering needless
	// re-translation. DirectResponseSpec is a plain (non-proto) API type, so a
	// value-based DeepEqual is correct here.
	return reflect.DeepEqual(d.spec, d2.spec)
}

type directResponsePluginGwPass struct {
	ir.UnimplementedProxyTranslationPass
	reporter reporter.Reporter
}

var _ ir.ProxyTranslationPass = &directResponsePluginGwPass{}

func NewPlugin(ctx context.Context, commoncol *collections.CommonCollections) sdk.Plugin {
	cli := kclient.NewFilteredDelayed[*kgateway.DirectResponse](
		commoncol.Client,
		wellknown.DirectResponseGVR,
		kclient.Filter{ObjectFilter: commoncol.Client.ObjectFilter()},
	)
	col := krt.WrapClient(cli, commoncol.KrtOpts.ToOptions("DirectResponse")...)
	gk := wellknown.DirectResponseGVK.GroupKind()

	policyCol := krt.NewCollection(col, func(krtctx krt.HandlerContext, i *kgateway.DirectResponse) *ir.PolicyWrapper {
		var errs []error
		precedenceWeight, err := pluginsdkutils.PolicyPrecedenceWeight(i)
		if err != nil {
			errs = append(errs, err)
		}
		pol := &ir.PolicyWrapper{
			ObjectSource: ir.ObjectSource{
				Group:     gk.Group,
				Kind:      gk.Kind,
				Namespace: i.Namespace,
				Name:      i.Name,
			},
			Policy:   i,
			PolicyIR: &directResponse{ct: i.CreationTimestamp.Time, spec: i.Spec},
			// no target refs for direct response
			Errors:           errs,
			PrecedenceWeight: precedenceWeight,
		}
		return pol
	})

	return sdk.Plugin{
		ContributesPolicies: map[schema.GroupKind]sdk.PolicyPlugin{
			wellknown.DirectResponseGVK.GroupKind(): {
				Name:     "directresponse",
				Policies: policyCol,
				RegisterPolicyStatus: pluginutils.RegisterPolicyStatus(
					wellknown.DirectResponseGVK,
					col,
					cli,
					commoncol.ControllerName,
					func(o *kgateway.DirectResponse) gwv1.PolicyStatus { return o.Status },
					func(om metav1.ObjectMeta, st gwv1.PolicyStatus) *kgateway.DirectResponse {
						return &kgateway.DirectResponse{ObjectMeta: om, Status: st}
					},
				),
				NewGatewayTranslationPass: NewGatewayTranslationPass,
			},
		},
	}
}

func NewGatewayTranslationPass(tctx ir.GwTranslationCtx, reporter reporter.Reporter) ir.ProxyTranslationPass {
	return &directResponsePluginGwPass{
		reporter: reporter,
	}
}

func (p *directResponsePluginGwPass) ApplyForRoute(pCtx *ir.RouteContext, outputRoute *envoyroutev3.Route) error {
	dr, ok := pCtx.Policy.(*directResponse)
	if !ok {
		return fmt.Errorf("internal error: expected *directResponse, got %T", pCtx.Policy)
	}
	// at this point, we have a valid DR reference that we should apply to the route.
	if outputRoute.GetAction() != nil {
		// the output route already has an action, which is incompatible with the DirectResponse,
		// so we'll return an error. note: the direct response plugin runs after other route plugins
		// that modify the output route (e.g. the redirect plugin), so this should be a rare case.
		outputRoute.Action = &envoyroutev3.Route_DirectResponse{
			DirectResponse: &envoyroutev3.DirectResponseAction{
				Status: http.StatusInternalServerError,
			},
		}
		return fmt.Errorf("DirectResponse cannot be applied to route with existing action: %T", outputRoute.GetAction())
	}

	drAction := &envoyroutev3.DirectResponseAction{
		Status: uint32(dr.spec.StatusCode), // nolint:gosec // G115: kubebuilder validation ensures safe for uint32
	}
	if dr.spec.Body != nil {
		drAction.Body = &envoycorev3.DataSource{
			Specifier: &envoycorev3.DataSource_InlineString{
				InlineString: *dr.spec.Body,
			},
		}
	} else if dr.spec.BodyFormat != nil {
		bodyFormat, err := pluginutils.EnvoyBodyFormat(dr.spec.BodyFormat)
		if err != nil {
			return err
		}
		drAction.BodyFormat = bodyFormat
	}
	outputRoute.Action = &envoyroutev3.Route_DirectResponse{
		DirectResponse: drAction,
	}

	return nil
}

func (p *directResponsePluginGwPass) ApplyForRouteBackend(
	policy ir.PolicyIR,
	pCtx *ir.RouteBackendContext,
) error {
	return ir.ErrNotAttachable
}
