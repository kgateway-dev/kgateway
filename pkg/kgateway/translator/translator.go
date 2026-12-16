package translator

import (
	"context"
	"log/slog"

	envoyendpointv3 "github.com/envoyproxy/go-control-plane/envoy/config/endpoint/v3"
	"istio.io/istio/pkg/kube/krt"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/cache"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/endpoints"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query"
	gwtranslator "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/gateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/irtranslator"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/listener"
	"github.com/kgateway-dev/kgateway/v2/pkg/logging"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
)

var logger = logging.New("translator")

// Combines all the translators needed for xDS translation.
type CombinedTranslator struct {
	extensions sdk.Plugin
	commonCols *collections.CommonCollections
	validator  validator.Validator

	waitForSync []cache.InformerSynced

	gwtranslator      sdk.KGwTranslator
	irtranslator      *irtranslator.Translator
	backendTranslator *irtranslator.BackendTranslator
	endpointPlugins   []irtranslator.EndpointPlugin

	// recordAllRoutes records every HTTPRoute in the route table, whatever the
	// RouteTableMode setting says.
	recordAllRoutes bool

	logger *slog.Logger
}

// ResolvedEndpoints is the UCC-resolved endpoint state produced by ResolveEndpoints:
// the plugin-augmented inputs plus the hashes that identify when the resulting CLA
// varies per client. BuildClusterLoadAssignment turns it into a ClusterLoadAssignment.
type ResolvedEndpoints struct {
	Inputs            endpoints.EndpointsInputs
	AdditionalHash    uint64
	LoadBalancingHash uint64
}

func NewCombinedTranslator(
	ctx context.Context,
	extensions sdk.Plugin,
	commonCols *collections.CommonCollections,
	validator validator.Validator,
) *CombinedTranslator {
	return &CombinedTranslator{
		commonCols:      commonCols,
		extensions:      extensions,
		endpointPlugins: irtranslator.OrderedEndpointPlugins(extensions.ContributesPolicies),
		logger:          logger,
		validator:       validator,
		waitForSync:     []cache.InformerSynced{extensions.HasSynced},
	}
}

// RecordAllRoutes makes TranslateGateway return a route table that covers every
// HTTPRoute. It must be called before Init.
func (s *CombinedTranslator) RecordAllRoutes() {
	s.recordAllRoutes = true
}

func (s *CombinedTranslator) Init(ctx context.Context) {
	queries := query.NewData(s.commonCols)

	routeTableMode := s.commonCols.Settings.RouteTableMode
	if s.recordAllRoutes {
		routeTableMode = apisettings.RouteTableAll
	}

	listenerTranslatorConfig := gwtranslator.TranslatorConfig{
		ListenerTranslatorConfig: listener.ListenerTranslatorConfig{
			ListenerBindIpv6:                     s.commonCols.Settings.ListenerBindIpv6,
			EnableExperimentalGatewayAPIFeatures: s.commonCols.Settings.EnableExperimentalGatewayAPIFeatures,
		},
	}

	s.gwtranslator = gwtranslator.NewTranslator(queries, listenerTranslatorConfig)
	s.irtranslator = &irtranslator.Translator{
		ContributedPolicies:       s.extensions.ContributesPolicies,
		ValidationLevel:           s.commonCols.Settings.ValidationMode,
		Validator:                 s.validator,
		EnableRouteSourceMetadata: s.commonCols.Settings.EnableRouteSourceMetadata,
		RouteTableMode:            routeTableMode,
	}
	s.backendTranslator = &irtranslator.BackendTranslator{
		ContributedBackends: make(map[schema.GroupKind]ir.BackendInit),
		ContributedPolicies: s.extensions.ContributesPolicies,
		EndpointPlugins:     s.endpointPlugins,
		CommonCols:          s.commonCols,
		Validator:           s.validator,
		Mode:                s.commonCols.Settings.ValidationMode,
		// Cache cluster verdicts before building bootstraps in every ValidatorMode.
		// See Settings.ValidatorMode.
		ValidationMemo: validator.NewMemo(s.commonCols.Settings.ValidatorCacheSize),
	}
	for k, up := range s.extensions.ContributesBackends {
		s.backendTranslator.ContributedBackends[k] = up.BackendInit
	}

	s.waitForSync = append(s.waitForSync,
		s.commonCols.HasSynced,
		s.extensions.HasSynced,
	)
}

