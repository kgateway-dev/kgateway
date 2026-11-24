package deployer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"

	"github.com/kgateway-dev/kgateway/v2/api/conditions"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	"github.com/kgateway-dev/kgateway/v2/pkg/deployer"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/bootstrapoverlay"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/metrics"
	"github.com/kgateway-dev/kgateway/v2/pkg/metrics/metricstest"
	"github.com/kgateway-dev/kgateway/v2/pkg/schemes"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
	"github.com/kgateway-dev/kgateway/v2/pkg/version"
)

const gatewayParamsName = "gw-params"

// bootstrapTestCase holds the inputs that a test Gateway's objects are rendered from.
type bootstrapTestCase struct {
	// gateway is the Gateway's name and namespace; defaults to gw in defaultNamespace.
	gateway types.NamespacedName
	// classParams is the GatewayClass's GatewayParameters; nil for none.
	classParams *kgateway.GatewayParameters
	// gatewayParams is the Gateway's GatewayParameters; nil for none.
	gatewayParams *kgateway.GatewayParameters
	// listenerPorts are the Gateway's listener ports; defaults to 8080.
	listenerPorts []gwv1.PortNumber
	// validator validates the merged bootstrap; nil for none.
	validator validator.BootstrapValidator
	// override builds the override HelmValuesGenerator from kgateway's own; nil for none.
	override func(kgatewayValues deployer.HelmValuesGenerator) deployer.HelmValuesGenerator
	// existing are other objects that already exist in the cluster; nil for none.
	existing []client.Object
}

// render renders the Gateway's objects through the full deployer, including post-processing.
func (tc bootstrapTestCase) render(t *testing.T) ([]client.Object, *deployer.PostProcessReport, error) {
	t.Helper()

	// Build the GatewayClass, the Gateway and their GatewayParameters.
	gwc := defaultGatewayClass()
	classParams := tc.classParams
	if classParams == nil {
		classParams = emptyGatewayParameters()
	}
	ports := tc.listenerPorts
	if len(ports) == 0 {
		ports = []gwv1.PortNumber{8080}
	}
	gwNN := tc.gateway
	if gwNN.Name == "" {
		gwNN = types.NamespacedName{Namespace: defaultNamespace, Name: "gw"}
	}
	gw := &gwv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{Name: gwNN.Name, Namespace: gwNN.Namespace, UID: "1235", Generation: 3},
		Spec:       gwv1.GatewaySpec{GatewayClassName: wellknown.DefaultGatewayClassName},
	}
	for _, p := range ports {
		gw.Spec.Listeners = append(gw.Spec.Listeners, gwv1.Listener{Name: gwv1.SectionName(fmt.Sprintf("port-%d", p)), Protocol: gwv1.HTTPProtocolType, Port: p})
	}
	objs := []client.Object{gwc, classParams}
	if tc.gatewayParams != nil {
		gw.Spec.Infrastructure = &gwv1.GatewayInfrastructure{ParametersRef: &gwv1.LocalParametersReference{
			Group: kgateway.GroupName,
			Kind:  gwv1.Kind(wellknown.GatewayParametersGVK.Kind),
			Name:  tc.gatewayParams.Name,
		}}
		objs = append(objs, tc.gatewayParams)
	}
	objs = append(objs, tc.existing...)

	// Render through the deployer.
	fakeClient := fake.NewClient(t, objs...)
	inputs := defaultInputs(t, gwc, gw)
	inputs.BootstrapValidator = tc.validator
	gwp := NewGatewayParameters(fakeClient, inputs)
	if tc.override != nil {
		gwp.WithHelmValuesGeneratorOverride(tc.override(gwp.kgwParameters))
	}
	d, err := NewGatewayDeployer(wellknown.DefaultGatewayControllerName, schemes.GatewayScheme(), fakeClient, gwp)
	require.NoError(t, err)
	fakeClient.RunAndWait(t.Context().Done())
	return d.GetObjsToDeployWithReport(t.Context(), gw)
}

// withOverlay returns GatewayParameters whose bootstrap overlay is the given YAML.
func withOverlay(t *testing.T, gwp *kgateway.GatewayParameters, overlayYAML string) *kgateway.GatewayParameters {
	t.Helper()
	raw, err := yaml.YAMLToJSON([]byte(overlayYAML))
	require.NoError(t, err)
	if gwp.Spec.Kube == nil {
		gwp.Spec.Kube = &kgateway.KubernetesProxyConfig{}
	}
	gwp.Spec.Kube.EnvoyContainer = &kgateway.EnvoyContainer{Bootstrap: &kgateway.EnvoyBootstrap{
		Overlay: &kgateway.BootstrapOverlay{
			MergeStrategy: kgateway.BootstrapMergeStrategyStructuredMerge,
			Value:         apiextensionsv1.JSON{Raw: raw},
		},
	}}
	return gwp
}

// testOverlay returns the given YAML as an overlay from the Gateway's GatewayParameters.
func testOverlay(t *testing.T, overlayYAML string) bootstrapoverlay.Overlay {
	t.Helper()
	raw, err := yaml.YAMLToJSON([]byte(overlayYAML))
	require.NoError(t, err)
	return bootstrapoverlay.Overlay{Source: gatewayParamsSource(), Raw: raw}
}

func gatewayParams() *kgateway.GatewayParameters {
	return &kgateway.GatewayParameters{ObjectMeta: metav1.ObjectMeta{Name: gatewayParamsName, Namespace: defaultNamespace}}
}

func objectsOf[T client.Object](objs []client.Object) []T {
	var out []T
	for _, o := range objs {
		if typed, ok := o.(T); ok {
			out = append(out, typed)
		}
	}
	return out
}

// renderedBootstrap parses the bootstrap in the rendered ConfigMap.
func renderedBootstrap(t *testing.T, objs []client.Object) (string, *envoybootstrapv3.Bootstrap) {
	t.Helper()
	cm := findBootstrapConfigMap(objs)
	require.NotNil(t, cm, "no bootstrap ConfigMap rendered")
	bs, err := bootstrapoverlay.ParseBootstrap([]byte(cm.Data[bootstrapConfigKey]))
	require.NoError(t, err)
	return cm.Data[bootstrapConfigKey], bs
}

func checksum(t *testing.T, objs []client.Object) string {
	t.Helper()
	return podTemplateAnnotations(t, objs)[bootstrapChecksumAnnotation]
}

func podTemplateAnnotations(t *testing.T, objs []client.Object) map[string]string {
	t.Helper()
	deps := objectsOf[*appsv1.Deployment](objs)
	require.Len(t, deps, 1)
	return deps[0].Spec.Template.Annotations
}

func bootstrapCondition(t *testing.T, report *deployer.PostProcessReport) metav1.Condition {
	t.Helper()
	require.NotNil(t, report)
	assert.Equal(t, []string{conditions.KgatewayConditionBootstrapApplied}, report.OwnedConditionTypes)
	require.Len(t, report.Conditions, 1)
	return report.Conditions[0]
}

func TestBootstrapOverlaysNotSet(t *testing.T) {
	// Render a Gateway whose GatewayParameters have no bootstrap overlays.
	objs, report, err := bootstrapTestCase{gatewayParams: gatewayParams()}.render(t)
	require.NoError(t, err)

	// The bootstrap is the Helm-rendered text, byte for byte, with Helm's checksum.
	envoyYaml, bs := renderedBootstrap(t, objs)
	sum := sha256.Sum256([]byte(envoyYaml))
	assert.Equal(t, hex.EncodeToString(sum[:]), checksum(t, objs), "checksum should be Helm's SHA-256 of the rendered bootstrap")
	assert.Contains(t, envoyYaml, "port_value: 19000\n", "the bootstrap should keep the Helm template's formatting")

	// No validation inputs are written. Without overlays, the translator validates with
	// Envoy's defaults.
	assert.NotContains(t, findBootstrapConfigMap(objs).Data, bootstrapoverlay.ValidationKey)
	_, ok, err := bootstrapoverlay.GetNodeValidation(bs.GetNode())
	require.NoError(t, err)
	assert.False(t, ok, "the node metadata should hold no validation summary")

	// The report clears the condition, sets none, and records no events.
	require.NotNil(t, report)
	assert.Empty(t, report.Conditions)
	assert.Equal(t, []string{conditions.KgatewayConditionBootstrapApplied}, report.OwnedConditionTypes)
	assert.Empty(t, report.Events)
}

func TestBootstrapOverlaysApplied(t *testing.T) {
	// Render a Gateway whose GatewayParameters add a runtime layer.
	overlay := `
layered_runtime:
  layers:
  - name: user_runtime
    static_layer: {envoy.reloadable_features.http_reject_path_with_fragment: false}`
	objs, report, err := bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), overlay)}.render(t)
	require.NoError(t, err)

	// The layer is merged before the admin layer.
	envoyYaml, bs := renderedBootstrap(t, objs)
	var layerNames []string
	for _, l := range bs.GetLayeredRuntime().GetLayers() {
		layerNames = append(layerNames, l.GetName())
	}
	assert.Equal(t, []string{"user_runtime", "admin_layer"}, layerNames)

	// The checksum matches the merged bootstrap.
	sum := sha256.Sum256([]byte(envoyYaml))
	assert.Equal(t, hex.EncodeToString(sum[:]), checksum(t, objs))

	// The condition reports the overlays as applied.
	cond := bootstrapCondition(t, report)
	assert.Equal(t, metav1.ConditionTrue, cond.Status)
	assert.Equal(t, conditions.KgatewayReasonBootstrapApplied, cond.Reason)
	assert.Equal(t, int64(3), cond.ObservedGeneration)
	assert.Equal(t, "The bootstrap overlay is applied.", cond.Message)
	assert.Empty(t, report.Events, "overlays with nothing to warn about should record no events")

	// Rendering the same overlays again gives the same checksum; changing them changes it.
	again, _, err := bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), overlay)}.render(t)
	require.NoError(t, err)
	assert.Equal(t, checksum(t, objs), checksum(t, again), "identical overlays should give an identical checksum")
	changed, _, err := bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), `{stats_flush_interval: 10s}`)}.render(t)
	require.NoError(t, err)
	assert.NotEqual(t, checksum(t, objs), checksum(t, changed), "different overlays should change the checksum")
}

