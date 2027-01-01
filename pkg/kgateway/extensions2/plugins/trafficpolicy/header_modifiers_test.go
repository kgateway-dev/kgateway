package trafficpolicy

import (
	"slices"
	"testing"

	mutation_rulesv3 "github.com/envoyproxy/go-control-plane/envoy/config/common/mutation_rules/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoy_ext_authz_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	header_mutationv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/header_mutation/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/filters"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// Helper to create a simple header mutations filter for testing.
func testHeaderMutation(isAppend bool) *header_mutationv3.HeaderMutationPerRoute {
	appendAction := envoycorev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD
	if isAppend {
		appendAction = envoycorev3.HeaderValueOption_APPEND_IF_EXISTS_OR_ADD
	}

	return &header_mutationv3.HeaderMutationPerRoute{
		Mutations: &header_mutationv3.Mutations{
			RequestMutations: []*mutation_rulesv3.HeaderMutation{{
				Action: &mutation_rulesv3.HeaderMutation_Append{
					Append: &envoycorev3.HeaderValueOption{
						Header: &envoycorev3.HeaderValue{
							Key:   "x-test-request",
							Value: "test-request",
						},
						AppendAction: appendAction,
					},
				},
			}},
			ResponseMutations: []*mutation_rulesv3.HeaderMutation{{
				Action: &mutation_rulesv3.HeaderMutation_Append{
					Append: &envoycorev3.HeaderValueOption{
						Header: &envoycorev3.HeaderValue{
							Key:   "x-test-response",
							Value: "test-response",
						},
						AppendAction: appendAction,
					},
				},
			}},
		},
	}
}

func TestHeaderModifiersIREquals(t *testing.T) {
	tests := []struct {
		name             string
		headerModifiers1 *headerModifiersIR
		headerModifiers2 *headerModifiersIR
		expected         bool
	}{
		{
			name:             "both nil are equal",
			headerModifiers1: nil,
			headerModifiers2: nil,
			expected:         true,
		},
		{
			name:             "nil vs non-nil are not equal",
			headerModifiers1: nil,
			headerModifiers2: &headerModifiersIR{policy: testHeaderMutation(false)},
			expected:         false,
		},
		{
			name:             "non-nil vs nil are not equal",
			headerModifiers1: &headerModifiersIR{policy: testHeaderMutation(false)},
			headerModifiers2: nil,
			expected:         false,
		},
		{
			name:             "identical instance is equal",
			headerModifiers1: &headerModifiersIR{policy: testHeaderMutation(false)},
			headerModifiers2: &headerModifiersIR{policy: testHeaderMutation(false)},
			expected:         true,
		},
		{
			name:             "different append settings are not equal",
			headerModifiers1: &headerModifiersIR{policy: testHeaderMutation(true)},
			headerModifiers2: &headerModifiersIR{policy: testHeaderMutation(false)},
			expected:         false,
		},
		{
			name:             "nil HeaderModifiers fields are equal",
			headerModifiers1: &headerModifiersIR{policy: nil},
			headerModifiers2: &headerModifiersIR{policy: nil},
			expected:         true,
		},
		{
			name:             "nil vs non-nil HeaderModifiers fields are not equal",
			headerModifiers1: &headerModifiersIR{policy: nil},
			headerModifiers2: &headerModifiersIR{policy: testHeaderMutation(false)},
			expected:         false,
		},
		{
			name:             "different filter stages are not equal",
			headerModifiers1: &headerModifiersIR{policy: testHeaderMutation(false), filterStage: defaultHeaderModifiersFilterStage},
			headerModifiers2: &headerModifiersIR{policy: testHeaderMutation(false), filterStage: filters.BeforeStage(filters.AuthNStage)},
			expected:         false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tt.headerModifiers1.Equals(tt.headerModifiers2)
			assert.Equal(t, tt.expected, result)

			reverseResult := tt.headerModifiers2.Equals(tt.headerModifiers1)
			assert.Equal(t, result, reverseResult, "Equals should be symmetric")
		})
	}
}

