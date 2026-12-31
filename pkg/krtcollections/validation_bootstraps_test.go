package krtcollections

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoy_service_discovery_v3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/bootstrapoverlay"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/validate"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/xds"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils"
)

const (
	raisedRuntime  = `{"layered_runtime":{"layers":[{"name":"limits","static_layer":{"re2.max_program_size.error_level":1000}}]}}`
	loweredRuntime = `{"layered_runtime":{"layers":[{"name":"limits","static_layer":{"re2.max_program_size.error_level":10}}]}}`
)

// validationSummary holds a Gateway's encoded runtime layers and reserved ports.
// It leaves out the parsed runtime layers.
type validationSummary struct {
	RuntimeLayers string
	ReservedPorts []uint32
}

func summarize(vb *ir.GatewayValidationInputs) *validationSummary {
	if vb == nil {
		return nil
	}
	return &validationSummary{RuntimeLayers: vb.RuntimeLayers.Encoded, ReservedPorts: vb.ReservedPorts}
}

// bootstrapConfigMap returns the generated bootstrap ConfigMap of the Gateway gw, with
// validation inputs for runtime and ports.
func bootstrapConfigMap(t *testing.T, gw, runtime string, ports ...uint32) *corev1.ConfigMap {
	t.Helper()

	data, err := bootstrapoverlay.EncodeValidationInputs(runtime, ports)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name: gw, Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{{APIVersion: gwv1.GroupVersion.String(), Kind: wellknown.GatewayKind, Name: gw}},
		},
		Data: map[string]string{"envoy.yaml": "{}", bootstrapoverlay.ValidationKey: data},
	}
}

func TestGatewayValidation(t *testing.T) {
	g := NewWithT(t)

	// Build the Gateway index over a Gateway with no ConfigMap yet.
	config := getConfig(t)
	config.GatewayClasses = krt.NewStaticCollection(nil, []*gwv1.GatewayClass{{
		ObjectMeta: metav1.ObjectMeta{Name: "envoy"},
		Spec:       gwv1.GatewayClassSpec{ControllerName: gwv1.GatewayController(config.EnvoyControllerName)},
	}}, config.KrtOpts.ToOptions("GatewayClasses")...)
	config.Gateways = krt.NewStaticCollection(nil, []*gwv1.Gateway{testGateway("gw")}, config.KrtOpts.ToOptions("Gateways")...)
	configMaps := krt.NewMutableCollection[*corev1.ConfigMap](nil, nil, config.KrtOpts.ToOptions("ConfigMaps")...)
	config.ConfigMaps = configMaps.AsCollection()
	index := NewGatewayIndex(config)
	g.Expect(index.Gateways.WaitUntilSynced(t.Context().Done())).To(BeTrue())
	g.Expect(index.Validation.WaitUntilSynced(t.Context().Done())).To(BeTrue())
	validation := func() *ir.GatewayValidationInputs {
		gw := index.Gateways.GetKey(ir.ObjectSource{Group: gwv1.GroupName, Kind: wellknown.GatewayKind, Namespace: "default", Name: "gw"}.ResourceName())
		if gw == nil {
			return nil
		}
		return gw.ValidationInputs
	}
	summary := func() *validationSummary { return summarize(validation()) }

	// Without validation inputs, the Gateway validates with Envoy's defaults.
	g.Eventually(func() *GatewayValidation { return index.Validation.GetKey("default/gw") }).ShouldNot(BeNil())
	g.Consistently(validation).Should(BeNil(), "a Gateway without overlays validates with Envoy's defaults")

	// A ConfigMap without the Gateway as owner is not the Gateway's.
	unowned := bootstrapConfigMap(t, "gw", raisedRuntime, 8083, 9000)
	unowned.OwnerReferences = nil
	configMaps.UpdateObject(unowned)
	g.Consistently(validation).Should(BeNil(), "a ConfigMap of no Gateway should not apply")

	// The Gateway's ConfigMap sets the runtime layers and the reserved ports. The
	// parsed runtime layers are kept for validation.
	configMaps.UpdateObject(bootstrapConfigMap(t, "gw", raisedRuntime, 8083, 9000))
	g.Eventually(summary).Should(Equal(&validationSummary{RuntimeLayers: raisedRuntime, ReservedPorts: []uint32{8083, 9000}}))
	g.Expect(validation().RuntimeLayers.Bootstrap.GetLayeredRuntime().GetLayers()).To(HaveLen(1))

	// A copy of the ConfigMap with the same owner and key is ignored, including when its
	// name sorts first.
	saved := bootstrapConfigMap(t, "gw", loweredRuntime, 7000)
	saved.Name = "backup-gw"
	configMaps.UpdateObject(saved)
	g.Consistently(summary).Should(Equal(&validationSummary{RuntimeLayers: raisedRuntime, ReservedPorts: []uint32{8083, 9000}}))

	// New runtime layers replace the old ones. Only the current bootstrap's
	// runtime layers are used.
	configMaps.UpdateObject(bootstrapConfigMap(t, "gw", loweredRuntime, 8083))
	g.Eventually(summary).Should(Equal(&validationSummary{RuntimeLayers: loweredRuntime, ReservedPorts: []uint32{8083}}))

	// When the overlays are removed, the ConfigMap no longer has the key. The Gateway
	// then validates with Envoy's defaults again.
	cm := bootstrapConfigMap(t, "gw", bootstrapoverlay.EmptyRuntimeLayers)
	delete(cm.Data, bootstrapoverlay.ValidationKey)
	configMaps.UpdateObject(cm)
	g.Eventually(validation).Should(BeNil())
}

