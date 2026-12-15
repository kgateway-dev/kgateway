package trafficpolicy

import (
	"testing"
	"time"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoycompositev3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/composite/v3"
	envoy_ext_authz_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	envoyextprocv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"
	"sigs.k8s.io/yaml"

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

func TestGatewayExtensionGrpcServiceInitialMetadata(t *testing.T) {
	mock := krttest.NewMock(t, []any{
		ir.NewBackendObjectIR(ir.ObjectSource{Kind: "Service", Namespace: "default", Name: "ext-svc"}, 9000, "", ""),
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
	commoncol := &collections.CommonCollections{BackendIndex: backends}

	tests := []struct {
		name      string
		yaml      string
		grpcSvc   func(*testing.T, *TrafficPolicyGatewayExtensionIR) *envoycorev3.GrpcService
		wantPairs []string
	}{
		{
			name: "extAuth",
			yaml: `
apiVersion: gateway.kgateway.dev/v1alpha1
kind: GatewayExtension
metadata:
  name: ext-auth
  namespace: default
spec:
  extAuth:
    grpcService:
      backendRef:
        name: ext-svc
        port: 9000
      initialMetadata:
        - key: user-agent
          value: kgateway
        - key: x-empty
`,
			grpcSvc: func(t *testing.T, out *TrafficPolicyGatewayExtensionIR) *envoycorev3.GrpcService {
				t.Helper()
				require.NotNil(t, out.ExtAuth)
				svc, ok := out.ExtAuth.GetServices().(*envoy_ext_authz_v3.ExtAuthz_GrpcService)
				require.True(t, ok)
				return svc.GrpcService
			},
			wantPairs: []string{"user-agent=kgateway", "x-empty="},
		},
		{
			name: "extProc",
			yaml: `
apiVersion: gateway.kgateway.dev/v1alpha1
kind: GatewayExtension
metadata:
  name: ext-proc
  namespace: default
spec:
  extProc:
    grpcService:
      backendRef:
        name: ext-svc
        port: 9000
      initialMetadata:
        - key: user-agent
          value: kgateway
        - key: x-empty
`,
			grpcSvc: func(t *testing.T, out *TrafficPolicyGatewayExtensionIR) *envoycorev3.GrpcService {
				t.Helper()
				require.NotNil(t, out.ExtProc)
				matchers := out.ExtProc.GetXdsMatcher().GetMatcherList().GetMatchers()
				require.Len(t, matchers, 1)
				action := matchers[0].GetOnMatch().GetAction().GetTypedConfig()
				require.NotNil(t, action)
				var execute envoycompositev3.ExecuteFilterAction
				require.NoError(t, action.UnmarshalTo(&execute))
				var extProc envoyextprocv3.ExternalProcessor
				require.NoError(t, execute.GetTypedConfig().GetTypedConfig().UnmarshalTo(&extProc))
				return extProc.GetGrpcService()
			},
			wantPairs: []string{"user-agent=kgateway", "x-empty="},
		},
		{
			name: "rateLimit",
			yaml: `
apiVersion: gateway.kgateway.dev/v1alpha1
kind: GatewayExtension
metadata:
  name: rate-limit
  namespace: default
spec:
  rateLimit:
    domain: test-domain
    grpcService:
      backendRef:
        name: ext-svc
        port: 9000
      initialMetadata:
        - key: user-agent
          value: kgateway
        - key: x-empty
`,
			grpcSvc: func(t *testing.T, out *TrafficPolicyGatewayExtensionIR) *envoycorev3.GrpcService {
				t.Helper()
				require.NotNil(t, out.RateLimit)
				return out.RateLimit.GetRateLimitService().GetGrpcService()
			},
			wantPairs: []string{"user-agent=kgateway", "x-empty="},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cr kgateway.GatewayExtension
			require.NoError(t, yaml.Unmarshal([]byte(tt.yaml), &cr))
			gExt := ir.GatewayExtension{
				ObjectSource: ir.ObjectSource{
					Group:     "gateway.kgateway.dev",
					Kind:      "GatewayExtension",
					Namespace: cr.Namespace,
					Name:      cr.Name,
				},
				ExtAuth:   cr.Spec.ExtAuth,
				ExtProc:   cr.Spec.ExtProc,
				RateLimit: cr.Spec.RateLimit,
				JWT:       cr.Spec.JWT,
				OAuth2:    cr.Spec.OAuth2,
			}

			out := gatewayExtensionBuilder(commoncol, nil)(krt.TestingDummyContext{}, gExt)
			require.NoError(t, out.Err)
			gotSvc := tt.grpcSvc(t, out)
			require.NotNil(t, gotSvc)

			var gotPairs []string
			for _, md := range gotSvc.GetInitialMetadata() {
				gotPairs = append(gotPairs, md.GetKey()+"="+md.GetValue())
			}
			assert.Equal(t, tt.wantPairs, gotPairs)
		})
	}
}