func TestBootstrapOverlaysValidationInputs(t *testing.T) {
	// Render a Gateway whose overlays add a static runtime layer and a static listener,
	// and move the readiness listener from 8082 to 8083.
	overlay := `
layered_runtime:
  layers:
  - name: limits
    static_layer: {re2.max_program_size.error_level: 1000}
static_resources:
  listeners:
  - name: user_listener
    address: {socket_address: {address: 0.0.0.0, port_value: 9000}}
  - name: readiness_listener
    address: {socket_address: {address: 0.0.0.0, port_value: 8083}}`
	objs, _, err := bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), overlay)}.render(t)
	require.NoError(t, err)

	// The ConfigMap's validation inputs hold the static layer and the ports the merged
	// bootstrap listens on. 8082 is not one of them.
	inputs, err := bootstrapoverlay.DecodeValidationInputs(findBootstrapConfigMap(objs).Data[bootstrapoverlay.ValidationKey])
	require.NoError(t, err)
	assert.JSONEq(t, `{"layered_runtime":{"layers":[{"name":"limits","static_layer":{"re2.max_program_size.error_level":1000}}]}}`, string(inputs.RuntimeLayers))
	assert.Equal(t, []uint32{8083, 9000, 9091, 19000}, inputs.ReservedPorts)

	// The merged bootstrap's node metadata holds a summary of the same validation
	// inputs. When a proxy connects, its first xDS snapshot waits until the Gateway's
	// configuration is validated with these inputs.
	_, bs := renderedBootstrap(t, objs)
	node, ok, err := bootstrapoverlay.GetNodeValidation(bs.GetNode())
	require.NoError(t, err)
	require.True(t, ok, "the node metadata should hold the validation summary")
	assert.Equal(t, bootstrapoverlay.NodeValidation{
		RuntimeLayersDigest: bootstrapoverlay.RuntimeLayersDigest(string(inputs.RuntimeLayers)),
		ReservedPorts:       inputs.ReservedPorts,
	}, node)
	assert.Equal(t, "kgateway-kube-gateway-api~default~gw", bs.GetNode().GetMetadata().GetFields()["role"].GetStringValue(),
		"the rest of the node metadata should be kept")

	// Overlays without a static layer write empty runtime layers. The translator
	// treats them as Envoy's defaults, and the summary has an empty digest.
	objs, _, err = bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), `{stats_flush_interval: 10s}`)}.render(t)
	require.NoError(t, err)
	inputs, err = bootstrapoverlay.DecodeValidationInputs(findBootstrapConfigMap(objs).Data[bootstrapoverlay.ValidationKey])
	require.NoError(t, err)
	assert.Equal(t, bootstrapoverlay.EmptyRuntimeLayers, string(inputs.RuntimeLayers))
	_, bs = renderedBootstrap(t, objs)
	node, ok, err = bootstrapoverlay.GetNodeValidation(bs.GetNode())
	require.NoError(t, err)
	require.True(t, ok, "the node metadata should hold the validation summary")
	assert.Empty(t, node.RuntimeLayersDigest)
}

func TestBootstrapOverlaysRuntimeLayersTooLarge(t *testing.T) {
	// Render a Gateway whose overlays set a static runtime layer larger than the
	// limit.
	overlay := fmt.Sprintf(`{layered_runtime: {layers: [{name: big, static_layer: {key: %q}}]}}`,
		strings.Repeat("x", bootstrapoverlay.MaxRuntimeLayersSize))
	objs, _, err := bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), overlay)}.render(t)

	// Nothing is rendered, and the error names the limit.
	var overlayErr *BootstrapOverlayError
	require.ErrorAs(t, err, &overlayErr)
	assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
	assert.ErrorContains(t, overlayErr, "the static runtime layers of the merged bootstrap take")
	assert.Nil(t, objs)
}

func TestBootstrapOverlaysGatewayClassThenGateway(t *testing.T) {
	// Render a Gateway whose GatewayClass and Gateway both set the flush interval.
	objs, report, err := bootstrapTestCase{
		classParams:   withOverlay(t, emptyGatewayParameters(), `{stats_flush_interval: 10s, layered_runtime: {layers: [{name: class_layer, static_layer: {}}]}}`),
		gatewayParams: withOverlay(t, gatewayParams(), `{stats_flush_interval: 20s, layered_runtime: {layers: [{name: gateway_layer, static_layer: {}}]}}`),
	}.render(t)
	require.NoError(t, err)

	// The Gateway's value wins, and both layers apply in order.
	_, bs := renderedBootstrap(t, objs)
	assert.Equal(t, int64(20), bs.GetStatsFlushInterval().GetSeconds())
	var layerNames []string
	for _, l := range bs.GetLayeredRuntime().GetLayers() {
		layerNames = append(layerNames, l.GetName())
	}
	assert.Equal(t, []string{"class_layer", "gateway_layer", "admin_layer"}, layerNames)
	assert.Equal(t, metav1.ConditionTrue, bootstrapCondition(t, report).Status)
}

// postProcessingOverride is an override HelmValuesGenerator with its own post-processor.
// It renders kgateway's own values. Its post-processor records the bootstrap it is given
// and labels the Deployment.
type postProcessingOverride struct {
	deployer.HelmValuesGenerator
	seenBootstrap string
}

func (o *postProcessingOverride) PostProcessObjects(_ context.Context, _ client.Object, rendered []client.Object) ([]client.Object, error) {
	// Record the bootstrap the post-processor sees.
	if cm := findBootstrapConfigMap(rendered); cm != nil {
		o.seenBootstrap = cm.Data[bootstrapConfigKey]
	}

	// Change an object, as a post-processor would.
	for _, dep := range objectsOf[*appsv1.Deployment](rendered) {
		if dep.Labels == nil {
			dep.Labels = map[string]string{}
		}
		dep.Labels["post-processed"] = "true"
	}
	return rendered, nil
}

// overlayProvidingOverride is a postProcessingOverride that also chooses the bootstrap
// overlays. It records the GatewayParameters overlays it is given.
type overlayProvidingOverride struct {
	postProcessingOverride
	overlays              func(fromGatewayParameters []bootstrapoverlay.Overlay) ([]bootstrapoverlay.Overlay, error)
	fromGatewayParameters []bootstrapoverlay.Overlay
}

func (o *overlayProvidingOverride) BootstrapOverlays(_ context.Context, _ *gwv1.Gateway, fromGatewayParameters []bootstrapoverlay.Overlay) ([]bootstrapoverlay.Overlay, error) {
	o.fromGatewayParameters = fromGatewayParameters
	return o.overlays(fromGatewayParameters)
}

// runtimeLayerNames returns the names of the bootstrap's runtime layers, in order.
func runtimeLayerNames(bs *envoybootstrapv3.Bootstrap) []string {
	var names []string
	for _, l := range bs.GetLayeredRuntime().GetLayers() {
		names = append(names, l.GetName())
	}
	return names
}

func TestBootstrapOverlaysOverridePostProcessor(t *testing.T) {
	// Render a Gateway with bootstrap overlays through an override that post-processes
	// the objects without choosing bootstrap overlays.
	override := &postProcessingOverride{}
	objs, report, err := bootstrapTestCase{
		gatewayParams: withOverlay(t, gatewayParams(), `{layered_runtime: {layers: [{name: user_runtime, static_layer: {}}]}}`),
		override: func(kgatewayValues deployer.HelmValuesGenerator) deployer.HelmValuesGenerator {
			override.HelmValuesGenerator = kgatewayValues
			return override
		},
	}.render(t)
	require.NoError(t, err)

	// The override's post-processor ran.
	deps := objectsOf[*appsv1.Deployment](objs)
	require.Len(t, deps, 1)
	assert.Equal(t, "true", deps[0].Labels["post-processed"])

	// No overlay is merged. The report sets no condition, and it lists the condition
	// type as owned so that an existing condition is removed.
	_, bs := renderedBootstrap(t, objs)
	assert.Equal(t, []string{"admin_layer"}, runtimeLayerNames(bs))
	assert.Equal(t, &deployer.PostProcessReport{OwnedConditionTypes: []string{conditions.KgatewayConditionBootstrapApplied}}, report)
	assert.NotContains(t, findBootstrapConfigMap(objs).Data, bootstrapoverlay.ValidationKey)
}

