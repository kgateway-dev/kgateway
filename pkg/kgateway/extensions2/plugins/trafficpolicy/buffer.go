package trafficpolicy

import (
	"errors"
	"math"

	asyncfilesv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/common/async_files/v3"
	bufferv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/buffer/v3"
	filesystembufferv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/file_system_buffer/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/filters"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/cmputils"
)

const (
	bufferFilterName           = "envoy.filters.http.buffer"
	fileSystemBufferFilterName = "envoy.filters.http.file_system_buffer"

	// fileSystemBufferManagerID names the async file manager shared by every disk-backed buffer
	// filter. Envoy keys async file managers by id, so all routes share one manager.
	fileSystemBufferManagerID = "kgateway-buffer"
	// defaultDiskMemoryBufferBytes matches Envoy's own default for memory_buffer_bytes_limit and
	// the documented default of Buffer.Storage.Disk.MemoryBufferSize.
	defaultDiskMemoryBufferBytes = 1024 * 1024
)

// errMixedBufferStorage is returned when a filter chain carries both memory and disk buffer
// policies. Supporting both filters on one chain would also require keeping request decompressors
// ahead of whichever buffer filter runs first, so it is rejected instead.
var errMixedBufferStorage = errors.New("buffer.storage.disk cannot be combined with memory buffer policies " +
	"(buffer without storage, or buffer.disable) on the same listener; set storage.disk on every buffer " +
	"policy for the listener or use separate listeners")

// defaultBufferFilterStage places the buffer filter immediately ahead of the transformation
// filter, which puts it behind authentication, authorization and rate limiting: a request those
// filters reject is rejected before its body is buffered.
var defaultBufferFilterStage = filters.RelativeToStage(filters.AcceptedStage, -2)

type bufferIR struct {
	// perRoute is the memory buffer filter's route override. It is nil when the policy uses disk
	// storage, in which case diskConfig is set instead.
	perRoute *bufferv3.BufferPerRoute
	// diskConfig is the file_system_buffer filter's route config, set only when the policy sets
	// storage.disk. Exactly one of perRoute and diskConfig is non-nil.
	diskConfig *filesystembufferv3.FileSystemBufferFilterConfig
	// filterStage is where this policy asks the chain's buffer filter to be placed. It is a
	// chain-level property rather than a per-route one, see bufferChainEntry.
	//
	// nil means the policy expresses no placement, which is the case for a policy that only
	// disables buffering: it must keep its per-route override but abstain from chain stage
	// selection, or turning buffering off on one route would move the buffer filter for the
	// routes that do buffer.
	filterStage *filters.FilterStage[filters.WellKnownFilterStage]
}

var _ PolicySubIR = &bufferIR{}

func (b *bufferIR) Equals(other PolicySubIR) bool {
	otherBuffer, ok := other.(*bufferIR)
	if !ok {
		return false
	}
	if b == nil || otherBuffer == nil {
		return b == nil && otherBuffer == nil
	}
	if !cmputils.PointerValsEqual(b.filterStage, otherBuffer.filterStage) {
		return false
	}
	return proto.Equal(b.perRoute, otherBuffer.perRoute) &&
		proto.Equal(b.diskConfig, otherBuffer.diskConfig)
}

// Validate performs validation on the buffer component. The memory buffer override is a single
// uint32 field and needs none; the disk config is checked against the proto constraints and the
// size split constructBuffer derived from maxRequestSize and memoryBufferSize.
func (b *bufferIR) Validate() error {
	if b == nil || b.diskConfig == nil {
		return nil
	}
	if err := b.diskConfig.ValidateAll(); err != nil {
		return err
	}
	if path := b.diskConfig.GetStorageBufferPath(); path != nil && path.GetValue() == "" {
		return errors.New("buffer.storage.disk.path must not be empty")
	}
	if b.diskConfig.GetRequest().GetStorageBufferBytesLimit().GetValue() == 0 {
		return errors.New("buffer.storage.disk.memoryBufferSize (default 1Mi) must be less than buffer.maxRequestSize")
	}
	return nil
}