func TestGatewayValidationEquals(t *testing.T) {
	// Build a value with every compared field set.
	newValidation := func() GatewayValidation {
		return GatewayValidation{
			Gateway: types.NamespacedName{Namespace: "default", Name: "gw"},
			Inputs: &ir.GatewayValidationInputs{
				RuntimeLayers: ir.RuntimeLayers{Encoded: raisedRuntime},
				ReservedPorts: []uint32{9000},
			},
		}
	}

	// Each case changes one field of a second value.
	tests := []struct {
		name   string
		change func(g *GatewayValidation)
		want   bool
	}{
		{name: "same values", change: func(*GatewayValidation) {}, want: true},
		{name: "another Gateway", change: func(g *GatewayValidation) { g.Gateway.Name = "other" }},
		{name: "other runtime layers", change: func(g *GatewayValidation) { g.Inputs.RuntimeLayers.Encoded = loweredRuntime }},
		{name: "another reserved port", change: func(g *GatewayValidation) { g.Inputs.ReservedPorts = []uint32{9001} }},
		{name: "no validation inputs", change: func(g *GatewayValidation) { g.Inputs = nil }},
	}

	// Compare in both directions, so a nil on either side is covered.
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base, changed := newValidation(), newValidation()
			tt.change(&changed)
			assert.Equal(t, tt.want, base.Equals(changed))
			assert.Equal(t, tt.want, changed.Equals(base))
		})
	}

	// Two values without validation inputs are equal.
	withoutInputs := GatewayValidation{Gateway: types.NamespacedName{Namespace: "default", Name: "gw"}}
	assert.True(t, withoutInputs.Equals(withoutInputs), "two values without validation inputs should be equal")
}