func TestHeaderModifiersIRValidate(t *testing.T) {
	tests := []struct {
		name            string
		headerModifiers *headerModifiersIR
		wantErr         bool
	}{
		{
			name:            "nil headerModifiers is valid",
			headerModifiers: nil,
			wantErr:         false,
		},
		{
			name:            "headerModifiers with nil config is valid",
			headerModifiers: &headerModifiersIR{policy: nil},
			wantErr:         false,
		},
		{
			name: "valid headerModifiers config passes validation",
			headerModifiers: &headerModifiersIR{
				policy: testHeaderMutation(false),
			},
			wantErr: false,
		},
		{
			name: "invalid headerModifiers config fails validation",
			headerModifiers: &headerModifiersIR{
				policy: &header_mutationv3.HeaderMutationPerRoute{
					Mutations: &header_mutationv3.Mutations{
						RequestMutations: []*mutation_rulesv3.HeaderMutation{{
							Action: &mutation_rulesv3.HeaderMutation_Append{
								Append: &envoycorev3.HeaderValueOption{},
							},
						}},
						ResponseMutations: []*mutation_rulesv3.HeaderMutation{},
					},
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.headerModifiers.Validate()
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestConstructHeaderModifiersFilterStage(t *testing.T) {
	tests := []struct {
		name string
		spec *kgateway.FilterStageSpec
		want filters.FilterStage[filters.WellKnownFilterStage]
	}{
		{
			name: "unset keeps the Route stage",
			want: filters.DuringStage(filters.RouteStage),
		},
		{
			name: "before AuthN",
			spec: &kgateway.FilterStageSpec{
				Stage:     kgateway.FilterStageAuthN,
				Predicate: kgateway.FilterStagePredicateBefore,
			},
			want: filters.BeforeStage(filters.AuthNStage),
		},
		{
			name: "during AuthZ",
			spec: &kgateway.FilterStageSpec{
				Stage:     kgateway.FilterStageAuthZ,
				Predicate: kgateway.FilterStagePredicateDuring,
			},
			want: filters.DuringStage(filters.AuthZStage),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := &trafficPolicySpecIr{}
			err := constructHeaderModifiers(nil, &kgateway.TrafficPolicy{
				Spec: kgateway.TrafficPolicySpec{
					HeaderModifiers: &kgateway.HeaderModifiers{
						Request:     &shared.HTTPHeaderFilter{Remove: []string{"x-remove"}},
						FilterStage: tt.spec,
					},
				},
			}, krtcollections.From{}, nil, out)
			require.NoError(t, err)
			require.NotNil(t, out.headerModifiers)
			assert.Equal(t, tt.want, out.headerModifiers.filterStage)
		})
	}
}

// A filter chain carries a single header mutation filter, since Envoy resolves the per-route config
// by filter name. When policies on the chain disagree, the earliest requested stage wins, whichever
// order they are visited in.
func TestHeaderMutationChainStageTakesTheEarliestRequested(t *testing.T) {
	const filterChainName = "test-filter-chain"

	early := &headerModifiersIR{policy: testHeaderMutation(false), filterStage: filters.BeforeStage(filters.AuthNStage)}
	late := &headerModifiersIR{policy: testHeaderMutation(false), filterStage: defaultHeaderModifiersFilterStage}

	for _, tc := range []struct {
		name  string
		order []*headerModifiersIR
	}{
		{name: "early first", order: []*headerModifiersIR{early, late}},
		{name: "late first", order: []*headerModifiersIR{late, early}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plugin := &trafficPolicyPluginGwPass{}
			for _, hm := range tc.order {
				plugin.handleHeaderModifiers(filterChainName, &ir.TypedFilterConfigMap{}, hm)
			}
			require.NotNil(t, plugin.headerMutationInChain[filterChainName])
			assert.Equal(t, filters.BeforeStage(filters.AuthNStage), plugin.headerMutationInChain[filterChainName].stage)
		})
	}
}

// The chain's header mutation filter sorts after ext_authz by default and ahead of it when a
// policy places it before AuthN, which is what lets an auth filter see the modified headers.
func TestHeaderModifiersFilterStageOrdering(t *testing.T) {
	const filterChainName = "test-filter-chain"

	for _, tc := range []struct {
		name           string
		stage          filters.FilterStage[filters.WellKnownFilterStage]
		beforeExtAuthz bool
	}{
		{name: "default stage runs after ext_authz", stage: defaultHeaderModifiersFilterStage, beforeExtAuthz: false},
		{name: "before AuthN runs ahead of ext_authz", stage: filters.BeforeStage(filters.AuthNStage), beforeExtAuthz: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plugin := &trafficPolicyPluginGwPass{
				extAuthPerProvider: ProviderNeededMap{
					Providers: map[string][]Provider{
						filterChainName: {{
							Name: "test-extension",
							Extension: &TrafficPolicyGatewayExtensionIR{
								Name:    "test-extension",
								ExtAuth: &envoy_ext_authz_v3.ExtAuthz{},
							},
						}},
					},
				},
			}
			plugin.handleHeaderModifiers(filterChainName, &ir.TypedFilterConfigMap{}, &headerModifiersIR{
				policy:      testHeaderMutation(false),
				filterStage: tc.stage,
			})

			httpFilters, err := plugin.HttpFilters(
				ir.HttpFiltersContext{},
				ir.FilterChainCommon{FilterChainName: filterChainName},
			)
			require.NoError(t, err)

			sorted := filters.StagedHttpFilterList(httpFilters)
			sorted.Sort()
			names := filterNames(sorted)

			hmIdx := slices.Index(names, headerMutationFilterName)
			extAuthIdx := slices.Index(names, extAuthFilterName("test-extension"))
			require.NotEqual(t, -1, hmIdx, "header mutation missing from %v", names)
			require.NotEqual(t, -1, extAuthIdx, "ext_authz missing from %v", names)
			assert.Equal(t, tc.beforeExtAuthz, hmIdx < extAuthIdx, "unexpected order %v", names)
		})
	}
}