// constructBuffer constructs the buffer policy IR from the policy specification.
func constructBuffer(spec kgateway.TrafficPolicySpec, out *trafficPolicySpecIr) {
	if spec.Buffer == nil {
		return
	}

	perRoute := &bufferv3.BufferPerRoute{}
	// nil unless this policy actually buffers something; see bufferIR.filterStage.
	var filterStage *filters.FilterStage[filters.WellKnownFilterStage]

	if spec.Buffer.Disable != nil {
		// Disable the filter
		perRoute.Override = &bufferv3.BufferPerRoute_Disabled{
			Disabled: true,
		}
	} else {
		// Validate buffer size is within uint32 range
		bufferSize := spec.Buffer.MaxRequestSize.Value()
		if bufferSize < 0 || bufferSize > math.MaxUint32 {
			// Log error and use max uint32 value as fallback
			bufferSize = math.MaxUint32
		}
		// A policy that buffers always expresses a placement, falling back to the documented
		// default when it does not name one. CEL rejects filterStage alongside disable, so the
		// spec field is only ever read on this branch.
		filterStage = new(convertFilterStageSpec(spec.Buffer.FilterStage, defaultBufferFilterStage))
		if spec.Buffer.Storage != nil && spec.Buffer.Storage.Disk != nil {
			out.buffer = &bufferIR{
				diskConfig:  constructDiskBuffer(uint64(bufferSize), spec.Buffer.Storage.Disk), //nolint:gosec // G115: validated non-negative above
				filterStage: filterStage,
			}
			return
		}
		perRoute.Override = &bufferv3.BufferPerRoute_Buffer{
			Buffer: &bufferv3.Buffer{
				MaxRequestBytes: &wrapperspb.UInt32Value{Value: uint32(bufferSize)}, //nolint:gosec // G115: validated above
			},
		}
	}
	out.buffer = &bufferIR{
		perRoute:    perRoute,
		filterStage: filterStage,
	}
}

// constructDiskBuffer builds the file_system_buffer route config enforcing maxRequestBytes.
//
// Envoy rejects a request once memory_buffer_bytes_limit + storage_buffer_bytes_limit bytes have
// been buffered, so the limit is split between the two. The request behavior must be fully_buffer:
// Envoy only answers an oversized request with 413 when the filter always fully buffers, and the
// default, stream_when_possible, can forward an oversized request upstream instead. Responses are
// bypassed, because only the request size is limited and an oversized buffered response would
// turn into a 500.
//
// When memoryBufferSize is not less than maxRequestSize the storage limit is left at 0 rather
// than underflowing, and bufferIR.Validate reports the policy as invalid.
func constructDiskBuffer(maxRequestBytes uint64, disk *kgateway.BufferDiskStorage) *filesystembufferv3.FileSystemBufferFilterConfig {
	memoryBytes := uint64(defaultDiskMemoryBufferBytes)
	if disk.MemoryBufferSize != nil {
		memoryBytes = 0
		if v := disk.MemoryBufferSize.Value(); v > 0 {
			memoryBytes = uint64(v)
		}
	}
	var storageBytes uint64
	if memoryBytes < maxRequestBytes {
		storageBytes = maxRequestBytes - memoryBytes
	}

	config := newFileSystemBufferBaseConfig()
	config.Request = &filesystembufferv3.StreamConfig{
		Behavior: &filesystembufferv3.BufferBehavior{
			Behavior: &filesystembufferv3.BufferBehavior_FullyBuffer_{
				FullyBuffer: &filesystembufferv3.BufferBehavior_FullyBuffer{},
			},
		},
		MemoryBufferBytesLimit:  &wrapperspb.UInt64Value{Value: memoryBytes},
		StorageBufferBytesLimit: &wrapperspb.UInt64Value{Value: storageBytes},
	}
	if disk.Path != nil {
		config.StorageBufferPath = &wrapperspb.StringValue{Value: *disk.Path}
	}
	return config
}

// newFileSystemBufferBaseConfig returns the parts of the file_system_buffer config shared by the
// chain-level filter and every route config: the async file manager, which Envoy requires for any
// direction that is not bypassed, and a bypassed response direction.
func newFileSystemBufferBaseConfig() *filesystembufferv3.FileSystemBufferFilterConfig {
	return &filesystembufferv3.FileSystemBufferFilterConfig{
		ManagerConfig: &asyncfilesv3.AsyncFileManagerConfig{
			Id: fileSystemBufferManagerID,
			ManagerType: &asyncfilesv3.AsyncFileManagerConfig_ThreadPool_{
				ThreadPool: &asyncfilesv3.AsyncFileManagerConfig_ThreadPool{ThreadCount: 1},
			},
		},
		Response: &filesystembufferv3.StreamConfig{
			Behavior: &filesystembufferv3.BufferBehavior{
				Behavior: &filesystembufferv3.BufferBehavior_Bypass_{
					Bypass: &filesystembufferv3.BufferBehavior_Bypass{},
				},
			},
		},
	}
}

// bufferChainEntry is the single buffer filter installed in a filter chain.
//
// Envoy resolves typed_per_filter_config by filter name, and that name-based lookup is what makes
// a route-level buffer policy override a Gateway-level one. Naming the filter after its stage
// would break that hierarchy, so a chain gets exactly one buffer filter under the well-known name
// and a single stage. When policies on the same chain disagree, the earliest requested stage wins:
// it is the placement that enforces in the most cases, and picking the extreme rather than the
// first one seen keeps the output independent of the order in which policies are visited.
type bufferChainEntry struct {
	buffer *bufferv3.Buffer
	// stage is nil until a policy that buffers claims one, so that disable-only policies neither
	// pick a placement nor lose the fold to one they never asked for.
	stage *filters.FilterStage[filters.WellKnownFilterStage]
}

