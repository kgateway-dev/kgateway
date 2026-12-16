package controller

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	envoycache "github.com/envoyproxy/go-control-plane/pkg/cache/v3"
	"istio.io/istio/pkg/kube/krt"
	istiolog "istio.io/istio/pkg/log"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	"github.com/kgateway-dev/kgateway/v2/pkg/deployer"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/bootstrap"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/waypoint"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/registry"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/proxy_syncer"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/routetable"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/xds"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections/metrics"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/namespaces"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
)

type SetupOpts struct {
	Cache envoycache.SnapshotCache

	KrtDebugger *krt.DebugHandler

	// static set of global Settings
	GlobalSettings *apisettings.Settings

	// CertWatcher is the shared certificate watcher for xDS TLS
	// Used by the Gateway controller to trigger reconciliation on cert changes
	CertWatcher *certwatcher.CertWatcher

	PprofBindAddress       string
	HealthProbeBindAddress string
	MetricsBindAddress     string
}

var setupLog = ctrl.Log.WithName("setup")

type StartConfig struct {
	Manager                  manager.Manager
	ControllerName           string
	GatewayClassName         string
	AdditionalGatewayClasses map[string]*deployer.GatewayClassInfo
	GatewayClassInfos        map[string]*deployer.GatewayClassInfo

	Dev        bool
	SetupOpts  *SetupOpts
	RestConfig *rest.Config
	// ExtensionsFactory is the factory function which will return an extensions.K8sGatewayExtensions
	// This is responsible for producing the extension points that this controller requires
	ExtraPlugins func(ctx context.Context, commoncol *collections.CommonCollections, mergeSettingsJSON string) []sdk.Plugin
	// HelmValuesGeneratorOverride allows replacing the default helm values generation logic.
	// When set, this generator will be used instead of the built-in GatewayParameters-based generator
	// for all Gateways. This is a 1:1 replacement - you provide one generator that handles everything.
	HelmValuesGeneratorOverride HelmValuesGeneratorOverrideFunc

	Client    apiclient.Client
	Validator validator.Validator

	CommonCollections *collections.CommonCollections
	AugmentedPods     krt.Collection[krtcollections.LocalityPod]
	UniqueClients     krt.Collection[ir.UniquelyConnectedClient]
	// XDSClientState is the third result of NewUniquelyConnectedClients. If
	// nil, reconnects look cold, departed proxies' snapshots are never
	// reclaimed (memory grows with proxy churn), and a returning proxy is
	// answered from its previous snapshot, possibly older than config it got
	// from another replica, until the next publish to it.
	XDSClientState krtcollections.XDSClientState

	KrtOptions krtutil.KrtOptions

	// GatewayControllerExtension is an extension that can be used to extend Gateway controller
	GatewayControllerExtension sdk.GatewayControllerExtension

	// StatusSyncerOptions configure the status pipeline. They are passed to both the ProxySyncer,
	// which produces status contributions, and the StatusSyncer, which writes them.
	StatusSyncerOptions []proxy_syncer.StatusSyncerOption
}

// Start runs the controllers responsible for processing the K8s Gateway API objects
// It is intended to be run in a goroutine as the function will block until the supplied
// context is cancelled
type ControllerBuilder struct {
	proxySyncer  *proxy_syncer.ProxySyncer
	cfg          StartConfig
	mgr          ctrl.Manager
	commoncol    *collections.CommonCollections
	paramsStatus *reports.GatewayParametersStatus

	ready atomic.Bool
}