func TestBootstrapOverlayProvider(t *testing.T) {
	const gatewayOverlay = `{layered_runtime: {layers: [{name: user_runtime, static_layer: {}}]}}`

	// render renders a Gateway with bootstrap overlays through an overlayProvidingOverride
	// that gets its overlays from the given function.
	render := func(t *testing.T, overlays func([]bootstrapoverlay.Overlay) ([]bootstrapoverlay.Overlay, error)) (*overlayProvidingOverride, []client.Object, *deployer.PostProcessReport, error) {
		override := &overlayProvidingOverride{overlays: overlays}
		objs, report, err := bootstrapTestCase{
			gatewayParams: withOverlay(t, gatewayParams(), gatewayOverlay),
			override: func(kgatewayValues deployer.HelmValuesGenerator) deployer.HelmValuesGenerator {
				override.HelmValuesGenerator = kgatewayValues
				return override
			},
		}.render(t)
		return override, objs, report, err
	}

	t.Run("the GatewayParameters overlays, unchanged", func(t *testing.T) {
		// Return the GatewayParameters overlays as given.
		override, objs, report, err := render(t, func(from []bootstrapoverlay.Overlay) ([]bootstrapoverlay.Overlay, error) {
			return from, nil
		})
		require.NoError(t, err)

		// The override was given the Gateway's GatewayParameters overlay.
		require.Len(t, override.fromGatewayParameters, 1)
		want := testOverlay(t, gatewayOverlay)
		assert.Equal(t, want.Source, override.fromGatewayParameters[0].Source)
		assert.JSONEq(t, string(want.Raw), string(override.fromGatewayParameters[0].Raw))

		// The overlays are merged, and the post-processor ran on the merged bootstrap.
		envoyYaml, bs := renderedBootstrap(t, objs)
		assert.Equal(t, []string{"user_runtime", "admin_layer"}, runtimeLayerNames(bs))
		assert.Equal(t, envoyYaml, override.seenBootstrap, "the post-processor should see the merged bootstrap")
		assert.Equal(t, "true", objectsOf[*appsv1.Deployment](objs)[0].Labels["post-processed"])

		// The condition reports the overlays as applied.
		cond := bootstrapCondition(t, report)
		assert.Equal(t, metav1.ConditionTrue, cond.Status)
		assert.Equal(t, conditions.KgatewayReasonBootstrapApplied, cond.Reason)
	})

	t.Run("the override's own overlays", func(t *testing.T) {
		// Return an overlay from another kind of resource in place of the GatewayParameters
		// overlay. It sets a managed path, so the condition names its source.
		own := testOverlay(t, `{node: {id: x}, layered_runtime: {layers: [{name: provider_runtime, static_layer: {}}]}}`)
		own.Source = bootstrapoverlay.Source{Kind: "ProxyParameters", Namespace: defaultNamespace, Name: "provider-params"}
		_, objs, report, err := render(t, func([]bootstrapoverlay.Overlay) ([]bootstrapoverlay.Overlay, error) {
			return []bootstrapoverlay.Overlay{own}, nil
		})
		require.NoError(t, err)

		// Only the override's overlay is merged.
		_, bs := renderedBootstrap(t, objs)
		assert.Equal(t, []string{"provider_runtime", "admin_layer"}, runtimeLayerNames(bs))

		// The condition names the override's resource by its kind.
		cond := bootstrapCondition(t, report)
		assert.Equal(t, metav1.ConditionTrue, cond.Status)
		assert.Equal(t, conditions.KgatewayReasonBootstrapManagedPathsOverridden, cond.Reason)
		assert.Contains(t, cond.Message, "node (ProxyParameters default/provider-params)")
	})

	t.Run("no overlays", func(t *testing.T) {
		// Return no overlays.
		_, objs, report, err := render(t, func([]bootstrapoverlay.Overlay) ([]bootstrapoverlay.Overlay, error) {
			return nil, nil
		})
		require.NoError(t, err)

		// Nothing is merged, and the report clears the condition.
		_, bs := renderedBootstrap(t, objs)
		assert.Equal(t, []string{"admin_layer"}, runtimeLayerNames(bs))
		require.NotNil(t, report)
		assert.Empty(t, report.Conditions)
		assert.Equal(t, []string{conditions.KgatewayConditionBootstrapApplied}, report.OwnedConditionTypes)
	})

	t.Run("an error", func(t *testing.T) {
		// Fail to choose the overlays.
		_, objs, _, err := render(t, func([]bootstrapoverlay.Overlay) ([]bootstrapoverlay.Overlay, error) {
			return nil, errors.New("the provider's parameters are missing")
		})

		// Nothing is rendered, and the error names the Gateway and the cause.
		assert.ErrorContains(t, err, fmt.Sprintf("failed to get the bootstrap overlay for Gateway %s/gw: the provider's parameters are missing", defaultNamespace))
		assert.Nil(t, objs)
	})
}

func TestBootstrapOverlaysManagedPath(t *testing.T) {
	// Render a Gateway whose overlays replace the xDS cluster.
	objs, report, err := bootstrapTestCase{
		gatewayParams: withOverlay(t, gatewayParams(), `{static_resources: {clusters: [{name: xds_cluster, connect_timeout: 9s}]}}`),
	}.render(t)
	require.NoError(t, err)

	// Under WARN the replacement applies and the condition names the path and its GatewayParameters.
	_, bs := renderedBootstrap(t, objs)
	for _, c := range bs.GetStaticResources().GetClusters() {
		if c.GetName() == "xds_cluster" {
			assert.Equal(t, int64(9), c.GetConnectTimeout().GetSeconds())
		}
	}
	cond := bootstrapCondition(t, report)
	assert.Equal(t, metav1.ConditionTrue, cond.Status)
	assert.Equal(t, conditions.KgatewayReasonBootstrapManagedPathsOverridden, cond.Reason)
	assert.Contains(t, cond.Message, "static_resources.clusters[name=xds_cluster] (GatewayParameters default/gw-params)")
}

func TestBootstrapOverlaysGeneratedEntryManaged(t *testing.T) {
	// Render a Gateway whose overlays replace the resource monitor that
	// maxDownstreamConnections adds. Every named entry of the generated bootstrap is a
	// managed path.
	gwp := withOverlay(t, gatewayParams(), `
overload_manager:
  resource_monitors:
  - name: envoy.resource_monitors.global_downstream_max_connections
    typed_config:
      "@type": type.googleapis.com/envoy.extensions.resource_monitors.downstream_connections.v3.DownstreamConnectionsConfig
      max_active_downstream_connections: 500`)
	gwp.Spec.Kube.EnvoyContainer.Bootstrap.MaxDownstreamConnections = new(int64(100))
	objs, report, err := bootstrapTestCase{gatewayParams: gwp}.render(t)
	require.NoError(t, err)

	// Under WARN the replacement applies.
	_, bs := renderedBootstrap(t, objs)
	monitors := bs.GetOverloadManager().GetResourceMonitors()
	require.Len(t, monitors, 1, "the overlay should replace the generated monitor, not add a second")
	assert.Contains(t, monitors[0].GetTypedConfig().String(), "500")

	// The condition and a Warning event name the entry as a managed path.
	const path = "overload_manager.resource_monitors[name=envoy.resource_monitors.global_downstream_max_connections]"
	cond := bootstrapCondition(t, report)
	assert.Equal(t, metav1.ConditionTrue, cond.Status)
	assert.Equal(t, conditions.KgatewayReasonBootstrapManagedPathsOverridden, cond.Reason)
	assert.Contains(t, cond.Message, path+" (GatewayParameters default/gw-params)")
	require.Len(t, report.Events, 1)
	assert.Equal(t, conditions.KgatewayReasonBootstrapManagedPathsOverridden, report.Events[0].Reason)
	assert.Contains(t, report.Events[0].Note, path)
}

func TestBootstrapOverlaysStaticNamePrefix(t *testing.T) {
	// Render a Gateway whose overlays add a static cluster named like a translated
	// backend cluster.
	_, _, err := bootstrapTestCase{
		gatewayParams: withOverlay(t, gatewayParams(), `{static_resources: {clusters: [{name: kube_default_httpbin_8000}]}}`),
	}.render(t)

	// Nothing is rendered, and the error names the prefix.
	var overlayErr *BootstrapOverlayError
	require.ErrorAs(t, err, &overlayErr)
	assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
	assert.False(t, overlayErr.pathsKnown(), "the overlays did not merge, so their managed paths are unknown")
	assert.ErrorContains(t, overlayErr, `static cluster "kube_default_httpbin_8000" is not in the generated bootstrap and its name does not start with "user_"`)

	// A cluster with the prefix applies.
	objs, _, err := bootstrapTestCase{
		gatewayParams: withOverlay(t, gatewayParams(), `{static_resources: {clusters: [{name: user_cluster}]}}`),
	}.render(t)
	require.NoError(t, err)
	_, bs := renderedBootstrap(t, objs)
	assert.True(t, slices.ContainsFunc(bs.GetStaticResources().GetClusters(), func(c *envoyclusterv3.Cluster) bool { return c.GetName() == "user_cluster" }))
}

func TestBootstrapOverlaysInvalid(t *testing.T) {
	tests := []struct {
		name    string
		overlay string
		wantErr string
	}{
		{
			name:    "misspelled field",
			overlay: `{layerd_runtime: {}}`,
			wantErr: "bootstrap overlay in GatewayParameters default/gw-params: does not parse as an Envoy Bootstrap",
		},
		{
			name:    "runtime layer named like the admin layer",
			overlay: `{layered_runtime: {layers: [{name: admin_layer, static_layer: {}}]}}`,
			wantErr: `runtime layer "admin_layer" has the name of a layer in the generated bootstrap`,
		},
		{
			name:    "disk runtime layer",
			overlay: `{layered_runtime: {layers: [{name: from_disk, disk_layer: {symlink_root: /etc/runtime}}]}}`,
			wantErr: `runtime layer "from_disk" sets disk_layer instead of static_layer; a bootstrap overlay can add only static runtime layers`,
		},
		{
			name:    "RTDS runtime layer",
			overlay: `{layered_runtime: {layers: [{name: rt, rtds_layer: {name: rt, rtds_config: {ads: {}}}}]}}`,
			wantErr: `runtime layer "rt" sets rtds_layer instead of static_layer`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Render a Gateway with invalid overlays.
			objs, report, err := bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), tt.overlay)}.render(t)

			// Nothing is rendered, and the error holds the condition reason.
			var overlayErr *BootstrapOverlayError
			require.ErrorAs(t, err, &overlayErr)
			assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
			assert.Equal(t, "gw", overlayErr.ConfigMapName)
			assert.ErrorContains(t, overlayErr, tt.wantErr)
			assert.Nil(t, objs)
			assert.Nil(t, report)
		})
	}
}

// fakeBootstrapValidator records the bootstrap it validates and returns err.
type fakeBootstrapValidator struct {
	got *envoybootstrapv3.Bootstrap
	err error
}

func (f *fakeBootstrapValidator) ValidateBootstrap(_ context.Context, bs *envoybootstrapv3.Bootstrap) error {
	f.got = bs
	return f.err
}

