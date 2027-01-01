package trafficpolicy

import (
	"slices"
	"testing"

	asyncfilesv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/common/async_files/v3"
	envoymatchingv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/common/matching/v3"
	bufferv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/buffer/v3"
	corsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/cors/v3"
	decompressorv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/decompressor/v3"
	envoy_ext_authz_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	filesystembufferv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/file_system_buffer/v3"
	envoy_wellknown "github.com/envoyproxy/go-control-plane/pkg/wellknown"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/filters"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestBufferIREquals(t *testing.T) {
	tests := []struct {
		name string
		a, b *kgateway.Buffer
		want bool
	}{
		{
			name: "both nil are equal",
			want: true,
		},
		{
			// The unset side reaches Equals as a nil *bufferIR inside the
			// PolicySubIR interface, which is not a nil interface.
			name: "set and unset are not equal",
			a: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("1Ki")),
			},
			want: false,
		},
		{
			name: "unset and set are not equal",
			b: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("1Ki")),
			},
			want: false,
		},
		{
			name: "non-nil and not equal",
			a: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("1Ki")),
			},
			b: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("2Ki")),
			},
			want: false,
		},
		{
			name: "non-nil and equal",
			a: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("1Ki")),
			},
			b: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("1Ki")),
			},
			want: true,
		},
		{
			name: "same size, different filter stage",
			a: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("1Ki")),
			},
			b: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("1Ki")),
				FilterStage: &kgateway.FilterStageSpec{
					Stage:     kgateway.FilterStageAuthN,
					Predicate: kgateway.FilterStagePredicateBefore,
				},
			},
			want: false,
		},
		{
			name: "same size, same filter stage",
			a: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("1Ki")),
				FilterStage: &kgateway.FilterStageSpec{
					Stage:     kgateway.FilterStageAuthN,
					Predicate: kgateway.FilterStagePredicateBefore,
				},
			},
			b: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("1Ki")),
				FilterStage: &kgateway.FilterStageSpec{
					Stage:     kgateway.FilterStageAuthN,
					Predicate: kgateway.FilterStagePredicateBefore,
				},
			},
			want: true,
		},
		{
			name: "same size, memory and disk storage",
			a: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("8Mi")),
			},
			b: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("8Mi")),
				Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{}},
			},
			want: false,
		},
		{
			name: "disk storage, different path",
			a: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("8Mi")),
				Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{Path: new("/a")}},
			},
			b: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("8Mi")),
				Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{Path: new("/b")}},
			},
			want: false,
		},
		{
			name: "disk storage, different memory buffer size",
			a: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("8Mi")),
				Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{MemoryBufferSize: new(resource.MustParse("1Mi"))}},
			},
			b: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("8Mi")),
				Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{MemoryBufferSize: new(resource.MustParse("2Mi"))}},
			},
			want: false,
		},
		{
			name: "disk storage, different size",
			a: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("8Mi")),
				Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{}},
			},
			b: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("16Mi")),
				Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{}},
			},
			want: false,
		},
		{
			name: "disk storage, equal",
			a: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("8Mi")),
				Storage: &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{
					Path:             new("/var/run/kgateway-buffer"),
					MemoryBufferSize: new(resource.MustParse("2Mi")),
				}},
			},
			b: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("8Mi")),
				Storage: &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{
					Path:             new("/var/run/kgateway-buffer"),
					MemoryBufferSize: new(resource.MustParse("2Mi")),
				}},
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := assert.New(t)

			aOut := &trafficPolicySpecIr{}
			constructBuffer(kgateway.TrafficPolicySpec{
				Buffer: tt.a,
			}, aOut)

			bOut := &trafficPolicySpecIr{}
			constructBuffer(kgateway.TrafficPolicySpec{
				Buffer: tt.b,
			}, bOut)

			a.Equal(tt.want, aOut.buffer.Equals(bOut.buffer))
		})
	}
}

