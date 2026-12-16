package irtranslator

import (
	"errors"
	"testing"

	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	envoy_type_matcher_v3 "github.com/envoyproxy/go-control-plane/envoy/type/matcher/v3"
	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestRouteTableRewrite(t *testing.T) {
	regexRewrite := func(pattern, substitution string) *envoyroutev3.RouteAction {
		return &envoyroutev3.RouteAction{
			RegexRewrite: &envoy_type_matcher_v3.RegexMatchAndSubstitute{
				Pattern:      &envoy_type_matcher_v3.RegexMatcher{Regex: pattern},
				Substitution: substitution,
			},
		}
	}

	tests := []struct {
		name   string
		action *envoyroutev3.RouteAction
		want   *ir.RouteTableRewrite
	}{
		{
			name:   "no rewrite",
			action: &envoyroutev3.RouteAction{},
			want:   nil,
		},
		{
			name:   "prefix rewrite",
			action: &envoyroutev3.RouteAction{PrefixRewrite: "/v1"},
			want:   &ir.RouteTableRewrite{PathType: ir.RouteTableRewriteReplacePrefixMatch, PathValue: "/v1"},
		},
		{
			name:   "full path replace",
			action: regexRewrite(".*", "/new"),
			want:   &ir.RouteTableRewrite{PathType: ir.RouteTableRewriteReplaceFullPath, PathValue: "/new"},
		},
		{
			name:   "prefix replaced with root",
			action: regexRewrite(`^/api\/*`, "/"),
			want:   &ir.RouteTableRewrite{PathType: ir.RouteTableRewriteReplacePrefixMatch, PathValue: "/"},
		},
		{
			name:   "other regex",
			action: regexRewrite("^/a/(.*)", `/b/\1`),
			want: &ir.RouteTableRewrite{
				PathType:          ir.RouteTableRewriteRegexReplace,
				RegexPattern:      "^/a/(.*)",
				RegexSubstitution: `/b/\1`,
			},
		},
		{
			name: "host rewrite only",
			action: &envoyroutev3.RouteAction{
				HostRewriteSpecifier: &envoyroutev3.RouteAction_HostRewriteLiteral{HostRewriteLiteral: "internal.example.com"},
			},
			want: &ir.RouteTableRewrite{Hostname: "internal.example.com"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, routeTableRewrite(tt.action))
		})
	}
}