func TestBootstrapOverlaysValidation(t *testing.T) {
	gwp := func() *kgateway.GatewayParameters {
		return withOverlay(t, gatewayParams(), `{stats_flush_interval: 10s}`)
	}

	t.Run("accepted", func(t *testing.T) {
		// Render a Gateway whose merged bootstrap Envoy accepts.
		v := &fakeBootstrapValidator{}
		objs, report, err := bootstrapTestCase{gatewayParams: gwp(), validator: v}.render(t)
		require.NoError(t, err)

		// Envoy validated the merged bootstrap, and the ConfigMap holds that bootstrap.
		require.NotNil(t, v.got)
		assert.Equal(t, int64(10), v.got.GetStatsFlushInterval().GetSeconds())
		_, written := renderedBootstrap(t, objs)
		assert.True(t, proto.Equal(written, v.got), "the validated bootstrap should be the one written")

		// The overlays apply.
		cond := bootstrapCondition(t, report)
		assert.Equal(t, metav1.ConditionTrue, cond.Status)
		assert.Equal(t, conditions.KgatewayReasonBootstrapApplied, cond.Reason)
		assert.Equal(t, "The bootstrap overlay is applied.", cond.Message)
	})

	t.Run("rejected", func(t *testing.T) {
		// Render a Gateway whose merged bootstrap Envoy rejects.
		v := &fakeBootstrapValidator{err: fmt.Errorf("%w: error initializing configuration '': bad", validator.ErrInvalidBootstrap)}
		objs, report, err := bootstrapTestCase{gatewayParams: gwp(), validator: v}.render(t)

		// Nothing is rendered, and the error holds the reason and Envoy's message.
		var overlayErr *BootstrapOverlayError
		require.ErrorAs(t, err, &overlayErr)
		assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
		assert.Equal(t, "gw", overlayErr.ConfigMapName)
		assert.True(t, overlayErr.pathsKnown(), "the overlays merged, so their managed paths are known")
		assert.EqualError(t, overlayErr, "Envoy rejected the bootstrap: error initializing configuration '': bad")
		assert.Nil(t, objs)
		assert.Nil(t, report)
	})

	t.Run("too large to start Envoy with", func(t *testing.T) {
		// overlayWithValue returns an overlay whose cluster has a metadata string of n bytes.
		overlayWithValue := func(n int) *kgateway.GatewayParameters {
			return withOverlay(t, gatewayParams(), `{static_resources: {clusters: [{name: user_large, metadata: {filter_metadata: {example: {value: `+strings.Repeat("x", n)+`}}}}]}}`)
		}

		// Measure the merged bootstrap with a one-byte value.
		objs, _, err := bootstrapTestCase{gatewayParams: overlayWithValue(1)}.render(t)
		require.NoError(t, err)
		merged, _ := renderedBootstrap(t, objs)
		largest := maxMergedBootstrapSize - len(merged) + 1

		// A merged bootstrap at the limit applies.
		objs, _, err = bootstrapTestCase{gatewayParams: overlayWithValue(largest)}.render(t)
		require.NoError(t, err)
		merged, _ = renderedBootstrap(t, objs)
		require.Len(t, merged, maxMergedBootstrapSize)

		// One more byte is rejected before Envoy validates the bootstrap.
		v := &fakeBootstrapValidator{}
		objs, report, err := bootstrapTestCase{gatewayParams: overlayWithValue(largest + 1), validator: v}.render(t)
		var overlayErr *BootstrapOverlayError
		require.ErrorAs(t, err, &overlayErr)
		assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
		assert.Equal(t, "gw", overlayErr.ConfigMapName)
		assert.False(t, overlayErr.Retry)
		assert.True(t, overlayErr.pathsKnown(), "the overlays merged, so their managed paths are known")
		assert.EqualError(t, overlayErr, "the merged bootstrap takes 126977 bytes as YAML, more than the limit of 126976 that the proxy can start Envoy with; make the bootstrap overlay smaller")
		assert.Nil(t, v.got)
		assert.Nil(t, objs)
		assert.Nil(t, report)
	})

	t.Run("Envoy did not finish", func(t *testing.T) {
		// Render a Gateway when Envoy is killed while validating.
		v := &fakeBootstrapValidator{err: errors.New("Envoy was killed while validating the bootstrap")}
		_, _, err := bootstrapTestCase{gatewayParams: gwp(), validator: v}.render(t)

		// The overlays are reported as not validated, and Retry is set.
		var overlayErr *BootstrapOverlayError
		require.ErrorAs(t, err, &overlayErr)
		assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
		assert.True(t, overlayErr.Retry, "validating again can succeed")
		assert.EqualError(t, overlayErr, "could not validate the merged bootstrap: Envoy was killed while validating the bootstrap; the controller retries")
	})

	t.Run("the controller cannot run Envoy", func(t *testing.T) {
		// Render a Gateway when the Envoy binary is missing.
		v := &fakeBootstrapValidator{err: fmt.Errorf("%w: exec: no such file", validator.ErrBootstrapValidatorUnavailable)}
		_, _, err := bootstrapTestCase{gatewayParams: gwp(), validator: v}.render(t)

		// The overlays are reported as not validated, and Retry is not set. A change to
		// the controller's Deployment restarts the controller, which reconciles the
		// Gateway again.
		var overlayErr *BootstrapOverlayError
		require.ErrorAs(t, err, &overlayErr)
		assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
		assert.False(t, overlayErr.Retry)
		assert.True(t, overlayErr.pathsKnown(), "the overlays merged, so their managed paths are known")
		assert.EqualError(t, overlayErr, "the controller cannot run Envoy to validate the bootstrap: exec: no such file; the controller retries after its Deployment or settings change")
	})

	t.Run("the controller is stopping", func(t *testing.T) {
		// Render a Gateway's objects without overlays, then apply overlays with a canceled
		// context.
		objs, _, err := bootstrapTestCase{gatewayParams: gatewayParams()}.render(t)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		v := &fakeBootstrapValidator{err: context.Canceled}
		_, err = ApplyBootstrapOverlays(ctx, objs, []bootstrapoverlay.Overlay{testOverlay(t, `{stats_flush_interval: 10s}`)}, BootstrapOverlayConfig{Validator: v})

		// The error is the context's error, not a BootstrapOverlayError.
		require.ErrorIs(t, err, context.Canceled)
		var overlayErr *BootstrapOverlayError
		assert.False(t, errors.As(err, &overlayErr))
	})

	t.Run("a controller failure", func(t *testing.T) {
		// Apply overlays to rendered objects that have no bootstrap ConfigMap.
		_, err := ApplyBootstrapOverlays(t.Context(), nil, []bootstrapoverlay.Overlay{testOverlay(t, `{stats_flush_interval: 10s}`)}, BootstrapOverlayConfig{})

		// The failure is reported as the controller's, without a retry or a ConfigMap name.
		var overlayErr *BootstrapOverlayError
		require.ErrorAs(t, err, &overlayErr)
		assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
		assert.False(t, overlayErr.Retry)
		assert.Empty(t, overlayErr.ConfigMapName)
		assert.False(t, overlayErr.pathsKnown(), "the overlays did not merge, so their managed paths are unknown")
		assert.EqualError(t, overlayErr, "the controller failed to apply the bootstrap overlay; this is a kgateway defect, not a problem with the overlay: no bootstrap ConfigMap was rendered")
	})

	t.Run("not run without overlays", func(t *testing.T) {
		v := &fakeBootstrapValidator{}
		_, _, err := bootstrapTestCase{gatewayParams: gatewayParams(), validator: v}.render(t)
		require.NoError(t, err)
		assert.Nil(t, v.got)
	})
}

// countingValidator counts the proxy bootstraps it validates, and accepts each one.
type countingValidator struct {
	bootstrapCalls int
}

func (c *countingValidator) Validate(context.Context, *envoybootstrapv3.Bootstrap) error {
	return nil
}

func (c *countingValidator) ValidateBootstrap(context.Context, *envoybootstrapv3.Bootstrap) error {
	c.bootstrapCalls++
	return nil
}

func TestBootstrapOverlaysShareValidation(t *testing.T) {
	// render renders a Gateway whose GatewayClass sets interval as the stats flush
	// interval in an overlay, and returns its merged bootstrap. Every Gateway
	// validates through the same cache.
	inner := &countingValidator{}
	cached := validator.NewCaching(inner, 0).(validator.BootstrapValidator)
	render := func(namespace, name, interval string) string {
		t.Helper()
		objs, _, err := bootstrapTestCase{
			gateway:     types.NamespacedName{Namespace: namespace, Name: name},
			classParams: withOverlay(t, emptyGatewayParameters(), `{stats_flush_interval: `+interval+`}`),
			validator:   cached,
		}.render(t)
		require.NoError(t, err)
		merged, _ := renderedBootstrap(t, objs)
		return merged
	}

	// Gateways with the same overlay, in different namespaces, have different
	// bootstraps and run Envoy once.
	a := render("ns-a", "gw-a", "10s")
	b := render("ns-b", "gw-b", "10s")
	assert.NotEqual(t, a, b, "each bootstrap should hold its own Gateway's name and namespace")
	assert.Equal(t, 1, inner.bootstrapCalls, "Gateways that differ only in name and namespace should share a validation result")

	// A Gateway with another overlay runs Envoy again.
	render("ns-a", "gw-c", "20s")
	assert.Equal(t, 2, inner.bootstrapCalls, "a different bootstrap should be validated")
}