func TestBufferFilterRunsImmediatelyBeforeRustformation(t *testing.T) {
	const filterChainName = "test-filter-chain"

	plugin := &trafficPolicyPluginGwPass{
		setTransformationInChain: map[string]bool{
			filterChainName: true,
		},
		bufferInChain: map[string]*bufferChainEntry{
			filterChainName: {
				buffer: &bufferv3.Buffer{
					MaxRequestBytes: &wrapperspb.UInt32Value{Value: 1024},
				},
				stage: &defaultBufferFilterStage,
			},
		},
	}

	httpFilters, err := plugin.HttpFilters(
		ir.HttpFiltersContext{},
		ir.FilterChainCommon{FilterChainName: filterChainName},
	)
	require.NoError(t, err)
	require.Len(t, httpFilters, 2)

	sortedFilters := filters.StagedHttpFilterList(httpFilters)
	sortedFilters.Sort()

	assert.Equal(t, bufferFilterName, sortedFilters[0].Filter.GetName())
	assert.Equal(t, filters.RelativeToStage(filters.AcceptedStage, -2), sortedFilters[0].Stage)
	assert.Equal(t, rustformationFilterNamePrefix, sortedFilters[1].Filter.GetName())
	assert.Equal(t, filters.BeforeStage(filters.AcceptedStage), sortedFilters[1].Stage)
}

func TestConstructBufferFilterStage(t *testing.T) {
	tests := []struct {
		name string
		spec *kgateway.FilterStageSpec
		want filters.FilterStage[filters.WellKnownFilterStage]
	}{
		{
			name: "unset keeps the default placement, behind authn/authz/ratelimit",
			want: defaultBufferFilterStage,
		},
		{
			name: "before authn, so the limit enforces ahead of ext_authz",
			spec: &kgateway.FilterStageSpec{
				Stage:     kgateway.FilterStageAuthN,
				Predicate: kgateway.FilterStagePredicateBefore,
			},
			want: filters.BeforeStage(filters.AuthNStage),
		},
		{
			name: "earliest position the API can express",
			spec: &kgateway.FilterStageSpec{
				Stage:     kgateway.FilterStageFault,
				Predicate: kgateway.FilterStagePredicateBefore,
			},
			want: filters.BeforeStage(filters.FaultStage),
		},
		{
			name: "predicate defaults to during",
			spec: &kgateway.FilterStageSpec{
				Stage: kgateway.FilterStageAuthZ,
			},
			want: filters.DuringStage(filters.AuthZStage),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := &trafficPolicySpecIr{}
			constructBuffer(kgateway.TrafficPolicySpec{
				Buffer: &kgateway.Buffer{
					MaxRequestSize: new(resource.MustParse("1Ki")),
					FilterStage:    tt.spec,
				},
			}, out)

			require.NotNil(t, out.buffer)
			require.NotNil(t, out.buffer.filterStage)
			assert.Equal(t, tt.want, *out.buffer.filterStage)
		})
	}
}

// A configured stage moves the chain's buffer filter ahead of ext_authz, which is what makes
// maxRequestSize enforce for a route whose body ext_authz would otherwise read first.
func TestBufferFilterStageMovesBufferAheadOfExtAuth(t *testing.T) {
	const filterChainName = "test-filter-chain"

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

	pCtx := &ir.TypedFilterConfigMap{}
	plugin.handleBuffer(filterChainName, pCtx, &bufferIR{
		perRoute:    &bufferv3.BufferPerRoute{},
		filterStage: new(filters.BeforeStage(filters.AuthNStage)),
	})

	httpFilters, err := plugin.HttpFilters(
		ir.HttpFiltersContext{},
		ir.FilterChainCommon{FilterChainName: filterChainName},
	)
	require.NoError(t, err)

	sortedFilters := filters.StagedHttpFilterList(httpFilters)
	sortedFilters.Sort()
	names := filterNames(sortedFilters)

	bufferIdx := slices.Index(names, bufferFilterName)
	extAuthIdx := slices.Index(names, extAuthFilterName("test-extension"))
	require.NotEqual(t, -1, bufferIdx, "buffer missing from %v", names)
	require.NotEqual(t, -1, extAuthIdx, "ext_authz missing from %v", names)
	assert.Less(t, bufferIdx, extAuthIdx, "buffer must sort ahead of ext_authz, got %v", names)
}

