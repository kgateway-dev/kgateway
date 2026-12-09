package trafficpolicy

import (
	"testing"
	"time"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

func TestBuildStringListMatcher(t *testing.T) {
	tests := []struct {
		name      string
		headers   []string
		wantNil   bool
		wantExact []string
	}{
		{
			name:    "nil input returns nil",
			headers: nil,
			wantNil: true,
		},
		{
			name:    "empty slice returns nil",
			headers: []string{},
			wantNil: true,
		},
		{
			name:      "single header",
			headers:   []string{"location"},
			wantExact: []string{"location"},
		},
		{
			name:      "multiple headers produce exact matchers in order",
			headers:   []string{"location", "set-cookie", "www-authenticate"},
			wantExact: []string{"location", "set-cookie", "www-authenticate"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := buildStringListMatcher(tt.headers)
			if tt.wantNil {
				assert.Nil(t, result)
				return
			}
			require.NotNil(t, result)
			require.Len(t, result.Patterns, len(tt.wantExact))
			for i, want := range tt.wantExact {
				assert.Equal(t, want, result.Patterns[i].GetExact())
			}
		})
	}
}

func TestBuildRateLimitFilterShadowMode(t *testing.T) {
	int32Ptr := func(v int32) *int32 { return &v }

	tests := []struct {
		name              string
		percentEnabled    *int32
		percentEnforced   *int32
		wantEnabledUnset  bool
		wantEnabledNum    uint32
		wantEnforcedUnset bool
		wantEnforcedNum   uint32
	}{
		{
			name:              "unset leaves both nil so Envoy falls back to its own default runtime keys",
			percentEnabled:    nil,
			percentEnforced:   nil,
			wantEnabledUnset:  true,
			wantEnforcedUnset: true,
		},
		{
			name:            "shadow mode: fully enabled, not enforced",
			percentEnabled:  int32Ptr(100),
			percentEnforced: int32Ptr(0),
			wantEnabledNum:  100,
			wantEnforcedNum: 0,
		},
		{
			name:            "partial shadow: fully enabled, partially enforced",
			percentEnabled:  int32Ptr(100),
			percentEnforced: int32Ptr(25),
			wantEnabledNum:  100,
			wantEnforcedNum: 25,
		},
		{
			name:            "filter disabled entirely",
			percentEnabled:  int32Ptr(0),
			percentEnforced: int32Ptr(0),
			wantEnabledNum:  0,
			wantEnforcedNum: 0,
		},
		{
			name:              "only enabled set, enforced left to Envoy's default",
			percentEnabled:    int32Ptr(100),
			percentEnforced:   nil,
			wantEnabledNum:    100,
			wantEnforcedUnset: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &kgateway.RateLimitProvider{
				Domain:          "api-gateway",
				FailOpen:        true,
				Timeout:         metav1.Duration{Duration: 100 * time.Millisecond},
				PercentEnabled:  tt.percentEnabled,
				PercentEnforced: tt.percentEnforced,
			}

			got := buildRateLimitFilter("default/full-ratelimit", &envoycorev3.GrpcService{}, provider)

			if tt.wantEnabledUnset {
				assert.Nil(t, got.FilterEnabled,
					"nil PercentEnabled must leave FilterEnabled unset so Envoy consults its own global runtime key default")
			} else {
				require.NotNil(t, got.FilterEnabled)
				assert.Equal(t, "ratelimit.default.full-ratelimit.filter_enabled", got.FilterEnabled.RuntimeKey)
				assert.Equal(t, tt.wantEnabledNum, got.FilterEnabled.DefaultValue.Numerator)
				assert.Equal(t, typev3.FractionalPercent_HUNDRED, got.FilterEnabled.DefaultValue.Denominator)
			}

			if tt.wantEnforcedUnset {
				assert.Nil(t, got.FilterEnforced,
					"nil PercentEnforced must leave FilterEnforced unset so Envoy consults its own global runtime key default")
			} else {
				require.NotNil(t, got.FilterEnforced)
				assert.Equal(t, "ratelimit.default.full-ratelimit.filter_enforced", got.FilterEnforced.RuntimeKey)
				assert.Equal(t, tt.wantEnforcedNum, got.FilterEnforced.DefaultValue.Numerator)
				assert.Equal(t, typev3.FractionalPercent_HUNDRED, got.FilterEnforced.DefaultValue.Denominator)
			}
		})
	}
}