func TestBootstrapOverlaysAlreadyValidated(t *testing.T) {
	const controllerVersion = "v1.2.3"
	overlays := func(t *testing.T, interval string) []bootstrapoverlay.Overlay {
		return []bootstrapoverlay.Overlay{testOverlay(t, `{stats_flush_interval: `+interval+`}`)}
	}

	// apply renders a Gateway's objects without overlays, then applies an overlay that
	// sets stats_flush_interval to interval, with cfg. It returns the generated
	// ConfigMap and whether Envoy validated the merged bootstrap.
	apply := func(t *testing.T, interval string, cfg BootstrapOverlayConfig) (*corev1.ConfigMap, bool) {
		t.Helper()
		objs, _, err := bootstrapTestCase{gatewayParams: gatewayParams()}.render(t)
		require.NoError(t, err)
		v := &fakeBootstrapValidator{}
		cfg.Validator = v
		_, err = ApplyBootstrapOverlays(t.Context(), objs, overlays(t, interval), cfg)
		require.NoError(t, err)
		return findBootstrapConfigMap(objs), v.got != nil
	}

	// Validate a merged bootstrap with no live ConfigMap. The cases below use its
	// generated ConfigMap as the live one.
	live, validated := apply(t, "10s", BootstrapOverlayConfig{ControllerVersion: controllerVersion})
	require.True(t, validated, "a bootstrap with no live ConfigMap should be validated")
	require.Equal(t, controllerVersion, live.Annotations[bootstrapValidatedByAnnotation], "the ConfigMap should record the version that validated it")

	tests := []struct {
		name         string
		interval     string
		cfg          BootstrapOverlayConfig
		wantValidate bool
		wantRecorded string
	}{
		{
			name:         "the live ConfigMap holds the bootstrap, validated by this version",
			interval:     "10s",
			cfg:          BootstrapOverlayConfig{ControllerVersion: controllerVersion, Live: live},
			wantValidate: false,
			wantRecorded: controllerVersion,
		},
		{
			name:         "the live ConfigMap holds another bootstrap",
			interval:     "20s",
			cfg:          BootstrapOverlayConfig{ControllerVersion: controllerVersion, Live: live},
			wantValidate: true,
			wantRecorded: controllerVersion,
		},
		{
			name:         "another version validated the live bootstrap",
			interval:     "10s",
			cfg:          BootstrapOverlayConfig{ControllerVersion: "v1.2.4", Live: live},
			wantValidate: true,
			wantRecorded: "v1.2.4",
		},
		{
			name:         "the version is unknown",
			interval:     "10s",
			cfg:          BootstrapOverlayConfig{Live: live},
			wantValidate: true,
			wantRecorded: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cm, validated := apply(t, tt.interval, tt.cfg)
			assert.Equal(t, tt.wantValidate, validated)
			assert.Equal(t, tt.wantRecorded, cm.Annotations[bootstrapValidatedByAnnotation])
		})
	}

	t.Run("nothing is recorded without a validator", func(t *testing.T) {
		objs, _, err := bootstrapTestCase{gatewayParams: gatewayParams()}.render(t)
		require.NoError(t, err)
		_, err = ApplyBootstrapOverlays(t.Context(), objs, overlays(t, "10s"), BootstrapOverlayConfig{ControllerVersion: controllerVersion})
		require.NoError(t, err)
		assert.NotContains(t, findBootstrapConfigMap(objs).Annotations, bootstrapValidatedByAnnotation)
	})
}

func TestBootstrapOverlaysValidatedOncePerLiveConfigMap(t *testing.T) {
	// Give the controller a version. A build without one validates on every reconcile.
	const controllerVersion = "v1.2.3"
	previous := version.Version
	version.Version = controllerVersion
	t.Cleanup(func() { version.Version = previous })

	// render renders a Gateway whose overlay sets interval as the stats flush interval,
	// with existing as the objects already in the cluster. It returns the generated
	// ConfigMap and how many times Envoy validated the merged bootstrap.
	render := func(interval string, existing ...client.Object) (*corev1.ConfigMap, int) {
		t.Helper()
		v := &countingValidator{}
		objs, _, err := bootstrapTestCase{
			gatewayParams: withOverlay(t, gatewayParams(), `{stats_flush_interval: `+interval+`}`),
			validator:     v,
			existing:      existing,
		}.render(t)
		require.NoError(t, err)
		return findBootstrapConfigMap(objs), v.bootstrapCalls
	}

	// With no ConfigMap in the cluster, the merged bootstrap is validated, and the
	// generated ConfigMap records the controller version.
	first, calls := render("10s")
	require.Equal(t, 1, calls, "a bootstrap with no live ConfigMap should be validated")
	require.Equal(t, controllerVersion, first.Annotations[bootstrapValidatedByAnnotation], "the ConfigMap should record the version that validated it")

	// Put that ConfigMap in the cluster. A rendered object has no namespace until the
	// reconciler deploys it to the Gateway's namespace.
	live := first.DeepCopy()
	live.Namespace = defaultNamespace

	// The same bootstrap is not validated again.
	second, calls := render("10s", live)
	assert.Zero(t, calls, "a bootstrap this version already validated should not be validated again")
	assert.Equal(t, controllerVersion, second.Annotations[bootstrapValidatedByAnnotation], "the ConfigMap should keep the version that validated it")

	// A changed overlay is validated.
	_, calls = render("20s", live)
	assert.Equal(t, 1, calls, "a bootstrap the live ConfigMap does not hold should be validated")
}

func TestBootstrapOverlaysListenerPortCollision(t *testing.T) {
	// Render a Gateway with listeners on 8080 and 8443, whose overlays add a static
	// listener on 8443.
	overlay := `
static_resources:
  listeners:
  - name: user_listener
    address: {socket_address: {address: 0.0.0.0, port_value: 8443}}`
	objs, report, err := bootstrapTestCase{
		gatewayParams: withOverlay(t, gatewayParams(), overlay),
		listenerPorts: []gwv1.PortNumber{8080, 8443},
	}.render(t)
	require.NoError(t, err)

	// The colliding port is left off the Service, and the condition names it.
	svcs := objectsOf[*corev1.Service](objs)
	require.Len(t, svcs, 1)
	var svcPorts []int32
	for _, p := range svcs[0].Spec.Ports {
		svcPorts = append(svcPorts, p.Port)
	}
	assert.Equal(t, []int32{8080}, svcPorts)
	cond := bootstrapCondition(t, report)
	assert.Equal(t, metav1.ConditionTrue, cond.Status)
	assert.Contains(t, cond.Message, "uses Gateway listener port(s) 8443")

	// When every listener port collides, nothing is rendered, and the error names the
	// ports.
	objs, _, err = bootstrapTestCase{
		gatewayParams: withOverlay(t, gatewayParams(), overlay),
		listenerPorts: []gwv1.PortNumber{8443},
	}.render(t)
	assert.Nil(t, objs)
	overlayErr, ok := errors.AsType[*BootstrapOverlayError](err)
	require.True(t, ok, "expected a *BootstrapOverlayError, got %v", err)
	assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
	assert.NotEmpty(t, overlayErr.ConfigMapName, "an existing Gateway's Accepted condition should be left alone")
	assert.ErrorContains(t, overlayErr, "the merged bootstrap listens on every Gateway listener port (8443)")
}

func TestBootstrapOverlaysDefaultListenerPorts(t *testing.T) {
	// Render a Gateway with listeners on 8080 and 8082, whose overlays leave the
	// readiness listener on 8082.
	serviceOf := func(objs []client.Object) []int32 {
		svcs := objectsOf[*corev1.Service](objs)
		require.Len(t, svcs, 1)
		var ports []int32
		for _, p := range svcs[0].Spec.Ports {
			ports = append(ports, p.Port)
		}
		return ports
	}
	objs, report, err := bootstrapTestCase{
		gatewayParams: withOverlay(t, gatewayParams(), `{stats_flush_interval: 10s}`),
		listenerPorts: []gwv1.PortNumber{8080, 8082},
	}.render(t)
	require.NoError(t, err)

	// 8082 is left off the Service, as it is without overlays. The translator rejects a
	// Gateway listener on 8082, so the condition does not name it.
	assert.Equal(t, []int32{8080}, serviceOf(objs))
	assert.NotContains(t, bootstrapCondition(t, report).Message, "Gateway listener port")

	// The default ports stay reserved when overlays move the readiness listener to
	// 8083, so 8082 is still left off the Service.
	moved := `
static_resources:
  listeners:
  - name: readiness_listener
    address: {socket_address: {address: 0.0.0.0, port_value: 8083}}`
	objs, _, err = bootstrapTestCase{
		gatewayParams: withOverlay(t, gatewayParams(), moved),
		listenerPorts: []gwv1.PortNumber{8080, 8082},
	}.render(t)
	require.NoError(t, err)
	assert.Equal(t, []int32{8080}, serviceOf(objs))
}