func TestRouteTableMatchAction(t *testing.T) {
	// One virtual host that is sent to the proxy with four routes.
	forward := &envoyroutev3.Route{Name: "forward", Action: &envoyroutev3.Route_Route{Route: &envoyroutev3.RouteAction{}}}
	redirect := &envoyroutev3.Route{Name: "redirect", Action: &envoyroutev3.Route_Redirect{Redirect: &envoyroutev3.RedirectAction{}}}
	direct := &envoyroutev3.Route{Name: "direct", Action: &envoyroutev3.Route_DirectResponse{DirectResponse: &envoyroutev3.DirectResponseAction{Status: 200}}}
	replaced := &envoyroutev3.Route{Name: "replaced", Action: &envoyroutev3.Route_DirectResponse{DirectResponse: &envoyroutev3.DirectResponseAction{Status: 500}}}
	final := newFinalRoutes(&envoyroutev3.VirtualHost{Routes: []*envoyroutev3.Route{forward, redirect, direct, replaced}})

	// The recorder saw one route replaced and one route removed by validation.
	removed := &envoyroutev3.Route{Name: "removed"}
	recorder := &routeConfigRecorder{outcomes: map[*envoyroutev3.Route]routeOutcome{
		replaced: {replaced: true, message: "invalid filter"},
		removed:  {message: "rejected by validation"},
	}}
	server := ir.RouteTableServer{Name: "server"}

	// One route is shadowed by rule 2, match 1 of default/earlier.
	shadowing := &recordedRoute{
		in: ir.HttpRouteRuleMatchIR{
			Parent: &ir.HttpRouteIR{ObjectSource: ir.ObjectSource{
				Group:     "gateway.networking.k8s.io",
				Kind:      "HTTPRoute",
				Namespace: "default",
				Name:      "earlier",
			}},
			SpecRuleIndex:  2,
			SpecMatchIndex: 1,
		},
		out: forward,
	}
	shadowedBy := &ir.RouteTableMatchRef{
		Route:      ir.RouteTableObjectRef{Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Namespace: "default", Name: "earlier"},
		RuleIndex:  2,
		MatchIndex: 1,
	}

	tests := []struct {
		name           string
		route          *recordedRoute
		server         ir.RouteTableServer
		wantAction     string
		wantMessage    string
		wantOrder      *int
		wantShadowedBy *ir.RouteTableMatchRef
	}{
		{name: "forward", route: &recordedRoute{out: forward}, server: server, wantAction: ir.RouteTableActionForward, wantOrder: new(0)},
		{name: "redirect", route: &recordedRoute{out: redirect}, server: server, wantAction: ir.RouteTableActionRedirect, wantOrder: new(1)},
		{
			name:       "direct response",
			route:      &recordedRoute{out: direct},
			server:     server,
			wantAction: ir.RouteTableActionDirectResponse,
			wantOrder:  new(2),
		},
		{
			name:        "replaced route",
			route:       &recordedRoute{out: replaced},
			server:      server,
			wantAction:  ir.RouteTableActionReplaced,
			wantMessage: "invalid filter",
			wantOrder:   new(3),
		},
		{
			name:           "shadowed route",
			route:          &recordedRoute{out: redirect, shadowedBy: shadowing},
			server:         server,
			wantAction:     ir.RouteTableActionShadowed,
			wantMessage:    ir.RouteTableShadowedMessage,
			wantOrder:      new(1),
			wantShadowedBy: shadowedBy,
		},
		{
			name:           "shadowed route that was replaced",
			route:          &recordedRoute{out: replaced, shadowedBy: shadowing},
			server:         server,
			wantAction:     ir.RouteTableActionShadowed,
			wantMessage:    ir.RouteTableShadowedMessage,
			wantOrder:      new(3),
			wantShadowedBy: shadowedBy,
		},
		{
			name:        "dropped during translation",
			route:       &recordedRoute{message: "no backends"},
			server:      server,
			wantAction:  ir.RouteTableActionDropped,
			wantMessage: "no backends",
		},
		{
			name:        "removed by validation",
			route:       &recordedRoute{out: removed},
			server:      server,
			wantAction:  ir.RouteTableActionDropped,
			wantMessage: "rejected by validation",
		},
		{
			name:        "replaced server",
			route:       &recordedRoute{out: forward},
			server:      ir.RouteTableServer{Name: "server", Replaced: true, Message: "invalid virtual host"},
			wantAction:  ir.RouteTableActionReplaced,
			wantMessage: "invalid virtual host",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The order is set for the routes of a server that was not replaced.
			if !tt.server.Replaced {
				setRouteOrder([]*recordedRoute{tt.route}, final)
			}

			got := recorder.match(tt.route, tt.server, final)

			assert.Equal(t, tt.wantAction, got.Action)
			assert.Equal(t, tt.wantMessage, got.Message)
			assert.Equal(t, []ir.RouteTableMatchServer{{Name: "server", Order: tt.wantOrder}}, got.Servers)
			assert.Equal(t, tt.wantShadowedBy, got.ShadowedBy)
			assert.Nil(t, got.Rewrite)
		})
	}
}

func TestAppendRouteTablePolicies(t *testing.T) {
	// Three policies of one kind, highest priority first, and one inline filter.
	gk := schema.GroupKind{Group: "gateway.kgateway.dev", Kind: "TrafficPolicy"}
	att := func(name string, errs ...error) ir.PolicyAtt {
		return ir.PolicyAtt{
			GroupKind: gk,
			PolicyRef: &ir.AttachedPolicyRef{Group: gk.Group, Kind: gk.Kind, Namespace: "default", Name: name},
			Errors:    errs,
		}
	}
	winner, overridden, broken := att("winner"), att("overridden"), att("broken", errors.New("invalid"))
	ref := func(name string) ir.RouteTableObjectRef {
		return ir.RouteTableObjectRef{Group: gk.Group, Kind: gk.Kind, Namespace: "default", Name: name}
	}

	t.Run("merged kind lists contributors and errored policies", func(t *testing.T) {
		origins := ir.MergeOrigins{
			"timeouts": sets.New(winner.PolicyRef.ID()),
			"cors":     sets.New(winner.PolicyRef.ID()),
		}

		got := appendRouteTablePolicies(nil, []ir.PolicyAtt{winner, overridden, broken}, origins)

		assert.Equal(t, []ir.RouteTablePolicy{
			{Ref: ref("winner"), Fields: []string{"cors", "timeouts"}},
			{Ref: ref("broken"), Error: "invalid"},
		}, got)
	})

	t.Run("kind without merge origins lists every policy once", func(t *testing.T) {
		inline := ir.PolicyAtt{GroupKind: ir.VirtualBuiltInGK}

		got := appendRouteTablePolicies(nil, []ir.PolicyAtt{inline, inline, overridden}, nil)

		assert.Equal(t, []ir.RouteTablePolicy{
			{Ref: ir.RouteTableObjectRef{Group: ir.VirtualBuiltInGK.Group, Kind: ir.VirtualBuiltInGK.Kind}},
			{Ref: ref("overridden")},
		}, got)
	})
}