// A filter chain carries a single buffer filter, since Envoy resolves the per-route override by
// filter name. When policies on the chain disagree, the earliest requested stage wins, whichever
// order they are visited in.
func TestBufferChainStageTakesTheEarliestRequested(t *testing.T) {
	const filterChainName = "test-filter-chain"

	early := &bufferIR{perRoute: &bufferv3.BufferPerRoute{}, filterStage: new(filters.BeforeStage(filters.AuthNStage))}
	late := &bufferIR{perRoute: &bufferv3.BufferPerRoute{}, filterStage: &defaultBufferFilterStage}

	for _, tc := range []struct {
		name  string
		order []*bufferIR
	}{
		{name: "early first", order: []*bufferIR{early, late}},
		{name: "late first", order: []*bufferIR{late, early}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plugin := &trafficPolicyPluginGwPass{}
			for _, b := range tc.order {
				plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, b)
			}
			require.NotNil(t, plugin.bufferInChain[filterChainName])
			assert.Equal(t, filters.BeforeStage(filters.AuthNStage), plugin.bufferInChain[filterChainName].filterStage())
		})
	}
}

// A policy that only turns buffering off for its route says nothing about where the chain's buffer
// filter belongs. Letting it vote the default into the earliest-wins fold would mean that disabling
// buffering on one route moves the buffer filter for every other route on the listener - and, since
// the default sorts ahead of anything staged at Route, moves it ahead of transformations for a
// route that deliberately asked to buffer after them.
func TestDisableOnlyPolicyDoesNotClaimAStage(t *testing.T) {
	const filterChainName = "test-filter-chain"

	buffersLate := &trafficPolicySpecIr{}
	constructBuffer(kgateway.TrafficPolicySpec{Buffer: &kgateway.Buffer{
		MaxRequestSize: new(resource.MustParse("1Ki")),
		FilterStage: &kgateway.FilterStageSpec{
			Stage:     kgateway.FilterStageRoute,
			Predicate: kgateway.FilterStagePredicateBefore,
		},
	}}, buffersLate)

	disabled := &trafficPolicySpecIr{}
	constructBuffer(kgateway.TrafficPolicySpec{Buffer: &kgateway.Buffer{
		Disable: &shared.PolicyDisable{},
	}}, disabled)

	require.Nil(t, disabled.buffer.filterStage, "a disable-only policy must not carry a placement")

	t.Run("disable does not move a stage another policy claimed", func(t *testing.T) {
		plugin := &trafficPolicyPluginGwPass{}
		plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, buffersLate.buffer)
		plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, disabled.buffer)

		assert.Equal(t, filters.BeforeStage(filters.RouteStage),
			plugin.bufferInChain[filterChainName].filterStage())
	})

	t.Run("disable seen first does not consume the claim", func(t *testing.T) {
		plugin := &trafficPolicyPluginGwPass{}
		plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, disabled.buffer)
		plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, buffersLate.buffer)

		assert.Equal(t, filters.BeforeStage(filters.RouteStage),
			plugin.bufferInChain[filterChainName].filterStage())
	})

	t.Run("a chain with only disables still installs the filter at the default", func(t *testing.T) {
		plugin := &trafficPolicyPluginGwPass{}
		plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, disabled.buffer)

		entry := plugin.bufferInChain[filterChainName]
		require.NotNil(t, entry, "the chain still needs a filter for the per-route override to land on")
		assert.Nil(t, entry.stage)
		assert.Equal(t, defaultBufferFilterStage, entry.filterStage())
	})
}

