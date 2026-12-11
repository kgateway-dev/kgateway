package controller

import (
	"context"
	"time"

	"golang.org/x/time/rate"
	"istio.io/istio/pkg/kube/kubetypes"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	"github.com/kgateway-dev/kgateway/v2/pkg/deployer"
	internaldeployer "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/deployer"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
)

// rateLimiter uses token bucket for overall rate limiting and exponential backoff for per-item rate limiting
var rateLimiter = workqueue.NewTypedMaxOfRateLimiter(
	workqueue.NewTypedItemExponentialFailureRateLimiter[any](500*time.Millisecond, 10*time.Second),
	// 10 qps, 100 bucket size.  This is only for retry speed and its only the overall factor (not per item)
	&workqueue.TypedBucketRateLimiter[any]{Limiter: rate.NewLimiter(rate.Limit(10), 100)},
)

type GatewayConfig struct {
	Client apiclient.Client
	Mgr    manager.Manager
	// Dev enables development mode for the controller.
	Dev bool
	// ControllerName is the name of the Envoy controller. Any GatewayClass objects
	// managed by this controller must have this name as their ControllerName.
	ControllerName string
	// ControlPlane sets the default control plane information the deployer will use.
	ControlPlane deployer.ControlPlaneInfo
	// IstioAutoMtlsEnabled enables istio auto mtls mode for the controller,
	// resulting in the deployer to enable istio and sds sidecars on the deployed proxies.
	IstioAutoMtlsEnabled bool
	// ImageInfo sets the default image information the deployer will use.
	ImageInfo *deployer.ImageInfo
	// DiscoveryNamespaceFilter filters namespaced objects based on the discovery namespace filter.
	DiscoveryNamespaceFilter kubetypes.DynamicObjectFilter
	// CommonCollections used to fetch ir.Gateways for the deployer to generate the ports for the proxy service
	CommonCollections *collections.CommonCollections
	// GatewayClassName is the configured gateway class name.
	GatewayClassName string
	// Additional GatewayClass definitions to support extending to other well-known gateway classes
	AdditionalGatewayClasses map[string]*deployer.GatewayClassInfo
	// CertWatcher is the shared certificate watcher for xDS TLS
	CertWatcher *certwatcher.CertWatcher
	// BootstrapValidator and BootstrapOverlayManagedPaths are passed to the deployer's
	// Inputs of the same names.
	BootstrapValidator           validator.BootstrapValidator
	BootstrapOverlayManagedPaths apisettings.BootstrapOverlayManagedPathsMode
	// GatewayParametersStatus receives the deployer's report on each Gateway:
	//   - Whether the Gateway's objects could be built from its parameters. The status
	//     syncer reports a failure as the Gateway's Accepted=False/InvalidParameters.
	//   - The other conditions the deployer reports, such as kgateway.dev/BootstrapApplied.
	//
	// Without it, neither is reported.
	GatewayParametersStatus *reports.GatewayParametersStatus
}

type HelmValuesGeneratorOverrideFunc func(inputs *deployer.Inputs) deployer.HelmValuesGenerator

func NewBaseGatewayController(
	ctx context.Context,
	cfg GatewayConfig,
	classInfos map[string]*deployer.GatewayClassInfo,
	helmValuesGeneratorOverride HelmValuesGeneratorOverrideFunc,
	gatewayControllerExtension pluginsdk.GatewayControllerExtension,
) error {
	logger.Info("starting controllers")

	// Initialize Gateway reconciler
	if err := watchGw(cfg, helmValuesGeneratorOverride, gatewayControllerExtension); err != nil {
		return err
	}

	// Initialize GatewayClass reconciler
	if err := cfg.Mgr.Add(newGatewayClassReconciler(cfg, classInfos)); err != nil {
		return err
	}

	return nil
}

func watchGw(
	cfg GatewayConfig,
	helmValuesGeneratorOverride HelmValuesGeneratorOverrideFunc,
	gatewayControllerExtension pluginsdk.GatewayControllerExtension,
) error {
	logger.Info("creating gateway deployer",
		"ctrlname", cfg.ControllerName,
		"server", cfg.ControlPlane.XdsHost, "port", cfg.ControlPlane.XdsPort,
		"tls", cfg.ControlPlane.XdsTLS,
	)

	inputs := &deployer.Inputs{
		Dev:                          cfg.Dev,
		IstioAutoMtlsEnabled:         cfg.IstioAutoMtlsEnabled,
		ControlPlane:                 cfg.ControlPlane,
		ImageInfo:                    cfg.ImageInfo,
		CommonCollections:            cfg.CommonCollections,
		GatewayClassName:             cfg.GatewayClassName,
		BootstrapValidator:           cfg.BootstrapValidator,
		BootstrapOverlayManagedPaths: cfg.BootstrapOverlayManagedPaths,
	}

	gwParams := internaldeployer.NewGatewayParameters(cfg.Client, inputs)
	if helmValuesGeneratorOverride != nil {
		gwParams.WithHelmValuesGeneratorOverride(helmValuesGeneratorOverride(inputs))
	}

	d, err := internaldeployer.NewGatewayDeployer(
		cfg.ControllerName,
		cfg.Mgr.GetScheme(),
		cfg.Client,
		gwParams,
		deployer.WithManagedBy(wellknown.DefaultManagedByValue),
	)
	if err != nil {
		return err
	}

	return cfg.Mgr.Add(NewGatewayReconciler(cfg, d, gwParams, gatewayControllerExtension))
}
