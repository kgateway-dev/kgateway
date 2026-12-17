package filters_test

import (
	"testing"

	envoylistenerv3 "github.com/envoyproxy/go-control-plane/envoy/config/listener/v3"
	envoyhttp "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/filters"
)

func mustAny(t *testing.T, msg proto.Message) *anypb.Any {
	t.Helper()
	a, err := anypb.New(msg)
	if err != nil {
		t.Fatalf("anypb.New() unexpected error: %v", err)
	}
	return a
}

func TestFilterStageComparison(t *testing.T) {
	tests := []struct {
		name string
		a    filters.HTTPFilterStage
		b    filters.HTTPFilterStage
		want int
	}{
		{
			name: "earlier well-known stage comes first",
			a:    filters.DuringStage(filters.CorsStage),
			b:    filters.DuringStage(filters.AuthNStage),
			want: -1,
		},
		{
			name: "later well-known stage comes after",
			a:    filters.DuringStage(filters.RouteStage),
			b:    filters.DuringStage(filters.RateLimitStage),
			want: 1,
		},
		{
			name: "before stage precedes during stage for same well-known stage",
			a:    filters.BeforeStage(filters.AuthZStage),
			b:    filters.DuringStage(filters.AuthZStage),
			want: -1,
		},
		{
			name: "after stage follows during stage for same well-known stage",
			a:    filters.AfterStage(filters.AuthZStage),
			b:    filters.DuringStage(filters.AuthZStage),
			want: 1,
		},
		{
			name: "custom relative weights order ascending within same stage",
			a:    filters.RelativeToStage(filters.WafStage, -5),
			b:    filters.RelativeToStage(filters.WafStage, 2),
			want: -1,
		},
		{
			name: "identical stage and weight return zero",
			a:    filters.DuringStage(filters.AcceptedStage),
			b:    filters.RelativeToStage(filters.AcceptedStage, 0),
			want: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := filters.FilterStageComparison(tt.a, tt.b); got != tt.want {
				t.Errorf("FilterStageComparison(%+v, %+v) = %d, want %d", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

func TestCompareStagedFiltersAndSort(t *testing.T) {
	strA := mustAny(t, wrapperspb.String("alpha"))
	strB := mustAny(t, wrapperspb.String("bravo"))
	boolVal := mustAny(t, wrapperspb.Bool(true))

	t.Run("CompareStagedFilters tie-breaking rules", func(t *testing.T) {
		tests := []struct {
			name string
			a    filters.StagedHttpFilter
			b    filters.StagedHttpFilter
			want int
		}{
			{
				name: "orders by stage before weight or name",
				a: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "z-filter", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: strA}},
					Stage:  filters.DuringStage(filters.FaultStage),
					Weight: 1,
				},
				b: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "a-filter", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: strA}},
					Stage:  filters.DuringStage(filters.RouteStage),
					Weight: 100,
				},
				want: -1,
			},
			{
				name: "same stage and same type URL orders higher weight first",
				a: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "z-filter", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: strA}},
					Stage:  filters.DuringStage(filters.AuthNStage),
					Weight: 10,
				},
				b: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "a-filter", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: strB}},
					Stage:  filters.DuringStage(filters.AuthNStage),
					Weight: 5,
				},
				want: -1,
			},
			{
				name: "different type URL ignores weight and orders by name ascending",
				a: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "alpha-filter", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: strA}},
					Stage:  filters.DuringStage(filters.AuthNStage),
					Weight: 1,
				},
				b: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "beta-filter", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: boolVal}},
					Stage:  filters.DuringStage(filters.AuthNStage),
					Weight: 99,
				},
				want: -1,
			},
			{
				name: "equal stage weight and name orders by type URL ascending",
				a: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "same-name", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: boolVal}},
					Stage:  filters.DuringStage(filters.CorsStage),
					Weight: 0,
				},
				b: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "same-name", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: strA}},
					Stage:  filters.DuringStage(filters.CorsStage),
					Weight: 0,
				},
				want: -1,
			},
			{
				name: "equal stage weight name and type URL orders by config value bytes",
				a: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "same-name", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: strA}},
					Stage:  filters.DuringStage(filters.CorsStage),
					Weight: 0,
				},
				b: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "same-name", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: strB}},
					Stage:  filters.DuringStage(filters.CorsStage),
					Weight: 0,
				},
				want: -1,
			},
			{
				name: "completely equal filters return zero",
				a: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "same-name", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: strA}},
					Stage:  filters.DuringStage(filters.CorsStage),
					Weight: 0,
				},
				b: filters.StagedHttpFilter{
					Filter: &envoyhttp.HttpFilter{Name: "same-name", ConfigType: &envoyhttp.HttpFilter_TypedConfig{TypedConfig: strA}},
					Stage:  filters.DuringStage(filters.CorsStage),
					Weight: 0,
				},
				want: 0,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				if got := filters.CompareStagedFilters(tt.a, tt.b); got != tt.want {
					t.Errorf("CompareStagedFilters() = %d, want %d", got, tt.want)
				}
			})
		}
	})

	t.Run("Sort orders list across stages and weights", func(t *testing.T) {
		list := filters.StagedHttpFilterList{
			filters.MustNewStagedFilter("router", wrapperspb.String("router"), filters.DuringStage(filters.RouteStage)),
			filters.MustNewStagedFilterWithWeight("rate-limit-low", wrapperspb.String("rl-low"), filters.DuringStage(filters.RateLimitStage), 1),
			filters.MustNewStagedFilterWithWeight("rate-limit-high", wrapperspb.String("rl-high"), filters.DuringStage(filters.RateLimitStage), 10),
			filters.MustNewStagedFilter("pre-auth", wrapperspb.String("pre"), filters.BeforeStage(filters.AuthNStage)),
			filters.MustNewStagedFilter("auth", wrapperspb.String("auth"), filters.DuringStage(filters.AuthNStage)),
		}

		list.Sort()

		wantOrder := []string{
			"pre-auth",
			"auth",
			"rate-limit-high",
			"rate-limit-low",
			"router",
		}
		if len(list) != len(wantOrder) {
			t.Fatalf("sorted list length = %d, want %d", len(list), len(wantOrder))
		}
		for i, wantName := range wantOrder {
			if gotName := list[i].Filter.GetName(); gotName != wantName {
				t.Errorf("list[%d].Filter.GetName() = %q, want %q", i, gotName, wantName)
			}
		}
	})

	t.Run("Network filter list sorts by stage", func(t *testing.T) {
		netFilters := filters.StagedNetworkFilterList{
			{
				Filter: &envoylistenerv3.Filter{Name: "second"},
				Stage:  filters.AfterStage(filters.AcceptedStage),
			},
			{
				Filter: &envoylistenerv3.Filter{Name: "first"},
				Stage:  filters.BeforeStage(filters.AcceptedStage),
			},
		}

		netFilters.Sort()

		if netFilters[0].Filter.GetName() != "first" || netFilters[1].Filter.GetName() != "second" {
			t.Errorf("unexpected network filter order: [%s, %s]", netFilters[0].Filter.GetName(), netFilters[1].Filter.GetName())
		}
	})
}