// Buffering the encoded bytes would measure the request against its compressed size, so the
// decompressors have to stay ahead of the buffer filter wherever the buffer filter is staged.
//
// wantStage pins where they land, not just that the order comes out right: AfterStage(CorsStage)
// already precedes every stage FilterStageSpec can name except Fault, so most placements leave the
// decompressors alone and only a buffer filter staged at Fault moves them.
func TestDecompressorsStayAheadOfBuffer(t *testing.T) {
	const filterChainName = "test-filter-chain"

	defaultStage := filters.AfterStage(filters.WellKnownFilterStage(filters.CorsStage))

	tests := []struct {
		name        string
		bufferStage *filters.FilterStage[filters.WellKnownFilterStage]
		wantStage   filters.FilterStage[filters.WellKnownFilterStage]
	}{
		{
			name:      "no buffer policy on the chain",
			wantStage: defaultStage,
		},
		{
			name:        "default buffer stage leaves the decompressors alone",
			bufferStage: &defaultBufferFilterStage,
			wantStage:   defaultStage,
		},
		{
			name:        "buffer before authn still leaves the decompressors alone",
			bufferStage: new(filters.BeforeStage(filters.AuthNStage)),
			wantStage:   defaultStage,
		},
		{
			name:        "buffer at the head of the chain pulls them along",
			bufferStage: new(filters.BeforeStage(filters.FaultStage)),
			wantStage:   filters.RelativeToStage(filters.FaultStage, headOfStageWeight),
		},
		{
			name:        "buffer after fault pulls them to the head of that stage",
			bufferStage: new(filters.AfterStage(filters.FaultStage)),
			wantStage:   filters.RelativeToStage(filters.FaultStage, headOfStageWeight),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := &trafficPolicyPluginGwPass{
				decompressorInChain: map[string][]decompressorEntry{
					filterChainName: {{
						filterName:   decompressorFilterNameFor(kgateway.CompressionGzip),
						decompressor: &decompressorv3.Decompressor{},
					}},
				},
			}
			if tt.bufferStage != nil {
				plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, &bufferIR{
					perRoute:    &bufferv3.BufferPerRoute{},
					filterStage: tt.bufferStage,
				})
			}

			assert.Equal(t, tt.wantStage, decompressorStage(plugin, filterChainName))

			httpFilters, err := plugin.HttpFilters(
				ir.HttpFiltersContext{},
				ir.FilterChainCommon{FilterChainName: filterChainName},
			)
			require.NoError(t, err)

			sortedFilters := filters.StagedHttpFilterList(httpFilters)
			sortedFilters.Sort()
			names := filterNames(sortedFilters)

			decompressorIdx := slices.Index(names, decompressorFilterNameFor(kgateway.CompressionGzip))
			require.NotEqual(t, -1, decompressorIdx, "decompressor missing from %v", names)
			if tt.bufferStage == nil {
				return
			}
			bufferIdx := slices.Index(names, bufferFilterName)
			require.NotEqual(t, -1, bufferIdx, "buffer missing from %v", names)
			assert.Less(t, decompressorIdx, bufferIdx, "decompressor must sort ahead of buffer, got %v", names)
		})
	}
}