func TestCurrentValidationInputs(t *testing.T) {
	gw := types.NamespacedName{Namespace: "default", Name: "gw"}

	// Without the key, Envoy's defaults and the default reserved ports apply.
	assert.Nil(t, currentValidationInputs(gw, &corev1.ConfigMap{Data: map[string]string{"envoy.yaml": "{}"}}))

	// Validation inputs that do not decode give Envoy's defaults and the default
	// reserved ports.
	broken := bootstrapConfigMap(t, "gw", raisedRuntime, 9000)
	broken.Data[bootstrapoverlay.ValidationKey] = "not json"
	assert.Nil(t, currentValidationInputs(gw, broken))

	// Runtime layers that set nothing, with no extra ports, need no validation
	// inputs.
	assert.Nil(t, currentValidationInputs(gw, bootstrapConfigMap(t, "gw", bootstrapoverlay.EmptyRuntimeLayers)))

	// Reserved ports alone still apply.
	assert.Equal(t, &ir.GatewayValidationInputs{ReservedPorts: []uint32{9000}},
		currentValidationInputs(gw, bootstrapConfigMap(t, "gw", bootstrapoverlay.EmptyRuntimeLayers, 9000)))

	// Runtime layers that do not parse are replaced with Envoy's defaults. The ports
	// still apply.
	assert.Equal(t, &ir.GatewayValidationInputs{ReservedPorts: []uint32{9000}},
		currentValidationInputs(gw, bootstrapConfigMap(t, "gw", `{"layered_runtim":{}}`, 9000)))
}

// The generated ConfigMap's name is truncated when the Gateway's name is longer than a
// label value can be.
func TestGatewayValidationLongName(t *testing.T) {
	// Create the ConfigMap that the deployer generates for the Gateway.
	name := strings.Repeat("g", 70)
	cm := bootstrapConfigMap(t, name, raisedRuntime, 9000)
	cm.Name = kubeutils.SafeGatewayLabelValue(name)
	require.NotEqual(t, name, cm.Name)

	// The Gateway's validation inputs come from it.
	gateways := krt.NewStaticCollection(nil, []gatewaySpec{{gw: testGateway(name)}})
	validation := newGatewayValidation(gateways, krt.NewStaticCollection(nil, []*corev1.ConfigMap{cm}), krtutil.KrtOptions{})
	require.True(t, validation.WaitUntilSynced(t.Context().Done()))
	got := validation.GetKey("default/" + name)
	require.NotNil(t, got)
	assert.Equal(t, &validationSummary{RuntimeLayers: raisedRuntime, ReservedPorts: []uint32{9000}}, summarize(got.Inputs))
}

// nodeWithValidation returns a proxy's node with the role of the Gateway gw. When
// runtime is not nil, its metadata holds the validation summary that the deployer
// writes into a merged bootstrap with the runtime layers *runtime and ports.
func nodeWithValidation(pod string, runtime *string, ports ...uint32) *envoycorev3.Node {
	role := wellknown.GatewayApiProxyValue + "~default~gw"
	bs := &envoybootstrapv3.Bootstrap{Node: &envoycorev3.Node{
		Id:       pod + ".default",
		Metadata: &structpb.Struct{Fields: map[string]*structpb.Value{xds.RoleKey: structpb.NewStringValue(role)}},
	}}
	if runtime != nil {
		bootstrapoverlay.SetNodeValidation(bs, *runtime, ports)
	}
	return bs.Node
}