func NewControllerBuilder(ctx context.Context, cfg StartConfig) (*ControllerBuilder, error) {
	loggingOptions := istiolog.DefaultOptions()
	loggingOptions.JSONEncoding = true
	if cfg.Dev {
		setupLog.Info("starting log in dev mode")
		loggingOptions.SetDefaultOutputLevel(istiolog.OverrideScopeName, istiolog.DebugLevel)
	}
	istiolog.Configure(loggingOptions)

	setupLog.Info("initializing kgateway extensions")

	var gatedPlugins []sdk.Plugin
	// Add the ingress-use-waypoint plugin if enabled
	if cfg.SetupOpts.GlobalSettings.IngressUseWaypoints {
		setupLog.Info("adding the waypoint plugin")
		gatedPlugins = append(gatedPlugins, waypoint.NewPlugin(cfg.CommonCollections))
	}
	// Append the gatedPlugins to the ExtraPlugins
	if len(gatedPlugins) != 0 {
		existingExtraPlugins := cfg.ExtraPlugins
		cfg.ExtraPlugins = func(ctx context.Context, commoncol *collections.CommonCollections, mergeSettingsJSON string) []sdk.Plugin {
			if existingExtraPlugins != nil {
				return append(gatedPlugins, existingExtraPlugins(ctx, commoncol, cfg.SetupOpts.GlobalSettings.PolicyMerge)...)
			}
			return gatedPlugins
		}
	}

	globalSettings := *cfg.SetupOpts.GlobalSettings
	mergedPlugins := pluginFactoryWithBuiltin(cfg)(ctx, cfg.CommonCollections)
	cfg.CommonCollections.InitPlugins(ctx, mergedPlugins, globalSettings)

	// Begin background processing of resource sync metrics.
	// This only effects metrics in the resources subsystem and is not required for other metrics.
	metrics.StartResourceSyncMetricsProcessing(ctx)

	// The deployer reports its verdict on each Gateway's parameters through the status
	// contribution pipeline, so only the status syncer writes the Gateway's Accepted condition.
	paramsStatus := reports.NewGatewayParametersStatus(cfg.KrtOptions.ToOptions("GatewayParametersStatus")...)

	// Create the proxy syncer for the Gateway API resources
	setupLog.Info("initializing proxy syncer")
	proxySyncer := proxy_syncer.NewProxySyncer(
		ctx,
		cfg.ControllerName,
		cfg.Client,
		cfg.UniqueClients,
		mergedPlugins,
		cfg.CommonCollections,
		cfg.SetupOpts.Cache,
		cfg.Validator,
		cfg.XDSClientState,
		append(slices.Clone(cfg.StatusSyncerOptions), proxy_syncer.WithStatusContributions(paramsStatus.Contributions()))...,
	)
	proxySyncer.Init(ctx, cfg.KrtOptions)
	if err := cfg.Manager.Add(proxySyncer); err != nil {
		setupLog.Error(err, "unable to add proxySyncer runnable")
		return nil, err
	}

	statusSyncer := proxy_syncer.NewStatusSyncer(proxy_syncer.StatusSyncerConfig{
		Plugins:                     mergedPlugins,
		ControllerName:              cfg.ControllerName,
		Client:                      cfg.Client,
		StatusCollections:           proxySyncer.StatusCollections(),
		StatusWriters:               proxySyncer.StatusWriters(),
		StatusContributions:         proxySyncer.StatusContributions(),
		StatusContributionsByTarget: proxySyncer.StatusContributionsByTarget(),
		KrtOpts:                     cfg.KrtOptions,
		CacheSyncs:                  proxySyncer.CacheSyncs(),
	}, cfg.StatusSyncerOptions...)
	if err := cfg.Manager.Add(statusSyncer); err != nil {
		setupLog.Error(err, "unable to add statusSyncer runnable")
		return nil, err
	}
	if err := cfg.Manager.Add(bootstrap.NewController(cfg.Client)); err != nil {
		setupLog.Error(err, "unable to add bootstrap controller runnable")
		return nil, err
	}

	// Write the route table to RouteTableRecord objects when the setting turns it on.
	routeTableMode := cfg.CommonCollections.Settings.RouteTableMode
	if routeTableMode == apisettings.RouteTableAnnotated || routeTableMode == apisettings.RouteTableAll {
		writer := routetable.NewWriter(cfg.Client, namespaces.GetPodNamespace(), proxySyncer.RouteTables(), cfg.KrtOptions)
		if err := cfg.Manager.Add(writer); err != nil {
			setupLog.Error(err, "unable to add route table record writer runnable")
			return nil, err
		}
	}

	setupLog.Info("starting controller builder")
	cb := &ControllerBuilder{
		proxySyncer:  proxySyncer,
		cfg:          cfg,
		mgr:          cfg.Manager,
		commoncol:    cfg.CommonCollections,
		paramsStatus: paramsStatus,
	}

	// wait for the ControllerBuilder to Start
	// as well as its subcomponents (mainly ProxySyncer) before marking ready
	if err := cfg.Manager.AddReadyzCheck("ready-ping", func(_ *http.Request) error {
		if !cb.HasSynced() {
			return errors.New("not synced")
		}
		return nil
	}); err != nil {
		setupLog.Error(err, "failed setting up healthz")
	}

	return cb, nil
}

func pluginFactoryWithBuiltin(cfg StartConfig) extensions2.K8sGatewayExtensionsFactory {
	return func(ctx context.Context, commoncol *collections.CommonCollections) sdk.Plugin {
		plugins := registry.Plugins(
			ctx,
			commoncol,
			*cfg.SetupOpts.GlobalSettings,
			cfg.Validator,
		)
		plugins = append(plugins, krtcollections.NewBuiltinPlugin(ctx))
		if cfg.ExtraPlugins != nil {
			plugins = append(plugins, cfg.ExtraPlugins(ctx, commoncol, cfg.SetupOpts.GlobalSettings.PolicyMerge)...)
		}
		return registry.MergePlugins(plugins...)
	}
}