// The decompressors must beat a body-reading filter sharing their well-known stage on stage alone.
// CompareStagedFilters falls back to the filter name for equal stages, and the names happen to sort
// the right way today, so assert on the stage rather than on the resulting order.
func TestDecompressorsOutrankBodyReadersAtTheSameStage(t *testing.T) {
	const filterChainName = "test-filter-chain"

	plugin := &trafficPolicyPluginGwPass{
		decompressorInChain: map[string][]decompressorEntry{
			filterChainName: {{
				filterName:   decompressorFilterNameFor(kgateway.CompressionGzip),
				decompressor: &decompressorv3.Decompressor{},
			}},
		},
		// the latest placement at Fault a GatewayExtension can ask for
		extProcPerProvider: ProviderNeededMap{
			Providers: map[string][]Provider{
				filterChainName: {{
					Name: "ext-proc",
					Extension: &TrafficPolicyGatewayExtensionIR{
						Name:    "ext-proc",
						ExtProc: &envoymatchingv3.ExtensionWithMatcher{},
					},
					FilterStage: filters.AfterStage(filters.FaultStage),
				}},
			},
		},
	}
	// staged behind that ext_proc, which is the placement that pulls the decompressors to Fault
	plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, &bufferIR{
		perRoute:    &bufferv3.BufferPerRoute{},
		filterStage: new(filters.AfterStage(filters.FaultStage)),
	})

	httpFilters, err := plugin.HttpFilters(
		ir.HttpFiltersContext{},
		ir.FilterChainCommon{FilterChainName: filterChainName},
	)
	require.NoError(t, err)

	sortedFilters := filters.StagedHttpFilterList(httpFilters)
	sortedFilters.Sort()

	byName := make(map[string]filters.FilterStage[filters.WellKnownFilterStage], len(sortedFilters))
	for _, f := range sortedFilters {
		byName[f.Filter.GetName()] = f.Stage
	}

	decompressor := byName[decompressorFilterNameFor(kgateway.CompressionGzip)]
	for _, name := range []string{bufferFilterName, extProcFilterName("ext-proc")} {
		stage, ok := byName[name]
		require.True(t, ok, "%s missing from %v", name, filterNames(sortedFilters))
		assert.Less(t, filters.FilterStageComparison(decompressor, stage), 0,
			"decompressor stage %v must sort ahead of %s at %v on stage alone", decompressor, name, stage)
	}
}

func TestConstructDiskBuffer(t *testing.T) {
	const mi = 1024 * 1024

	fullyBuffer := &filesystembufferv3.BufferBehavior{
		Behavior: &filesystembufferv3.BufferBehavior_FullyBuffer_{FullyBuffer: &filesystembufferv3.BufferBehavior_FullyBuffer{}},
	}
	bypass := &filesystembufferv3.BufferBehavior{
		Behavior: &filesystembufferv3.BufferBehavior_Bypass_{Bypass: &filesystembufferv3.BufferBehavior_Bypass{}},
	}
	managerConfig := &asyncfilesv3.AsyncFileManagerConfig{
		Id: fileSystemBufferManagerID,
		ManagerType: &asyncfilesv3.AsyncFileManagerConfig_ThreadPool_{
			ThreadPool: &asyncfilesv3.AsyncFileManagerConfig_ThreadPool{ThreadCount: 1},
		},
	}

	tests := []struct {
		name string
		disk *kgateway.BufferDiskStorage
		want *filesystembufferv3.FileSystemBufferFilterConfig
	}{
		{
			name: "defaults keep 1Mi in memory and spill the rest to the default path",
			disk: &kgateway.BufferDiskStorage{},
			want: &filesystembufferv3.FileSystemBufferFilterConfig{
				ManagerConfig: managerConfig,
				Request: &filesystembufferv3.StreamConfig{
					Behavior:                fullyBuffer,
					MemoryBufferBytesLimit:  wrapperspb.UInt64(1 * mi),
					StorageBufferBytesLimit: wrapperspb.UInt64(7 * mi),
				},
				Response: &filesystembufferv3.StreamConfig{Behavior: bypass},
			},
		},
		{
			name: "explicit path and memory buffer size",
			disk: &kgateway.BufferDiskStorage{
				Path:             new("/var/run/kgateway-buffer"),
				MemoryBufferSize: new(resource.MustParse("2Mi")),
			},
			want: &filesystembufferv3.FileSystemBufferFilterConfig{
				ManagerConfig:     managerConfig,
				StorageBufferPath: wrapperspb.String("/var/run/kgateway-buffer"),
				Request: &filesystembufferv3.StreamConfig{
					Behavior:                fullyBuffer,
					MemoryBufferBytesLimit:  wrapperspb.UInt64(2 * mi),
					StorageBufferBytesLimit: wrapperspb.UInt64(6 * mi),
				},
				Response: &filesystembufferv3.StreamConfig{Behavior: bypass},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := &trafficPolicySpecIr{}
			constructBuffer(kgateway.TrafficPolicySpec{
				Buffer: &kgateway.Buffer{
					MaxRequestSize: new(resource.MustParse("8Mi")),
					Storage:        &kgateway.BufferStorage{Disk: tt.disk},
				},
			}, out)

			require.NotNil(t, out.buffer)
			assert.Nil(t, out.buffer.perRoute, "a disk policy must not also configure the memory buffer filter")
			assert.True(t, proto.Equal(tt.want, out.buffer.diskConfig), "got %v", out.buffer.diskConfig)
			require.NotNil(t, out.buffer.filterStage)
			assert.Equal(t, defaultBufferFilterStage, *out.buffer.filterStage)
			require.NoError(t, out.buffer.Validate())
		})
	}
}