func TestBuildRateLimitFilterRuntimeKeysAreScopedByProviderNotDomain(t *testing.T) {
	int32Ptr := func(v int32) *int32 { return &v }

	// Two distinct GatewayExtensions may legitimately share the same Domain (kgateway does not
	// enforce Domain uniqueness). The runtime key must still be per-provider, otherwise an
	// operator overriding one provider's key at runtime would silently affect the other.
	providerA := &kgateway.RateLimitProvider{
		Domain:          "api-gateway",
		Timeout:         metav1.Duration{Duration: 100 * time.Millisecond},
		PercentEnforced: int32Ptr(25),
	}
	providerB := &kgateway.RateLimitProvider{
		Domain:          "api-gateway",
		Timeout:         metav1.Duration{Duration: 100 * time.Millisecond},
		PercentEnforced: int32Ptr(75),
	}

	filterA := buildRateLimitFilter("default/provider-a", &envoycorev3.GrpcService{}, providerA)
	filterB := buildRateLimitFilter("default/provider-b", &envoycorev3.GrpcService{}, providerB)

	assert.NotEqual(t, filterA.FilterEnforced.RuntimeKey, filterB.FilterEnforced.RuntimeKey,
		"same-domain providers must still get distinct runtime keys so one provider's override can't clobber another's")
}

func TestBuildExtAuthFilterEnabled(t *testing.T) {
	int32Ptr := func(v int32) *int32 { return &v }

	tests := []struct {
		name           string
		percentEnabled *int32
		wantUnset      bool
		wantNum        uint32
	}{
		{
			name:      "unset leaves FilterEnabled nil so Envoy always calls the auth service",
			wantUnset: true,
		},
		{
			name:           "zero skips the auth service for all requests",
			percentEnabled: int32Ptr(0),
			wantNum:        0,
		},
		{
			name:           "partial rollout",
			percentEnabled: int32Ptr(25),
			wantNum:        25,
		},
		{
			name:           "fully enabled",
			percentEnabled: int32Ptr(100),
			wantNum:        100,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildExtAuthFilterEnabled("default/my-extauth", tt.percentEnabled)
			if tt.wantUnset {
				assert.Nil(t, got, "nil PercentEnabled must leave FilterEnabled unset")
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, "ext_authz.default.my-extauth.filter_enabled", got.RuntimeKey)
			require.NotNil(t, got.DefaultValue)
			assert.Equal(t, tt.wantNum, got.DefaultValue.Numerator)
			assert.Equal(t, typev3.FractionalPercent_HUNDRED, got.DefaultValue.Denominator)
		})
	}
}

func TestBuildExtAuthFilterEnabledRuntimeKeysAreScopedByProvider(t *testing.T) {
	percent := int32(50)
	a := buildExtAuthFilterEnabled("default/provider-a", &percent)
	b := buildExtAuthFilterEnabled("other/provider-a", &percent)
	require.NotNil(t, a)
	require.NotNil(t, b)
	assert.Equal(t, "ext_authz.default.provider-a.filter_enabled", a.RuntimeKey)
	assert.Equal(t, "ext_authz.other.provider-a.filter_enabled", b.RuntimeKey)
	assert.NotEqual(t, a.RuntimeKey, b.RuntimeKey,
		"distinct providers must get distinct runtime keys so one provider's override can't clobber another's")
}