// A client's first snapshot is held until the Gateway's runtime layers match the
// ones its proxy started with. So the digest a proxy reports must match the digest of
// the runtime layers the translator reads from the ConfigMap key.
func TestPodValidationInputsMatchGateway(t *testing.T) {
	gw := types.NamespacedName{Namespace: "default", Name: "gw"}
	tests := map[string]struct {
		runtime *string
		ports   []uint32
		want    *ir.PodValidationInputs
	}{
		"a proxy that reports no validation inputs runs Envoy's defaults": {
			want: &ir.PodValidationInputs{Ports: validate.DefaultReservedPorts()},
		},
		"merged runtime layers": {
			runtime: new(raisedRuntime),
			ports:   []uint32{9000, 8083},
			want:    &ir.PodValidationInputs{RuntimeLayersDigest: bootstrapoverlay.RuntimeLayersDigest(raisedRuntime), Ports: []uint32{8083, 9000}},
		},
		"runtime layers that set nothing are Envoy's defaults": {
			runtime: new(bootstrapoverlay.EmptyRuntimeLayers),
			ports:   []uint32{8083},
			want:    &ir.PodValidationInputs{Ports: []uint32{8083}},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			// Read the proxy's validation inputs as the client does.
			got := podValidationInputsFromNode(nodeWithValidation("gw-a", tc.runtime, tc.ports...))
			assert.Equal(t, tc.want, got)

			// The ConfigMap key with the same runtime layers gives the same digest.
			if tc.runtime == nil {
				return
			}
			cm := bootstrapConfigMap(t, "gw", *tc.runtime, tc.ports...)
			current := currentValidationInputs(gw, cm).GetRuntimeLayers().Encoded
			assert.Equal(t, tc.want.RuntimeLayersDigest, bootstrapoverlay.RuntimeLayersDigest(current),
				"the digest of the runtime layers the Gateway is validated with")
		})
	}
}

// A summary in the node metadata that does not decode gives Envoy's defaults on the
// default ports.
func TestPodValidationInputsFromBrokenNode(t *testing.T) {
	node := nodeWithValidation("gw-a", nil)
	node.Metadata.Fields[bootstrapoverlay.NodeValidationKey] = structpb.NewStringValue("not a struct")
	assert.Equal(t, defaultPodValidationInputs(), podValidationInputsFromNode(node))
}

// The client uses the validation inputs that its proxy reports:
//   - A proxy that reports none gives Envoy's defaults.
//   - Without pod locality, the client has no validation inputs.
func TestUniqueClientValidationInputs(t *testing.T) {
	t.Cleanup(SetXdsFirstConnectDelayForTest(0))
	pod := LocalityPod{Named: krt.Named{Name: "gw-a", Namespace: "default"}, AugmentedLabels: map[string]string{"pod-template-hash": "a"}}
	tests := map[string]struct {
		podLocality bool
		runtime     *string
		want        *ir.PodValidationInputs
	}{
		"a proxy that reports no validation inputs has Envoy's defaults": {
			podLocality: true,
			want:        &ir.PodValidationInputs{Ports: validate.DefaultReservedPorts()},
		},
		"a proxy with an overlay has its bootstrap": {
			podLocality: true,
			runtime:     new(raisedRuntime),
			want:        &ir.PodValidationInputs{RuntimeLayersDigest: bootstrapoverlay.RuntimeLayersDigest(raisedRuntime), Ports: []uint32{8083}},
		},
		"a client without pod locality has none": {
			runtime: new(raisedRuntime),
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			// Connect a client, with pod locality when the case asks for it.
			ctx := context.Background()
			var pods krt.Collection[LocalityPod]
			if tc.podLocality {
				pods = krt.NewStaticCollection(nil, []LocalityPod{pod})
			}
			cb, builder, _ := NewUniquelyConnectedClients(false)
			clients := builder(ctx, krtutil.KrtOptions{}, pods)
			clients.WaitUntilSynced(ctx.Done())
			request := &envoy_service_discovery_v3.DiscoveryRequest{Node: nodeWithValidation("gw-a", tc.runtime, 8083)}
			require.NoError(t, cb.OnStreamRequest(1, request))

			// The client holds the proxy's validation inputs.
			require.Eventually(t, func() bool { return len(clients.List()) == 1 }, time.Second, 10*time.Millisecond)
			assert.Equal(t, tc.want, clients.List()[0].ValidationInputs)
		})
	}
}