// Envoy only answers an oversized request with 413 when the request direction always fully
// buffers; with its default, stream_when_possible, an oversized request can reach the upstream.
func TestConstructDiskBufferAlwaysFullyBuffersRequests(t *testing.T) {
	out := &trafficPolicySpecIr{}
	constructBuffer(kgateway.TrafficPolicySpec{
		Buffer: &kgateway.Buffer{
			MaxRequestSize: new(resource.MustParse("1Gi")),
			Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{}},
		},
	}, out)

	require.NotNil(t, out.buffer)
	require.NotNil(t, out.buffer.diskConfig)
	assert.NotNil(t, out.buffer.diskConfig.GetRequest().GetBehavior().GetFullyBuffer(),
		"request behavior must be fully_buffer, got %v", out.buffer.diskConfig.GetRequest().GetBehavior())
	assert.NotNil(t, out.buffer.diskConfig.GetResponse().GetBehavior().GetBypass(),
		"response behavior must be bypass, got %v", out.buffer.diskConfig.GetResponse().GetBehavior())
	assert.Equal(t, uint64(1<<30),
		out.buffer.diskConfig.GetRequest().GetMemoryBufferBytesLimit().GetValue()+
			out.buffer.diskConfig.GetRequest().GetStorageBufferBytesLimit().GetValue(),
		"memory and storage limits must add up to maxRequestSize")
}

func TestBufferIRValidateDisk(t *testing.T) {
	tests := []struct {
		name    string
		buffer  *kgateway.Buffer
		wantErr string
	}{
		{
			name: "valid",
			buffer: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("2Mi")),
				Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{}},
			},
		},
		{
			// The storage limit is maxRequestSize - memoryBufferSize; it must not wrap around to a
			// near-unlimited value when the default memory buffer exceeds maxRequestSize.
			name: "default memory buffer size larger than maxRequestSize",
			buffer: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("512Ki")),
				Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{}},
			},
			wantErr: "buffer.storage.disk.memoryBufferSize (default 1Mi) must be less than buffer.maxRequestSize",
		},
		{
			name: "memory buffer size equal to maxRequestSize",
			buffer: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("4Mi")),
				Storage: &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{
					MemoryBufferSize: new(resource.MustParse("4Mi")),
				}},
			},
			wantErr: "buffer.storage.disk.memoryBufferSize (default 1Mi) must be less than buffer.maxRequestSize",
		},
		{
			name: "empty path",
			buffer: &kgateway.Buffer{
				MaxRequestSize: new(resource.MustParse("4Mi")),
				Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{Path: new("")}},
			},
			wantErr: "buffer.storage.disk.path must not be empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := &trafficPolicySpecIr{}
			constructBuffer(kgateway.TrafficPolicySpec{Buffer: tt.buffer}, out)
			require.NotNil(t, out.buffer)
			require.NotNil(t, out.buffer.diskConfig)

			err := out.buffer.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.wantErr)
		})
	}
}