func TestBootstrapOverlaysNotMounted(t *testing.T) {
	for name, tc := range map[string]struct {
		deploymentOverlay string
		message           string
	}{
		"another ConfigMap in the bootstrap volume": {
			deploymentOverlay: `{"template": {"spec": {"volumes": [{"name": "envoy-config", "configMap": {"name": "my-bootstrap"}}]}}}`,
			message:           `a deploymentOverlay mounts ConfigMap "my-bootstrap" at /etc/envoy instead of the generated ConfigMap "gw"`,
		},
		"another volume at /etc/envoy": {
			deploymentOverlay: `{"template": {"spec": {
				"volumes": [{"name": "my-volume", "emptyDir": {}}],
				"containers": [{"name": "kgateway-proxy", "volumeMounts": [{"mountPath": "/etc/envoy", "name": "my-volume"}]}]}}}`,
			message: `a deploymentOverlay mounts volume "my-volume" at /etc/envoy, which is not the generated ConfigMap "gw"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Render a Gateway whose overlays apply but whose deploymentOverlay mounts
			// something else at /etc/envoy.
			gwp := withOverlay(t, gatewayParams(), `{layered_runtime: {layers: [{name: limits, static_layer: {re2.max_program_size.error_level: 1000}}]}}`)
			gwp.Spec.Kube.DeploymentOverlay = &shared.KubernetesResourceOverlay{Spec: &apiextensionsv1.JSON{Raw: []byte(tc.deploymentOverlay)}}
			objs, report, err := bootstrapTestCase{gatewayParams: gwp}.render(t)
			require.NoError(t, err)

			// The objects are rendered with the deploymentOverlay, and the condition says
			// the bootstrap overlays are not in effect.
			cond := bootstrapCondition(t, report)
			assert.Equal(t, metav1.ConditionFalse, cond.Status)
			assert.Equal(t, conditions.KgatewayReasonBootstrapNotMounted, cond.Reason)
			assert.Equal(t, "The bootstrap overlay is not in effect: "+tc.message+". Routes are validated against Envoy's defaults, not the overlay.", cond.Message)

			// The proxy does not run the overlays, so no validation inputs are written.
			assert.NotContains(t, findBootstrapConfigMap(objs).Data, bootstrapoverlay.ValidationKey)
		})
	}

	t.Run("Service ports", func(t *testing.T) {
		// Render a Gateway with listeners on 8080, 8082 and 8443, whose overlays move the
		// readiness listener off 8082 and add a static listener on 8443, and whose
		// deploymentOverlay mounts another ConfigMap at /etc/envoy.
		gwp := withOverlay(t, gatewayParams(), `{static_resources: {listeners: [
			{name: readiness_listener, address: {socket_address: {address: 0.0.0.0, port_value: 8083}}},
			{name: user_listener, address: {socket_address: {address: 0.0.0.0, port_value: 8443}}}]}}`)
		gwp.Spec.Kube.DeploymentOverlay = &shared.KubernetesResourceOverlay{Spec: &apiextensionsv1.JSON{Raw: []byte(
			`{"template": {"spec": {"volumes": [{"name": "envoy-config", "configMap": {"name": "my-bootstrap"}}]}}}`)}}
		objs, report, err := bootstrapTestCase{gatewayParams: gwp, listenerPorts: []gwv1.PortNumber{8080, 8082, 8443}}.render(t)
		require.NoError(t, err)

		// The controller cannot read the bootstrap the proxy runs, so the Service is built
		// as it is for a Gateway without overlays. The default port 8082 is left off, and
		// 8443 stays.
		assert.Equal(t, []int32{8080, 8443}, servicePorts(t, objs))
		cond := bootstrapCondition(t, report)
		assert.Equal(t, conditions.KgatewayReasonBootstrapNotMounted, cond.Reason)
		assert.NotContains(t, cond.Message, "Service", "the Service is built as for a Gateway without overlays, so the condition need not mention it")
	})

	t.Run("INPUT_CONF set in the GatewayParameters", func(t *testing.T) {
		// Render a Gateway whose overlay applies but whose GatewayParameters point the
		// proxy at another bootstrap file.
		userEnv := corev1.EnvVar{Name: inputConfigEnv, Value: "/custom/envoy.yaml"}
		gwp := withOverlay(t, gatewayParams(), `{stats_flush_interval: 10s}`)
		gwp.Spec.Kube.EnvoyContainer.Env = []corev1.EnvVar{userEnv}
		objs, report, err := bootstrapTestCase{gatewayParams: gwp}.render(t)
		require.NoError(t, err)

		// The condition says the overlay is not in effect, and names the variable.
		cond := bootstrapCondition(t, report)
		assert.Equal(t, metav1.ConditionFalse, cond.Status)
		assert.Equal(t, conditions.KgatewayReasonBootstrapNotMounted, cond.Reason)
		assert.Equal(t, `The bootstrap overlay is not in effect: the kgateway-proxy container's env sets INPUT_CONF to /custom/envoy.yaml, so the proxy reads its bootstrap from that file and not from /etc/envoy/envoy.yaml in the generated ConfigMap "gw". Routes are validated against Envoy's defaults, not the overlay.`, cond.Message)

		// The proxy keeps the path the GatewayParameters set, and no validation inputs
		// are written.
		assert.Equal(t, userEnv.Value, proxyEnv(t, objs, inputConfigEnv))
		assert.NotContains(t, findBootstrapConfigMap(objs).Data, bootstrapoverlay.ValidationKey)

		// Render it with INPUT_CONF naming the generated ConfigMap's envoy.yaml.
		gwp.Spec.Kube.EnvoyContainer.Env = []corev1.EnvVar{{Name: inputConfigEnv, Value: "/etc/envoy/envoy.yaml"}}
		objs, report, err = bootstrapTestCase{gatewayParams: gwp}.render(t)
		require.NoError(t, err)

		// The proxy reads the merged bootstrap, so the overlay applies.
		assert.Equal(t, metav1.ConditionTrue, bootstrapCondition(t, report).Status)
		assert.Contains(t, findBootstrapConfigMap(objs).Data, bootstrapoverlay.ValidationKey)
	})

	t.Run("invalid overlay", func(t *testing.T) {
		// Render a Gateway with an invalid overlay whose deploymentOverlay mounts another
		// ConfigMap at /etc/envoy.
		gwp := withOverlay(t, gatewayParams(), `{layerd_runtime: {}}`)
		gwp.Spec.Kube.DeploymentOverlay = &shared.KubernetesResourceOverlay{Spec: &apiextensionsv1.JSON{Raw: []byte(
			`{"template": {"spec": {"volumes": [{"name": "envoy-config", "configMap": {"name": "my-bootstrap"}}]}}}`)}}
		_, _, err := bootstrapTestCase{gatewayParams: gwp}.render(t)

		// The overlay's own failure is reported. The error also says that the proxy does
		// not read the generated bootstrap, and how to deploy the Gateway's other changes.
		var overlayErr *BootstrapOverlayError
		require.ErrorAs(t, err, &overlayErr)
		assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
		assert.Equal(t, `a deploymentOverlay mounts ConfigMap "my-bootstrap" at /etc/envoy instead of the generated ConfigMap "gw"`, overlayErr.MountProblem)
		assert.Equal(t, `The proxy does not read the generated bootstrap (a deploymentOverlay mounts ConfigMap "my-bootstrap" at /etc/envoy instead of the generated ConfigMap "gw"), so the overlay has no effect on it; remove the overlay, or fix it before removing that change, to deploy the Gateway's other changes.`, overlayErr.MountNote())

		// Render the same overlay with the generated bootstrap mounted.
		_, _, err = bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), `{layerd_runtime: {}}`)}.render(t)

		// The proxy reads the generated bootstrap, so there is no mount note.
		require.ErrorAs(t, err, &overlayErr)
		assert.Empty(t, overlayErr.MountProblem, "the proxy reads the generated bootstrap")
		assert.Empty(t, overlayErr.MountNote(), "no note when the proxy reads the generated bootstrap")
		assert.NoError(t, overlayErr.ObjectsErr, "the objects post-process")

		// Render the same overlay with a deploymentOverlay that does not apply.
		gwp = withOverlay(t, gatewayParams(), `{layerd_runtime: {}}`)
		gwp.Spec.Kube.DeploymentOverlay = &shared.KubernetesResourceOverlay{Spec: &apiextensionsv1.JSON{Raw: []byte(`{"replicas": "three"}`)}}
		_, _, err = bootstrapTestCase{gatewayParams: gwp}.render(t)

		// The bootstrap overlay's failure is returned, and its ObjectsErr holds the
		// deploymentOverlay's failure.
		require.ErrorAs(t, err, &overlayErr)
		assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
		assert.ErrorContains(t, overlayErr.ObjectsErr, "failed to apply overlay to Deployment/gw")
	})
}

// TestBootstrapOverlaysObjectOverlayFails tests a Gateway whose bootstrap overlay applies
// and whose deploymentOverlay does not.
func TestBootstrapOverlaysObjectOverlayFails(t *testing.T) {
	// Render the Gateway.
	gwp := withOverlay(t, gatewayParams(), `{stats_flush_interval: 10s}`)
	gwp.Spec.Kube.DeploymentOverlay = &shared.KubernetesResourceOverlay{Spec: &apiextensionsv1.JSON{Raw: []byte(`{"replicas": "three"}`)}}
	_, report, err := bootstrapTestCase{gatewayParams: gwp}.render(t)

	// The deploymentOverlay's failure is returned as a plain error, not as a bootstrap
	// overlay error, and there is no report.
	require.ErrorContains(t, err, "failed to apply overlay to Deployment/gw")
	var overlayErr *BootstrapOverlayError
	assert.NotErrorAs(t, err, &overlayErr, "the bootstrap overlay applied, so the error should not be a BootstrapOverlayError")
	assert.Nil(t, report, "no objects were built, so there should be no report")
}