func (s *CombinedTranslator) HasSynced() bool {
	for _, sync := range s.waitForSync {
		if !sync() {
			return false
		}
	}
	return true
}

// buildProxy performs translation of a kube Gateway -> GatewayIR
func (s *CombinedTranslator) buildProxy(kctx krt.HandlerContext, ctx context.Context, gw ir.Gateway, r reporter.Reporter) *ir.GatewayIR {
	var gatewayTranslator sdk.KGwTranslator = s.gwtranslator
	if s.extensions.ContributesGwTranslator != nil {
		maybeGatewayTranslator := s.extensions.ContributesGwTranslator(gw.Obj)
		if maybeGatewayTranslator != nil {
			gatewayTranslator = maybeGatewayTranslator
		}
	}
	proxy := gatewayTranslator.Translate(kctx, ctx, &gw, r)
	if proxy == nil {
		return nil
	}

	logger.Debug("translated proxy", "namespace", gw.Namespace, "name", gw.Name)

	return proxy
}

func (s *CombinedTranslator) GetBackendTranslator() *irtranslator.BackendTranslator {
	return s.backendTranslator
}

// ctx needed for logging; remove once we refactor logging.
func (s *CombinedTranslator) TranslateGateway(kctx krt.HandlerContext, ctx context.Context, gw ir.Gateway) (*irtranslator.TranslationResult, reports.ReportMap) {
	rm := reports.NewReportMap()
	r := reports.NewReporter(&rm)
	logger.Debug("translating Gateway", "resource_ref", gw.ResourceName(), "resource_version", gw.Obj.GetResourceVersion())

	gwir := s.buildProxy(kctx, ctx, gw, r)
	if gwir == nil {
		return nil, reports.ReportMap{}
	}

	// we are recomputing xds snapshots as proxies have changed, signal that we need to sync xds with these new snapshots
	xdsSnap := s.irtranslator.Translate(ctx, *gwir, r)

	return &xdsSnap, rm
}

// ResolveEndpoints runs the endpoint plugins for a (ucc, backend) pair and captures
// the inputs plus the hashes that determine whether the resulting CLA is UCC-specific.
// It does NOT build the CLA — that is BuildClusterLoadAssignment. Callers can use
// the hashes to bucket built CLAs for collision-safe content interning.
func (s *CombinedTranslator) ResolveEndpoints(kctx krt.HandlerContext, ucc ir.UniquelyConnectedClient, ep ir.EndpointsForBackend) ResolvedEndpoints {
	epInputs, hash := irtranslator.ResolveEndpointInputs(kctx, context.TODO(), ucc, endpoints.EndpointsInputs{
		EndpointsForBackend: ep,
	}, s.endpointPlugins)
	return ResolvedEndpoints{
		Inputs:            epInputs,
		AdditionalHash:    hash,
		LoadBalancingHash: endpoints.LoadBalancingContextHash(ucc, epInputs),
	}
}

// BuildClusterLoadAssignment turns resolved endpoint state into a ClusterLoadAssignment.
// It is pure given (ucc, resolved); NewPerClientEnvoyEndpoints uses the resolved hashes
// to bucket results, then verifies protobuf equality before interning them.
func (s *CombinedTranslator) BuildClusterLoadAssignment(ucc ir.UniquelyConnectedClient, resolved ResolvedEndpoints) *envoyendpointv3.ClusterLoadAssignment {
	return endpoints.PrioritizeEndpoints(s.logger, ucc, resolved.Inputs)
}