// maxRequestSize - memoryBufferSize must not wrap around to a near-unlimited storage limit when
// the memory buffer is not smaller than maxRequestSize.
func TestConstructDiskBufferDoesNotUnderflow(t *testing.T) {
	out := &trafficPolicySpecIr{}
	constructBuffer(kgateway.TrafficPolicySpec{Buffer: &kgateway.Buffer{
		MaxRequestSize: new(resource.MustParse("512Ki")),
		Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{}},
	}}, out)

	require.NotNil(t, out.buffer)
	assert.Zero(t, out.buffer.diskConfig.GetRequest().GetStorageBufferBytesLimit().GetValue())
	require.Error(t, out.buffer.Validate())
}

func TestDiskBufferInstallsFileSystemBufferFilter(t *testing.T) {
	const filterChainName = "test-filter-chain"

	out := &trafficPolicySpecIr{}
	constructBuffer(kgateway.TrafficPolicySpec{
		Buffer: &kgateway.Buffer{
			MaxRequestSize: new(resource.MustParse("8Mi")),
			Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{Path: new("/var/run/kgateway-buffer")}},
		},
	}, out)

	plugin := &trafficPolicyPluginGwPass{}
	pCtx := &ir.TypedFilterConfigMap{}
	plugin.handleBuffer(filterChainName, pCtx, out.buffer)

	assert.Nil(t, pCtx.GetTypedConfig(bufferFilterName), "a disk policy must not configure the memory buffer filter")
	assert.True(t, proto.Equal(out.buffer.diskConfig, pCtx.GetTypedConfig(fileSystemBufferFilterName)),
		"route config must be the policy's disk config")
	assert.Nil(t, plugin.bufferInChain[filterChainName])

	httpFilters, err := plugin.HttpFilters(
		ir.HttpFiltersContext{},
		ir.FilterChainCommon{FilterChainName: filterChainName},
	)
	require.NoError(t, err)
	require.Len(t, httpFilters, 1)

	filter := httpFilters[0]
	assert.Equal(t, fileSystemBufferFilterName, filter.Filter.GetName())
	assert.True(t, filter.Filter.GetDisabled(), "the chain filter must be disabled and enabled per route")
	assert.Equal(t, defaultBufferFilterStage, filter.Stage)

	chainConfig := &filesystembufferv3.FileSystemBufferFilterConfig{}
	require.NoError(t, filter.Filter.GetTypedConfig().UnmarshalTo(chainConfig))
	assert.True(t, proto.Equal(newFileSystemBufferBaseConfig(), chainConfig), "got %v", chainConfig)
	assert.NotNil(t, chainConfig.GetResponse().GetBehavior().GetBypass())
}

func TestDiskBufferChainStageTakesTheEarliestRequested(t *testing.T) {
	const filterChainName = "test-filter-chain"

	early := &bufferIR{
		diskConfig:  &filesystembufferv3.FileSystemBufferFilterConfig{},
		filterStage: new(filters.BeforeStage(filters.FaultStage)),
	}
	late := &bufferIR{
		diskConfig:  &filesystembufferv3.FileSystemBufferFilterConfig{},
		filterStage: &defaultBufferFilterStage,
	}

	for _, tc := range []struct {
		name  string
		order []*bufferIR
	}{
		{name: "early first", order: []*bufferIR{early, late}},
		{name: "late first", order: []*bufferIR{late, early}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plugin := &trafficPolicyPluginGwPass{
				decompressorInChain: map[string][]decompressorEntry{
					filterChainName: {{
						filterName:   decompressorFilterNameFor(kgateway.CompressionGzip),
						decompressor: &decompressorv3.Decompressor{},
					}},
				},
			}
			for _, b := range tc.order {
				plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, b)
			}
			require.NotNil(t, plugin.diskBufferInChain[filterChainName])
			assert.Equal(t, filters.BeforeStage(filters.FaultStage), plugin.diskBufferInChain[filterChainName].stage)
			// The decompressors follow the disk buffer filter just as they follow the memory one.
			assert.Equal(t, filters.RelativeToStage(filters.FaultStage, headOfStageWeight),
				decompressorStage(plugin, filterChainName))
		})
	}
}