func TestNewStagedFilterHelpers(t *testing.T) {
	cfg, err := structpb.NewStruct(map[string]any{"key": "value"})
	if err != nil {
		t.Fatalf("structpb.NewStruct() unexpected error: %v", err)
	}

	tests := []struct {
		name       string
		filterName string
		config     proto.Message
		stage      filters.HTTPFilterStage
		wantErr    bool
	}{
		{
			name:       "valid config creates typed staged filter",
			filterName: "envoy.filters.http.custom",
			config:     cfg,
			stage:      filters.DuringStage(filters.WafStage),
			wantErr:    false,
		},
		{
			name:       "nil config returns error",
			filterName: "envoy.filters.http.missing",
			config:     nil,
			stage:      filters.DuringStage(filters.WafStage),
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := filters.NewStagedFilter(tt.filterName, tt.config, tt.stage)
			if (err != nil) != tt.wantErr {
				t.Fatalf("NewStagedFilter() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got.Filter.GetName() != tt.filterName {
				t.Errorf("Filter.GetName() = %q, want %q", got.Filter.GetName(), tt.filterName)
			}
			if !tt.wantErr && got.Filter.GetTypedConfig() == nil {
				t.Errorf("expected non-nil TypedConfig for valid proto message")
			}
		})
	}

	t.Run("StagedFilterListContainsName finds existing filter only", func(t *testing.T) {
		list := filters.StagedHttpFilterList{
			filters.MustNewStagedFilter("envoy.filters.http.cors", cfg, filters.DuringStage(filters.CorsStage)),
		}
		if !filters.StagedFilterListContainsName(list, "envoy.filters.http.cors") {
			t.Errorf("expected StagedFilterListContainsName to return true for present filter")
		}
		if filters.StagedFilterListContainsName(list, "envoy.filters.http.absent") {
			t.Errorf("expected StagedFilterListContainsName to return false for absent filter")
		}
	})
}