// filterStage is where the chain's buffer filter goes: what the policies claimed, or the
// documented default when every policy on the chain only disables buffering.
func (e *bufferChainEntry) filterStage() filters.FilterStage[filters.WellKnownFilterStage] {
	if e.stage == nil {
		return defaultBufferFilterStage
	}
	return *e.stage
}

// diskBufferChainEntry is the single file_system_buffer filter installed in a filter chain whose
// buffer policies use disk storage. It follows the same one-filter-per-chain, earliest-stage-wins
// rules as bufferChainEntry.
type diskBufferChainEntry struct {
	config *filesystembufferv3.FileSystemBufferFilterConfig
	// stage is never nil once an entry exists: only buffering policies produce a disk config.
	stage filters.FilterStage[filters.WellKnownFilterStage]
}

// bufferStageInChain returns the stage of the chain's buffer filter, memory or disk, and whether
// the chain has one. If a misconfigured chain carries both, the earlier stage is returned so that
// request decompression still runs ahead of both.
func bufferStageInChain(p *trafficPolicyPluginGwPass, fcn string) (filters.FilterStage[filters.WellKnownFilterStage], bool) {
	memory, disk := p.bufferInChain[fcn], p.diskBufferInChain[fcn]
	switch {
	case memory != nil && disk != nil:
		if filters.FilterStageComparison(disk.stage, memory.filterStage()) < 0 {
			return disk.stage, true
		}
		return memory.filterStage(), true
	case memory != nil:
		return memory.filterStage(), true
	case disk != nil:
		return disk.stage, true
	}
	return defaultBufferFilterStage, false
}

// mixedBufferStorage reports whether the chain carries both memory and disk buffer policies,
// which is rejected; see errMixedBufferStorage.
func (p *trafficPolicyPluginGwPass) mixedBufferStorage(fcn string) bool {
	return p.bufferInChain[fcn] != nil && p.diskBufferInChain[fcn] != nil
}

func (p *trafficPolicyPluginGwPass) handleDiskBuffer(fcn string, pCtxTypedFilterConfig *ir.TypedFilterConfigMap, buffer *bufferIR) {
	// The route config carries the full request and response settings. Envoy merges route
	// configs over the chain-level one field by field, so it would also work without the
	// manager config, but repeating it keeps each route config self-contained.
	pCtxTypedFilterConfig.AddTypedConfig(fileSystemBufferFilterName, buffer.diskConfig)

	stage := defaultBufferFilterStage
	if buffer.filterStage != nil {
		stage = *buffer.filterStage
	}
	if p.diskBufferInChain == nil {
		p.diskBufferInChain = make(map[string]*diskBufferChainEntry)
	}
	entry, ok := p.diskBufferInChain[fcn]
	if !ok {
		p.diskBufferInChain[fcn] = &diskBufferChainEntry{
			config: newFileSystemBufferBaseConfig(),
			stage:  stage,
		}
		return
	}
	if filters.FilterStageComparison(stage, entry.stage) < 0 {
		entry.stage = stage
	}
}

func (p *trafficPolicyPluginGwPass) handleBuffer(fcn string, pCtxTypedFilterConfig *ir.TypedFilterConfigMap, buffer *bufferIR) {
	if buffer == nil {
		return
	}
	if buffer.diskConfig != nil {
		p.handleDiskBuffer(fcn, pCtxTypedFilterConfig, buffer)
		return
	}

	// Add buffer configuration to the typed_per_filter_config for route-level override
	pCtxTypedFilterConfig.AddTypedConfig(bufferFilterName, buffer.perRoute)

	// Add a filter to the chain. When having a buffer policy for a route we need to also have a
	// globally disabled buffer filter in the chain otherwise it will be ignored.
	if p.bufferInChain == nil {
		p.bufferInChain = make(map[string]*bufferChainEntry)
	}
	entry, ok := p.bufferInChain[fcn]
	if !ok {
		entry = &bufferChainEntry{
			buffer: &bufferv3.Buffer{
				MaxRequestBytes: &wrapperspb.UInt32Value{Value: math.MaxUint32},
			},
		}
		p.bufferInChain[fcn] = entry
	}
	if buffer.filterStage == nil {
		return
	}
	if entry.stage == nil || filters.FilterStageComparison(*buffer.filterStage, *entry.stage) < 0 {
		entry.stage = buffer.filterStage
	}
}

// need to add disabled buffer to the filter chain
// enable on route