func TestGatewayExtensionBuilderExtAuthPercentEnabled(t *testing.T) {
	mock := krttest.NewMock(t, []any{
		ir.NewBackendObjectIR(ir.ObjectSource{Kind: "Service", Namespace: "default", Name: "ext-authz"}, 9000, "", ""),
	})
	col := krttest.GetMockCollection[ir.BackendObjectIR](mock)
	policies := krtcollections.NewPolicyIndex(krtutil.KrtOptions{}, sdk.ContributesPolicies{}, apisettings.Settings{})
	refgrants := krtcollections.NewRefGrantIndex(krttest.GetMockCollection[*gwv1b1.ReferenceGrant](mock), apisettings.ReferenceGrantPermissive)
	backends := krtcollections.NewBackendIndex(krtutil.KrtOptions{}, policies, refgrants)
	backends.AddBackends(schema.GroupKind{Kind: "Service"}, col)
	col.WaitUntilSynced(nil)
	for !backends.HasSynced() {
		time.Sleep(time.Second / 10)
	}
	build := gatewayExtensionBuilder(t.Context(), &collections.CommonCollections{BackendIndex: backends}, nil)

	port := gwv1.PortNumber(9000)
	backendRef := gwv1.BackendRef{BackendObjectReference: gwv1.BackendObjectReference{Name: "ext-authz", Port: &port}}
	percent := int32(10)

	providers := map[string]func(*int32) *kgateway.ExtAuthProvider{
		"grpc": func(p *int32) *kgateway.ExtAuthProvider {
			return &kgateway.ExtAuthProvider{GrpcService: &kgateway.ExtGrpcService{BackendRef: backendRef}, PercentEnabled: p}
		},
		"http": func(p *int32) *kgateway.ExtAuthProvider {
			return &kgateway.ExtAuthProvider{HttpService: &kgateway.ExtHttpService{BackendRef: backendRef}, PercentEnabled: p}
		},
	}

	for kind, newProvider := range providers {
		t.Run(kind, func(t *testing.T) {
			gExt := func(p *int32) ir.GatewayExtension {
				return ir.GatewayExtension{
					ObjectSource: ir.ObjectSource{Group: "gateway.kgateway.dev", Kind: "GatewayExtension", Namespace: "default", Name: "ext-" + kind},
					ExtAuth:      newProvider(p),
				}
			}

			unset := build(krt.TestingDummyContext{}, gExt(nil))
			require.NoError(t, unset.Err)
			require.NotNil(t, unset.ExtAuth)
			assert.Nil(t, unset.ExtAuth.FilterEnabled, "FilterEnabled must stay unset when percentEnabled is not set")
			assert.Nil(t, unset.ExtAuth.DenyAtDisable, "DenyAtDisable must never be set")
			assert.NotNil(t, unset.ExtAuth.FilterEnabledMetadata, "FilterEnabledMetadata must be preserved")

			set := build(krt.TestingDummyContext{}, gExt(&percent))
			require.NoError(t, set.Err)
			require.NotNil(t, set.ExtAuth)
			require.NotNil(t, set.ExtAuth.FilterEnabled)
			assert.Equal(t, "ext_authz.default.ext-"+kind+".filter_enabled", set.ExtAuth.FilterEnabled.RuntimeKey)
			assert.Equal(t, uint32(10), set.ExtAuth.FilterEnabled.DefaultValue.GetNumerator())
			assert.Equal(t, typev3.FractionalPercent_HUNDRED, set.ExtAuth.FilterEnabled.DefaultValue.GetDenominator())
			assert.Nil(t, set.ExtAuth.DenyAtDisable, "DenyAtDisable must never be set; it would break extAuth.disable")
			assert.NotNil(t, set.ExtAuth.FilterEnabledMetadata, "FilterEnabledMetadata must be preserved alongside FilterEnabled")
		})
	}
}

func TestResolveExtHttpServiceSortsHeadersToAdd(t *testing.T) {
	mock := krttest.NewMock(t, []any{
		ir.NewBackendObjectIR(ir.ObjectSource{Kind: "Service", Namespace: "default", Name: "ext-authz"}, 9000, "", ""),
	})
	col := krttest.GetMockCollection[ir.BackendObjectIR](mock)
	policies := krtcollections.NewPolicyIndex(krtutil.KrtOptions{}, sdk.ContributesPolicies{}, apisettings.Settings{})
	refgrants := krtcollections.NewRefGrantIndex(krttest.GetMockCollection[*gwv1b1.ReferenceGrant](mock), apisettings.ReferenceGrantPermissive)
	backends := krtcollections.NewBackendIndex(krtutil.KrtOptions{}, policies, refgrants)
	backends.AddBackends(schema.GroupKind{Kind: "Service"}, col)
	col.WaitUntilSynced(nil)
	for !backends.HasSynced() {
		time.Sleep(time.Second / 10)
	}

	port := gwv1.PortNumber(9000)
	svc := &kgateway.ExtHttpService{
		BackendRef: gwv1.BackendRef{BackendObjectReference: gwv1.BackendObjectReference{Name: "ext-authz", Port: &port}},
		AuthorizationRequest: &kgateway.AuthorizationRequest{HeadersToAdd: map[string]string{
			"x-e": "5", "x-c": "3", "x-a": "1", "x-d": "4", "x-b": "2",
		}},
	}
	src := ir.ObjectSource{Group: "gateway.kgateway.dev", Kind: "GatewayExtension", Namespace: "default", Name: "ext"}
	got, err := ResolveExtHttpService(krt.TestingDummyContext{}, backends, src, svc)
	require.NoError(t, err)
	var keys []string
	for _, h := range got.GetAuthorizationRequest().GetHeadersToAdd() {
		keys = append(keys, h.GetKey()+"="+h.GetValue())
	}
	assert.Equal(t, []string{"x-a=1", "x-b=2", "x-c=3", "x-d=4", "x-e=5"}, keys)
}