// Two pods of one ReplicaSet on one node have the same labels, so they share a client
// unless their proxies report different validation inputs.
func TestUniqueClientKeyedByValidationInputs(t *testing.T) {
	t.Cleanup(SetXdsFirstConnectDelayForTest(0))
	labels := map[string]string{"pod-template-hash": "a"}
	pods := []LocalityPod{
		{Named: krt.Named{Name: "gw-a", Namespace: "default"}, AugmentedLabels: labels},
		{Named: krt.Named{Name: "gw-b", Namespace: "default"}, AugmentedLabels: labels},
	}
	role := wellknown.GatewayApiProxyValue + "~default~gw"
	unkeyed := ir.NewUniquelyConnectedClient(role, "default", labels, ir.PodLocality{}).ResourceName()

	// proxy is the validation summary that one proxy reports. A nil runtime reports
	// no summary.
	type proxy struct {
		runtime *string
		ports   []uint32
	}
	tests := map[string]struct {
		a, b        proxy
		wantClients int
	}{
		"proxies with the same bootstrap share a client": {
			a:           proxy{runtime: new(raisedRuntime), ports: []uint32{8083}},
			b:           proxy{runtime: new(raisedRuntime), ports: []uint32{8083}},
			wantClients: 1,
		},
		"proxies with different runtime layers get separate clients": {
			a:           proxy{runtime: new(raisedRuntime), ports: []uint32{8083}},
			b:           proxy{runtime: new(bootstrapoverlay.EmptyRuntimeLayers), ports: []uint32{8083}},
			wantClients: 2,
		},
		"proxies with different ports get separate clients": {
			a:           proxy{runtime: new(raisedRuntime), ports: []uint32{8083}},
			b:           proxy{runtime: new(raisedRuntime), ports: []uint32{8084}},
			wantClients: 2,
		},
		"a proxy that reports no summary and one with an overlay get separate clients": {
			a:           proxy{},
			b:           proxy{runtime: new(raisedRuntime), ports: []uint32{8083}},
			wantClients: 2,
		},
		"a summary with Envoy's defaults shares the client of a proxy without one": {
			a:           proxy{},
			b:           proxy{runtime: new(bootstrapoverlay.EmptyRuntimeLayers), ports: validate.DefaultReservedPorts()},
			wantClients: 1,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			// Connect one stream from each pod.
			ctx := context.Background()
			cb, builder, _ := NewUniquelyConnectedClients(false)
			clients := builder(ctx, krtutil.KrtOptions{}, krt.NewStaticCollection(nil, pods))
			clients.WaitUntilSynced(ctx.Done())
			nodeA := func() *envoycorev3.Node { return nodeWithValidation("gw-a", tc.a.runtime, tc.a.ports...) }
			nodeB := func() *envoycorev3.Node { return nodeWithValidation("gw-b", tc.b.runtime, tc.b.ports...) }
			require.NoError(t, cb.OnStreamRequest(1, &envoy_service_discovery_v3.DiscoveryRequest{Node: nodeA()}))
			require.NoError(t, cb.OnStreamRequest(2, &envoy_service_discovery_v3.DiscoveryRequest{Node: nodeB()}))

			// Check how many clients the two streams make, and their keys. A client with
			// Envoy's defaults keeps the key it has without bootstrap overlays. Any
			// other key ends with the hash of the client's validation inputs.
			require.Eventually(t, func() bool { return len(clients.List()) == tc.wantClients }, time.Second, 10*time.Millisecond)
			for _, c := range clients.List() {
				want := unkeyed
				if !c.ValidationInputs.Equals(defaultPodValidationInputs()) {
					want = fmt.Sprintf("%s~%d", unkeyed, c.ValidationInputs.Hash())
				}
				assert.Equal(t, want, c.ResourceName(), "the client key")
			}

			// A later request on each stream derives the same key, so neither stream is
			// closed.
			require.NoError(t, cb.OnStreamRequest(1, &envoy_service_discovery_v3.DiscoveryRequest{Node: nodeA()}), "a later request on the first stream")
			require.NoError(t, cb.OnStreamRequest(2, &envoy_service_discovery_v3.DiscoveryRequest{Node: nodeB()}), "a later request on the second stream")
		})
	}
}