// v1 does not support memory and disk buffer policies on the same filter chain. The combination
// is reported as an error, but the chain keeps both buffer filters and every other filter, so a
// misconfiguration neither drops size limits nor unrelated filters such as authentication.
func TestMixedBufferStorageOnOneChainIsRejected(t *testing.T) {
	const filterChainName = "test-filter-chain"

	memory := &trafficPolicySpecIr{}
	constructBuffer(kgateway.TrafficPolicySpec{Buffer: &kgateway.Buffer{
		MaxRequestSize: new(resource.MustParse("1Ki")),
	}}, memory)
	disabled := &trafficPolicySpecIr{}
	constructBuffer(kgateway.TrafficPolicySpec{Buffer: &kgateway.Buffer{
		Disable: &shared.PolicyDisable{},
	}}, disabled)
	disk := &trafficPolicySpecIr{}
	constructBuffer(kgateway.TrafficPolicySpec{Buffer: &kgateway.Buffer{
		MaxRequestSize: new(resource.MustParse("8Mi")),
		Storage:        &kgateway.BufferStorage{Disk: &kgateway.BufferDiskStorage{}},
	}}, disk)

	for _, tc := range []struct {
		name  string
		order []*bufferIR
	}{
		{name: "memory then disk", order: []*bufferIR{memory.buffer, disk.buffer}},
		{name: "disk then memory", order: []*bufferIR{disk.buffer, memory.buffer}},
		{name: "disable on a disk chain", order: []*bufferIR{disk.buffer, disabled.buffer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plugin := &trafficPolicyPluginGwPass{
				corsInChain: map[string]*corsv3.Cors{filterChainName: {}},
			}
			for _, b := range tc.order {
				plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, b)
			}

			httpFilters, err := plugin.HttpFilters(
				ir.HttpFiltersContext{},
				ir.FilterChainCommon{FilterChainName: filterChainName},
			)
			require.ErrorIs(t, err, errMixedBufferStorage)

			names := filterNames(httpFilters)
			assert.ElementsMatch(t, []string{bufferFilterName, fileSystemBufferFilterName, envoy_wellknown.CORS}, names)
		})
	}

	t.Run("disk only is accepted", func(t *testing.T) {
		plugin := &trafficPolicyPluginGwPass{}
		plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, disk.buffer)
		plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, disk.buffer)

		_, err := plugin.HttpFilters(ir.HttpFiltersContext{}, ir.FilterChainCommon{FilterChainName: filterChainName})
		require.NoError(t, err)
	})

	t.Run("chains are checked independently", func(t *testing.T) {
		plugin := &trafficPolicyPluginGwPass{}
		plugin.handleBuffer(filterChainName, &ir.TypedFilterConfigMap{}, memory.buffer)
		plugin.handleBuffer("other-filter-chain", &ir.TypedFilterConfigMap{}, disk.buffer)

		_, err := plugin.HttpFilters(ir.HttpFiltersContext{}, ir.FilterChainCommon{FilterChainName: filterChainName})
		require.NoError(t, err)
		_, err = plugin.HttpFilters(ir.HttpFiltersContext{}, ir.FilterChainCommon{FilterChainName: "other-filter-chain"})
		require.NoError(t, err)
	})
}

func filterNames(staged filters.StagedHttpFilterList) []string {
	names := make([]string, 0, len(staged))
	for _, f := range staged {
		names = append(names, f.Filter.GetName())
	}
	return names
}
