package backendconfigpolicy

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apiannotations "github.com/kgateway-dev/kgateway/v2/api/annotations"
	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	apifake "github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

func runBackendConfigPolicyPlugin(t *testing.T, policies ...*kgateway.BackendConfigPolicy) ([]ir.PolicyWrapper, pluginsdk.PolicyPlugin) {
	t.Helper()
	ctx := t.Context()
	objs := make([]client.Object, 0, len(policies))
	for _, p := range policies {
		objs = append(objs, p)
	}
	fakeClient := apifake.NewClient(t, objs...)
	commoncol, err := collections.NewCommonCollections(
		ctx,
		krtutil.NewKrtOptions(ctx.Done(), nil),
		fakeClient,
		wellknown.DefaultGatewayControllerName,
		apisettings.Settings{},
	)
	require.NoError(t, err)
	plugin := NewPlugin(ctx, commoncol, nil)
	policyPlugin := plugin.ContributesPolicies[wellknown.BackendConfigPolicyGVK.GroupKind()]
	fakeClient.RunAndWait(ctx.Done())
	require.True(t, policyPlugin.Policies.WaitUntilSynced(ctx.Done()), "policy collection should sync")
	return policyPlugin.Policies.List(), policyPlugin
}

func policyAttFromWrapper(w ir.PolicyWrapper) ir.PolicyAtt {
	return ir.PolicyAtt{
		GroupKind: schema.GroupKind{Group: w.Group, Kind: w.Kind},
		PolicyRef: &ir.AttachedPolicyRef{
			Group:     w.Group,
			Kind:      w.Kind,
			Namespace: w.Namespace,
			Name:      w.Name,
		},
		PolicyIr:         w.PolicyIR,
		PrecedenceWeight: w.PrecedenceWeight,
		Errors:           w.Errors,
	}
}

func TestBackendConfigPolicyPrecedenceWeightAnnotation(t *testing.T) {
	t.Run("annotation sets policy precedence weight", func(t *testing.T) {
		wrappers, _ := runBackendConfigPolicyPlugin(t, &kgateway.BackendConfigPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "weighted",
				Namespace: "default",
				Annotations: map[string]string{
					apiannotations.PolicyPrecedenceWeight: "100",
				},
			},
		})
		require.Len(t, wrappers, 1)
		assert.Equal(t, int32(100), wrappers[0].PrecedenceWeight)
	})

	t.Run("higher weight newer policy wins merge conflict", func(t *testing.T) {
		wrappers, policyPlugin := runBackendConfigPolicyPlugin(t,
			&kgateway.BackendConfigPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "platform-default",
					Namespace:         "default",
					CreationTimestamp: metav1.NewTime(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)),
					Annotations: map[string]string{
						apiannotations.PolicyPrecedenceWeight: "0",
					},
				},
				Spec: kgateway.BackendConfigPolicySpec{
					ConnectTimeout: new(metav1.Duration{Duration: 5 * time.Second}),
				},
			},
			&kgateway.BackendConfigPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "backend-override",
					Namespace:         "default",
					CreationTimestamp: metav1.NewTime(time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC)),
					Annotations: map[string]string{
						apiannotations.PolicyPrecedenceWeight: "100",
					},
				},
				Spec: kgateway.BackendConfigPolicySpec{
					ConnectTimeout: new(metav1.Duration{Duration: 1 * time.Second}),
				},
			},
		)
		require.Len(t, wrappers, 2)

		atts := make([]ir.PolicyAtt, 0, len(wrappers))
		for _, w := range wrappers {
			atts = append(atts, policyAttFromWrapper(w))
		}
		merged := policyPlugin.MergePolicies(atts)
		mergedIR, ok := merged.PolicyIr.(*BackendConfigPolicyIR)
		require.True(t, ok)
		assert.Equal(t, 1*time.Second, mergedIR.connectTimeout.AsDuration(),
			"the newer policy with higher kgateway.dev/policy-weight must win the connectTimeout conflict")
	})

	t.Run("invalid annotation is reported", func(t *testing.T) {
		wrappers, _ := runBackendConfigPolicyPlugin(t, &kgateway.BackendConfigPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "invalid-weight",
				Namespace: "default",
				Annotations: map[string]string{
					apiannotations.PolicyPrecedenceWeight: "not-an-int",
				},
			},
		})
		require.Len(t, wrappers, 1)
		assert.Equal(t, int32(0), wrappers[0].PrecedenceWeight)
		var errText strings.Builder
		for _, err := range wrappers[0].Errors {
			errText.WriteString(err.Error())
			errText.WriteByte('\n')
		}
		assert.Contains(t, errText.String(), apiannotations.PolicyPrecedenceWeight,
			"invalid policy-weight annotation should be surfaced as a policy error")
	})
}