func TestNewStagedUpstreamFilterHelpers(t *testing.T) {
	cfg := wrapperspb.String("upstream-config")

	tests := []struct {
		name       string
		filterName string
		config     proto.Message
		stage      filters.UpstreamHTTPFilterStage
		wantErr    bool
	}{
		{
			name:       "valid config creates staged upstream filter",
			filterName: "envoy.filters.http.transformation",
			config:     cfg,
			stage:      filters.DuringStage(filters.TransformationStage),
			wantErr:    false,
		},
		{
			name:       "nil config returns error",
			filterName: "envoy.filters.http.nil",
			config:     nil,
			stage:      filters.DuringStage(filters.TransformationStage),
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := filters.NewStagedUpstreamFilter(tt.filterName, tt.config, tt.stage)
			if (err != nil) != tt.wantErr {
				t.Fatalf("NewStagedUpstreamFilter() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got.Filter.GetName() != tt.filterName {
				t.Errorf("Filter.GetName() = %q, want %q", got.Filter.GetName(), tt.filterName)
			}
			if !tt.wantErr && got.Filter.GetTypedConfig() == nil {
				t.Errorf("expected non-nil TypedConfig for valid upstream filter config")
			}
		})
	}

	t.Run("MustNewStagedUpstreamFilterWithWeight and ContainsName", func(t *testing.T) {
		f := filters.MustNewStagedUpstreamFilterWithWeight("upstream-weighted", cfg, filters.AfterStage(filters.TransformationStage), 42)
		if f.Weight != 42 {
			t.Errorf("Weight = %d, want 42", f.Weight)
		}
		list := filters.StagedUpstreamHttpFilterList{f}
		if !filters.StagedUpstreamFilterListContainsName(list, "upstream-weighted") {
			t.Errorf("expected StagedUpstreamFilterListContainsName to return true")
		}
		if filters.StagedUpstreamFilterListContainsName(list, "other") {
			t.Errorf("expected StagedUpstreamFilterListContainsName to return false")
		}
	})
}

func TestConvertFilterStage(t *testing.T) {
	tests := []struct {
		name string
		spec *filters.FilterStageSpec
		want *filters.HTTPFilterStage
	}{
		{
			name: "nil spec returns nil",
			spec: nil,
			want: nil,
		},
		{
			name: "zero-value spec defaults to During FaultStage",
			spec: &filters.FilterStageSpec{},
			want: new(filters.DuringStage(filters.FaultStage)),
		},
		{
			name: "Before CorsStage",
			spec: &filters.FilterStageSpec{Stage: filters.FilterStage_CorsStage, Predicate: filters.FilterStage_Before},
			want: new(filters.BeforeStage(filters.CorsStage)),
		},
		{
			name: "After WafStage",
			spec: &filters.FilterStageSpec{Stage: filters.FilterStage_WafStage, Predicate: filters.FilterStage_After},
			want: new(filters.AfterStage(filters.WafStage)),
		},
		{
			name: "During AuthNStage",
			spec: &filters.FilterStageSpec{Stage: filters.FilterStage_AuthNStage, Predicate: filters.FilterStage_During},
			want: new(filters.DuringStage(filters.AuthNStage)),
		},
		{
			name: "Before AuthZStage",
			spec: &filters.FilterStageSpec{Stage: filters.FilterStage_AuthZStage, Predicate: filters.FilterStage_Before},
			want: new(filters.BeforeStage(filters.AuthZStage)),
		},
		{
			name: "After RateLimitStage",
			spec: &filters.FilterStageSpec{Stage: filters.FilterStage_RateLimitStage, Predicate: filters.FilterStage_After},
			want: new(filters.AfterStage(filters.RateLimitStage)),
		},
		{
			name: "During AcceptedStage",
			spec: &filters.FilterStageSpec{Stage: filters.FilterStage_AcceptedStage, Predicate: filters.FilterStage_During},
			want: new(filters.DuringStage(filters.AcceptedStage)),
		},
		{
			name: "Before OutAuthStage",
			spec: &filters.FilterStageSpec{Stage: filters.FilterStage_OutAuthStage, Predicate: filters.FilterStage_Before},
			want: new(filters.BeforeStage(filters.OutAuthStage)),
		},
		{
			name: "After RouteStage",
			spec: &filters.FilterStageSpec{Stage: filters.FilterStage_RouteStage, Predicate: filters.FilterStage_After},
			want: new(filters.AfterStage(filters.RouteStage)),
		},
		{
			name: "unknown stage and predicate fall back to During FaultStage",
			spec: &filters.FilterStageSpec{Stage: filters.FilterStage_Stage(999), Predicate: filters.FilterStage_Predicate(999)},
			want: new(filters.DuringStage(filters.FaultStage)),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filters.ConvertFilterStage(tt.spec)
			if tt.want == nil {
				if got != nil {
					t.Fatalf("ConvertFilterStage(nil) = %+v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("ConvertFilterStage(%+v) = nil, want %+v", tt.spec, *tt.want)
			}
			if *got != *tt.want {
				t.Errorf("ConvertFilterStage(%+v) = %+v, want %+v", tt.spec, *got, *tt.want)
			}
		})
	}
}