func (c *ControllerBuilder) Build(ctx context.Context) error {
	logger.Info("creating gateway controllers")

	globalSettings := c.cfg.SetupOpts.GlobalSettings

	xdsHost := globalSettings.XdsServiceHost
	if xdsHost == "" {
		// Ensure exactly one trailing dot so this is an absolute (rooted) DNS name.
		// Without it, the in-cluster FQDN has 4 dots and is treated as relative under
		// the default ndots:5 resolver config, so Envoy's strict_dns cluster expands
		// every search domain on each re-resolution cycle, producing a burst of
		// NXDOMAIN lookups. TrimSuffix keeps this idempotent in case the FQDN is
		// already rooted (e.g. a CLUSTER_DOMAIN env var set with a trailing dot),
		// avoiding a double dot that would itself break resolution.
		xdsHost = strings.TrimSuffix(kubeutils.ServiceFQDN(metav1.ObjectMeta{
			Name:      globalSettings.XdsServiceName,
			Namespace: namespaces.GetPodNamespace(),
		}), ".") + "."
	}

	xdsPort := globalSettings.XdsServicePort
	logger.Info("got xds address for deployer", "xds_host", xdsHost, "xds_port", xdsPort)

	istioAutoMtlsEnabled := globalSettings.EnableIstioAutoMtls

	gwCfg := GatewayConfig{
		Client:         c.cfg.Client,
		Mgr:            c.mgr,
		ControllerName: c.cfg.ControllerName,
		ControlPlane: deployer.ControlPlaneInfo{
			XdsHost:      xdsHost,
			XdsPort:      xdsPort,
			XdsTLS:       globalSettings.XdsTLS,
			XdsTlsCaPath: xds.TLSRootCAPath,
		},
		IstioAutoMtlsEnabled: istioAutoMtlsEnabled,
		ImageInfo: &deployer.ImageInfo{
			Registry:   globalSettings.DefaultImageRegistry,
			Tag:        globalSettings.DefaultImageTag,
			PullPolicy: globalSettings.DefaultImagePullPolicy,
		},
		DiscoveryNamespaceFilter: c.cfg.Client.ObjectFilter(),
		CommonCollections:        c.commoncol,
		GatewayClassName:         c.cfg.GatewayClassName,
		CertWatcher:              c.cfg.SetupOpts.CertWatcher,
		GatewayParametersStatus:  c.paramsStatus,
	}

	setupLog.Info("creating base gateway controller")
	if err := NewBaseGatewayController(
		ctx,
		gwCfg,
		c.cfg.GatewayClassInfos,
		c.cfg.HelmValuesGeneratorOverride,
		c.cfg.GatewayControllerExtension,
	); err != nil {
		setupLog.Error(err, "unable to create gateway controller")
		return err
	}

	// TODO (dmitri-d) don't think c.ready field is used anywhere and can be removed
	// mgr WaitForCacheSync is part of proxySyncer's HasSynced
	// so we can mark ready here before we call mgr.Start
	c.ready.Store(true)
	return nil
}

func (c *ControllerBuilder) HasSynced() bool {
	if c.proxySyncer != nil && !c.proxySyncer.HasSynced() {
		return false
	}
	return true
}

// GetDefaultClassInfo returns the default GatewayClass for the kgateway controller.
// Exported for testing.
func GetDefaultClassInfo(
	globalSettings *apisettings.Settings,
	gatewayClassName,
	controllerName string,
	additionalClassInfos map[string]*deployer.GatewayClassInfo,
) map[string]*deployer.GatewayClassInfo {
	classInfos := map[string]*deployer.GatewayClassInfo{}
	refOverrides := globalSettings.GatewayClassParametersRefs
	logger.Info("enabling envoy gateway class")
	classInfos[gatewayClassName] = &deployer.GatewayClassInfo{
		Description:       "Standard class for managing Gateway API ingress traffic.",
		Labels:            map[string]string{},
		Annotations:       map[string]string{},
		ControllerName:    controllerName,
		SupportedFeatures: deployer.GetSupportedFeaturesForStandardGateway(globalSettings.EnableExperimentalGatewayAPIFeatures),
	}
	applyGatewayClassParametersRef(classInfos[gatewayClassName], gatewayClassName, refOverrides)
	maps.Copy(classInfos, additionalClassInfos)
	return classInfos
}

func applyGatewayClassParametersRef(info *deployer.GatewayClassInfo, className string, refs apisettings.GatewayClassParametersRefs) {
	if info == nil || len(refs) == 0 {
		return
	}
	ref, ok := refs[className]
	if !ok || ref == nil || ref.Name == "" {
		return
	}

	// Set default Group and Kind if not provided
	paramsRef := *ref
	if paramsRef.Group == "" || paramsRef.Kind == "" {
		defaultGVK := wellknown.GatewayParametersGVK
		if paramsRef.Group == "" {
			paramsRef.Group = gwv1.Group(defaultGVK.Group)
		}
		if paramsRef.Kind == "" {
			paramsRef.Kind = gwv1.Kind(defaultGVK.Kind)
		}
	}

	info.ParametersRef = &paramsRef
}