func TestBootstrapMountProblem(t *testing.T) {
	// deploymentMounting returns a Deployment whose proxy container mounts volume with mount.
	deploymentMounting := func(volume corev1.Volume, mount corev1.VolumeMount) []client.Object {
		return []client.Object{&appsv1.Deployment{Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Volumes:    []corev1.Volume{volume},
			Containers: []corev1.Container{{Name: wellknown.KgatewayContainerName, VolumeMounts: []corev1.VolumeMount{mount}}},
		}}}}}
	}
	generated := corev1.Volume{Name: "envoy-config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "gw"},
	}}}
	atEtcEnvoy := corev1.VolumeMount{Name: "envoy-config", MountPath: "/etc/envoy"}

	// The whole generated ConfigMap mounted at /etc/envoy, with or without a trailing
	// slash, is valid.
	assert.Empty(t, BootstrapMountProblem(deploymentMounting(generated, atEtcEnvoy), "gw"))
	assert.Empty(t, BootstrapMountProblem(deploymentMounting(generated, corev1.VolumeMount{Name: "envoy-config", MountPath: "/etc/envoy/"}), "gw"))

	// Each of these is reported:
	//   - a mount at another path
	//   - a mount of one file of the ConfigMap with subPath
	assert.Equal(t, "a deploymentOverlay removes the kgateway-proxy container's mount at /etc/envoy",
		BootstrapMountProblem(deploymentMounting(generated, corev1.VolumeMount{Name: "envoy-config", MountPath: "/etc/other"}), "gw"))
	assert.Equal(t, `a deploymentOverlay mounts only part of the generated ConfigMap "gw" at /etc/envoy`,
		BootstrapMountProblem(deploymentMounting(generated, corev1.VolumeMount{Name: "envoy-config", MountPath: "/etc/envoy", SubPath: "envoy.yaml"}), "gw"))

	// Items on the volume are valid when they keep the envoy.yaml key at the
	// file envoy.yaml. The proxy still reads the generated bootstrap.
	withItems := func(items ...corev1.KeyToPath) []client.Object {
		volume := *generated.DeepCopy()
		volume.ConfigMap.Items = items
		return deploymentMounting(volume, atEtcEnvoy)
	}
	bootstrapItem := corev1.KeyToPath{Key: "envoy.yaml", Path: "envoy.yaml"}
	assert.Empty(t, BootstrapMountProblem(withItems(bootstrapItem), "gw"))
	assert.Empty(t, BootstrapMountProblem(withItems(corev1.KeyToPath{Key: "ca.crt", Path: "ca.crt"}, bootstrapItem), "gw"))

	// Items are reported when they leave out the envoy.yaml key, put it at another
	// file, or put another key at the file envoy.yaml.
	itemsProblem := `a deploymentOverlay sets items on the volume of the generated ConfigMap "gw", and they do not put its envoy.yaml key at /etc/envoy/envoy.yaml`
	assert.Equal(t, itemsProblem, BootstrapMountProblem(withItems(corev1.KeyToPath{Key: "ca.crt", Path: "ca.crt"}), "gw"))
	assert.Equal(t, itemsProblem, BootstrapMountProblem(withItems(corev1.KeyToPath{Key: "envoy.yaml", Path: "bootstrap.yaml"}), "gw"))
	assert.Equal(t, itemsProblem, BootstrapMountProblem(withItems(bootstrapItem, corev1.KeyToPath{Key: "ca.crt", Path: "envoy.yaml"}), "gw"))

	// INPUT_CONF set to any file other than /etc/envoy/envoy.yaml, or set with
	// valueFrom, is reported. The proxy reads that file and not the generated
	// bootstrap. When INPUT_CONF is set more than once, the last value applies.
	withInputConf := func(env ...corev1.EnvVar) []client.Object {
		objs := deploymentMounting(generated, atEtcEnvoy)
		objs[0].(*appsv1.Deployment).Spec.Template.Spec.Containers[0].Env = env
		return objs
	}
	inputConf := func(value string) corev1.EnvVar { return corev1.EnvVar{Name: inputConfigEnv, Value: value} }
	assert.Equal(t, `the kgateway-proxy container's env sets INPUT_CONF to /custom/envoy.yaml, so the proxy reads its bootstrap from that file and not from /etc/envoy/envoy.yaml in the generated ConfigMap "gw"`,
		BootstrapMountProblem(withInputConf(inputConf("/custom/envoy.yaml")), "gw"))
	assert.Equal(t, `the kgateway-proxy container's env sets INPUT_CONF to /etc/envoy/other.yaml, so the proxy reads its bootstrap from that file and not from /etc/envoy/envoy.yaml in the generated ConfigMap "gw"`,
		BootstrapMountProblem(withInputConf(inputConf("/etc/envoy/other.yaml")), "gw"))
	assert.Equal(t, `the kgateway-proxy container's env sets INPUT_CONF with valueFrom, so the proxy may not read its bootstrap from /etc/envoy/envoy.yaml in the generated ConfigMap "gw"`,
		BootstrapMountProblem(withInputConf(corev1.EnvVar{Name: inputConfigEnv, ValueFrom: &corev1.EnvVarSource{}}), "gw"))
	assert.NotEmpty(t, BootstrapMountProblem(withInputConf(inputConf("/etc/envoy/envoy.yaml"), inputConf("/custom/envoy.yaml")), "gw"))
	assert.Empty(t, BootstrapMountProblem(withInputConf(inputConf("/etc/envoy/envoy.yaml")), "gw"))
	assert.Empty(t, BootstrapMountProblem(withInputConf(inputConf("/custom/envoy.yaml"), inputConf("/etc/envoy//envoy.yaml")), "gw"))

	// An empty INPUT_CONF is treated as the default, /etc/envoy/envoy.yaml.
	assert.Empty(t, BootstrapMountProblem(withInputConf(inputConf("")), "gw"))
	assert.Empty(t, BootstrapMountProblem(withInputConf(inputConf("/custom/envoy.yaml"), inputConf("")), "gw"))

	// A second volume mounted at /etc/envoy/envoy.yaml is reported.
	withSecondMount := func(mount corev1.VolumeMount) []client.Object {
		objs := deploymentMounting(generated, atEtcEnvoy)
		container := &objs[0].(*appsv1.Deployment).Spec.Template.Spec.Containers[0]
		container.VolumeMounts = append(container.VolumeMounts, mount)
		return objs
	}
	assert.Equal(t, `the kgateway-proxy container mounts volume "custom" at /etc/envoy/envoy.yaml, so the proxy reads its bootstrap from that volume and not from the generated ConfigMap "gw"`,
		BootstrapMountProblem(withSecondMount(corev1.VolumeMount{Name: "custom", MountPath: "/etc/envoy/envoy.yaml", SubPath: "envoy.yaml"}), "gw"))

	// A second volume mounted at another path, inside or outside /etc/envoy, is
	// valid. The proxy still reads envoy.yaml from the generated ConfigMap.
	assert.Empty(t, BootstrapMountProblem(withSecondMount(corev1.VolumeMount{Name: "certs", MountPath: "/etc/envoy/certs"}), "gw"))
	assert.Empty(t, BootstrapMountProblem(withSecondMount(corev1.VolumeMount{Name: "etc", MountPath: "/etc"}), "gw"))

	// A Deployment without the proxy container is reported, and so is a missing
	// Deployment.
	assert.Equal(t, "a deploymentOverlay removes the kgateway-proxy container",
		BootstrapMountProblem([]client.Object{&appsv1.Deployment{}}, "gw"))
	assert.Equal(t, "no proxy Deployment is rendered", BootstrapMountProblem(nil, "gw"))
}

// proxyEnv returns the value of the environment variable name on the rendered proxy
// container, or "" when it is not set.
func proxyEnv(t *testing.T, objs []client.Object, name string) string {
	t.Helper()
	deps := objectsOf[*appsv1.Deployment](objs)
	require.Len(t, deps, 1)
	for _, c := range deps[0].Spec.Template.Spec.Containers {
		if c.Name != wellknown.KgatewayContainerName {
			continue
		}
		for _, e := range c.Env {
			if e.Name == name {
				return e.Value
			}
		}
	}
	return ""
}

func TestWriteValidationInputs(t *testing.T) {
	outcome := &BootstrapOverlayOutcome{ConfigMapName: "gw", validationInputs: `{"runtimeLayers":{},"reservedPorts":[19000]}`}
	configMap := func(bootstrap string) []client.Object {
		return []client.Object{&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "gw"},
			Data:       map[string]string{bootstrapConfigKey: bootstrap},
		}}
	}

	// The validation inputs are written to the generated ConfigMap.
	objs := configMap("node: {}")
	require.NoError(t, WriteValidationInputs(objs, outcome))
	assert.Equal(t, outcome.validationInputs, findBootstrapConfigMap(objs).Data[bootstrapoverlay.ValidationKey])

	// A ConfigMap over the API server's size limit fails, and the error says to make
	// the overlay smaller.
	err := WriteValidationInputs(configMap(strings.Repeat("x", maxConfigMapDataSize)), outcome)
	var overlayErr *BootstrapOverlayError
	require.ErrorAs(t, err, &overlayErr)
	assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
	assert.ErrorContains(t, overlayErr, `the generated ConfigMap "gw" would hold`)
	assert.ErrorContains(t, overlayErr, "make the bootstrap overlay smaller")

	// A missing generated ConfigMap is a kgateway defect.
	err = WriteValidationInputs(nil, outcome)
	require.ErrorAs(t, err, &overlayErr)
	assert.ErrorContains(t, overlayErr, "this is a kgateway defect")
}

// servicePorts returns the ports of the rendered Service.
func servicePorts(t *testing.T, objs []client.Object) []int32 {
	t.Helper()
	svcs := objectsOf[*corev1.Service](objs)
	require.Len(t, svcs, 1)
	var out []int32
	for _, p := range svcs[0].Spec.Ports {
		out = append(out, p.Port)
	}
	return out
}

func TestReserveServicePorts(t *testing.T) {
	// service returns a Service with a port, targeting the same port, for each of ports.
	service := func(ports ...int32) []client.Object {
		svc := &corev1.Service{}
		for _, p := range ports {
			svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Port: p, TargetPort: intstr.FromInt32(p)})
		}
		return []client.Object{svc}
	}

	for name, tc := range map[string]struct {
		listenerPorts []int32
		bootstrap     []uint32
		wantPorts     []int32
		wantRemoved   []int32
		wantErr       string
	}{
		"no port is reserved": {
			listenerPorts: []int32{8080, 8443},
			wantPorts:     []int32{8080, 8443},
		},
		"a port the merged bootstrap listens on is left off": {
			listenerPorts: []int32{8080, 8443},
			bootstrap:     []uint32{8443, 19000},
			wantPorts:     []int32{8080},
			wantRemoved:   []int32{8443},
		},
		"bootstrap ports that would empty the Service are an error": {
			listenerPorts: []int32{8443},
			bootstrap:     []uint32{8443},
			wantErr:       "the merged bootstrap listens on every Gateway listener port (8443)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Reserve the ports on a Service that exposes every listener port.
			objs := service(tc.listenerPorts...)
			outcome := &BootstrapOverlayOutcome{BootstrapPorts: tc.bootstrap}
			err := ReserveServicePorts(objs, outcome, tc.listenerPorts)

			// An error names the ports and has reason ValidationFailed.
			if tc.wantErr != "" {
				overlayErr, ok := errors.AsType[*BootstrapOverlayError](err)
				require.True(t, ok, "expected a *BootstrapOverlayError, got %v", err)
				assert.Equal(t, conditions.KgatewayReasonBootstrapValidationFailed, overlayErr.Reason)
				assert.ErrorContains(t, err, tc.wantErr)
				return
			}

			// Otherwise check what is left on the Service, and what the outcome reports.
			require.NoError(t, err)
			assert.Equal(t, tc.wantPorts, servicePorts(t, objs))
			assert.Equal(t, tc.wantRemoved, outcome.RemovedServicePorts)
		})
	}
}

// A serviceOverlay cannot expose a port that the merged bootstrap listens on, however
// it sets the target port.
func TestReserveServicePortsServiceOverlay(t *testing.T) {
	// Render a Gateway with listeners on 8080 and 8443, whose bootstrap overlay adds a
	// static listener on 8443. The serviceOverlay replaces the Service ports, and the
	// deploymentOverlay names the container ports that they target.
	gwp := withOverlay(t, gatewayParams(), `{static_resources: {listeners: [
		{name: user_listener, address: {socket_address: {address: 0.0.0.0, port_value: 8443}}}]}}`)
	gwp.Spec.Kube.ServiceOverlay = &shared.KubernetesResourceOverlay{Spec: &apiextensionsv1.JSON{Raw: []byte(`{"ports": [
		{"$patch": "replace"},
		{"name": "http", "port": 80, "targetPort": 8080},
		{"name": "http-named", "port": 81, "targetPort": "http"},
		{"name": "https", "port": 443, "targetPort": 8443},
		{"name": "https-named", "port": 444, "targetPort": "https"},
		{"name": "https-default", "port": 8443}]}`)}}
	gwp.Spec.Kube.DeploymentOverlay = &shared.KubernetesResourceOverlay{Spec: &apiextensionsv1.JSON{Raw: []byte(
		`{"template": {"spec": {"containers": [{"name": "kgateway-proxy", "ports": [
			{"name": "http", "containerPort": 8080}, {"name": "https", "containerPort": 8443}]}]}}}`)}}
	objs, report, err := bootstrapTestCase{gatewayParams: gwp, listenerPorts: []gwv1.PortNumber{8080, 8443}}.render(t)
	require.NoError(t, err)

	// Only the ports that target 8080 are left. The condition names 8443 once.
	assert.Equal(t, []int32{80, 81}, servicePorts(t, objs))
	assert.Contains(t, bootstrapCondition(t, report).Message, "uses Gateway listener port(s) 8443, so")
}

func TestTargetPort(t *testing.T) {
	dep := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
		{Name: "proxy", Ports: []corev1.ContainerPort{{Name: "dns", ContainerPort: 5353, Protocol: corev1.ProtocolUDP}}},
		{Name: "sidecar", Ports: []corev1.ContainerPort{{Name: "https", ContainerPort: 8443}}},
	}}}}}

	for name, tc := range map[string]struct {
		port corev1.ServicePort
		dep  *appsv1.Deployment
		want int32
	}{
		"numeric":                          {port: corev1.ServicePort{Port: 443, TargetPort: intstr.FromInt32(8443)}, dep: dep, want: 8443},
		"not set":                          {port: corev1.ServicePort{Port: 8443}, dep: dep, want: 8443},
		"empty name":                       {port: corev1.ServicePort{Port: 8443, TargetPort: intstr.FromString("")}, dep: dep, want: 8443},
		"named, with the default protocol": {port: corev1.ServicePort{Port: 443, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromString("https")}, dep: dep, want: 8443},
		"named, with another protocol":     {port: corev1.ServicePort{Port: 53, TargetPort: intstr.FromString("dns")}, dep: dep},
		"named, with no such port":         {port: corev1.ServicePort{Port: 443, TargetPort: intstr.FromString("other")}, dep: dep},
		"named, without a Deployment":      {port: corev1.ServicePort{Port: 443, TargetPort: intstr.FromString("https")}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, targetPort(tc.port, tc.dep))
		})
	}
}

func TestBootstrapOverlaysManagedPaths(t *testing.T) {
	t.Run("applied and reported", func(t *testing.T) {
		// Render a Gateway whose overlay replaces the xDS cluster's connect timeout.
		objs, report, err := bootstrapTestCase{
			gatewayParams: withOverlay(t, gatewayParams(), `{static_resources: {clusters: [{name: xds_cluster, connect_timeout: 9s}]}}`),
		}.render(t)
		require.NoError(t, err)

		// The managed path applies.
		_, bs := renderedBootstrap(t, objs)
		var xdsTimeout int64
		for _, c := range bs.GetStaticResources().GetClusters() {
			if c.GetName() == "xds_cluster" {
				xdsTimeout = c.GetConnectTimeout().GetSeconds()
			}
		}
		assert.Equal(t, int64(9), xdsTimeout)

		// The condition and a Warning event name it.
		cond := bootstrapCondition(t, report)
		assert.Equal(t, metav1.ConditionTrue, cond.Status)
		assert.Equal(t, conditions.KgatewayReasonBootstrapManagedPathsOverridden, cond.Reason)
		assert.Contains(t, cond.Message, "static_resources.clusters[name=xds_cluster] (GatewayParameters default/gw-params)")
		assert.Equal(t, []deployer.ReportEvent{{
			Type:   corev1.EventTypeWarning,
			Reason: conditions.KgatewayReasonBootstrapManagedPathsOverridden,
			Action: applyBootstrapOverlaysAction,
			Note:   "Applied a bootstrap overlay that sets static_resources.clusters[name=xds_cluster] (GatewayParameters default/gw-params), which kgateway manages.",
		}}, report.Events)
	})

	t.Run("none set", func(t *testing.T) {
		// Render a Gateway whose overlay sets no managed path.
		_, report, err := bootstrapTestCase{
			gatewayParams: withOverlay(t, gatewayParams(), `{stats_flush_interval: 10s}`),
		}.render(t)
		require.NoError(t, err)

		// The condition reports a plain apply, with no events.
		assert.Equal(t, conditions.KgatewayReasonBootstrapApplied, bootstrapCondition(t, report).Reason)
		assert.Empty(t, report.Events)
	})
}

func TestBootstrapOverlayEvents(t *testing.T) {
	t.Run("not mounted", func(t *testing.T) {
		// Render a Gateway whose deploymentOverlay mounts another ConfigMap, with overlays
		// that also set a managed path.
		gwp := withOverlay(t, gatewayParams(), `{static_resources: {clusters: [{name: xds_cluster, connect_timeout: 9s}]}}`)
		gwp.Spec.Kube.DeploymentOverlay = &shared.KubernetesResourceOverlay{Spec: &apiextensionsv1.JSON{Raw: []byte(
			`{"template": {"spec": {"volumes": [{"name": "envoy-config", "configMap": {"name": "my-bootstrap"}}]}}}`)}}
		_, report, err := bootstrapTestCase{gatewayParams: gwp}.render(t)
		require.NoError(t, err)

		// The only event repeats the condition's message. The overlays have no other effect.
		cond := bootstrapCondition(t, report)
		assert.Equal(t, []deployer.ReportEvent{{
			Type:   corev1.EventTypeWarning,
			Reason: conditions.KgatewayReasonBootstrapNotMounted,
			Action: applyBootstrapOverlaysAction,
			Note:   cond.Message,
		}}, report.Events)
	})

	t.Run("invalid overlay", func(t *testing.T) {
		// Render a Gateway whose overlay does not parse.
		_, _, err := bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), `{layerd_runtime: {}}`)}.render(t)
		overlayErr, ok := errors.AsType[*BootstrapOverlayError](err)
		require.True(t, ok, "expected a *BootstrapOverlayError, got %v", err)

		// One Warning event holds the error.
		assert.Equal(t, []deployer.ReportEvent{{
			Type:   corev1.EventTypeWarning,
			Reason: conditions.KgatewayReasonBootstrapValidationFailed,
			Action: applyBootstrapOverlaysAction,
			Note:   "Applied no bootstrap overlay: " + overlayErr.Error(),
		}}, overlayErr.Events())
	})
}

func TestBootstrapOverlayManagedPathsMetric(t *testing.T) {
	// Collect metrics for this test only.
	wasActive := metrics.Active()
	metrics.SetActive(true)
	ResetMetrics()
	t.Cleanup(func() {
		ResetMetrics()
		metrics.SetActive(wasActive)
	})
	gw := types.NamespacedName{Namespace: defaultNamespace, Name: "gw"}
	assertSeries := func(t *testing.T, want string) {
		t.Helper()
		expected := "# HELP kgateway_controller_bootstrap_overlay_managed_paths Control-plane-managed bootstrap paths that a Gateway's GatewayParameters bootstrap overlay sets. The value is always 1.\n" +
			"# TYPE kgateway_controller_bootstrap_overlay_managed_paths gauge\n" + want
		if want == "" {
			expected = ""
		}
		require.NoError(t, metricstest.CollectAndCompare(bootstrapOverlayManagedPaths, strings.NewReader(expected),
			"kgateway_controller_bootstrap_overlay_managed_paths"))
	}

	// Overlays that set two managed paths give one series per path.
	_, _, err := bootstrapTestCase{
		gatewayParams: withOverlay(t, gatewayParams(), `{static_resources: {clusters: [{name: xds_cluster}]}, admin: {address: {socket_address: {address: 0.0.0.0, port_value: 19000}}}}`),
	}.render(t)
	require.NoError(t, err)
	assertSeries(t, `kgateway_controller_bootstrap_overlay_managed_paths{name="gw",namespace="default",path="admin.address"} 1
kgateway_controller_bootstrap_overlay_managed_paths{name="gw",namespace="default",path="static_resources.clusters[name=xds_cluster]"} 1
`)

	// When Envoy rejects the merged bootstrap, the metric still reports the managed
	// paths the overlays set. The earlier series are replaced.
	_, _, err = bootstrapTestCase{
		gatewayParams: withOverlay(t, gatewayParams(), `{static_resources: {clusters: [{name: xds_cluster}]}}`),
		validator:     &fakeBootstrapValidator{err: fmt.Errorf("%w: bad", validator.ErrInvalidBootstrap)},
	}.render(t)
	require.Error(t, err)
	assertSeries(t, `kgateway_controller_bootstrap_overlay_managed_paths{name="gw",namespace="default",path="static_resources.clusters[name=xds_cluster]"} 1
`)

	// An invalid overlay leaves the series as they were, since its paths are unknown.
	_, _, err = bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), `{layerd_runtime: {}}`)}.render(t)
	require.Error(t, err)
	assertSeries(t, `kgateway_controller_bootstrap_overlay_managed_paths{name="gw",namespace="default",path="static_resources.clusters[name=xds_cluster]"} 1
`)

	// Overlays that set no managed path remove the Gateway's series.
	_, _, err = bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), `{stats_flush_interval: 10s}`)}.render(t)
	require.NoError(t, err)
	assertSeries(t, "")

	// Removing the overlays, or deleting the Gateway, removes them too.
	_, _, err = bootstrapTestCase{gatewayParams: withOverlay(t, gatewayParams(), `{static_resources: {clusters: [{name: xds_cluster}]}}`)}.render(t)
	require.NoError(t, err)
	_, _, err = bootstrapTestCase{gatewayParams: gatewayParams()}.render(t)
	require.NoError(t, err)
	assertSeries(t, "")
	recordBootstrapOverlayManagedPaths(gw, []bootstrapoverlay.ManagedPath{{Path: "node"}})
	ForgetBootstrapOverlayMetrics(gw)
	assertSeries(t, "")
}

func gatewayParamsSource() bootstrapoverlay.Source {
	return bootstrapoverlay.Source{Namespace: defaultNamespace, Name: gatewayParamsName}
}
