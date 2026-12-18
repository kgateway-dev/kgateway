package metrics_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kgateway-dev/kgateway/v2/api/annotations"
	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	apifake "github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/backendconfigpolicy"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/trafficpolicy"
	translatormetrics "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/metrics"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/metrics"
	"github.com/kgateway-dev/kgateway/v2/pkg/metrics/metricstest"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

func TestPolicyTranslationMetrics(t *testing.T) {
	translatormetrics.ResetMetrics()
	ctx := t.Context()
	valid := metav1.ObjectMeta{Name: "valid", Namespace: "default"}
	invalid := metav1.ObjectMeta{Name: "invalid", Namespace: "default"}
	client := apifake.NewClient(t,
		&kgateway.BackendConfigPolicy{ObjectMeta: valid},
		&kgateway.BackendConfigPolicy{
			ObjectMeta: invalid,
			Spec: kgateway.BackendConfigPolicySpec{
				DNS: &kgateway.DNS{LookupFamily: new(kgateway.DnsLookupFamily("unknown"))},
			},
		},
		&kgateway.TrafficPolicy{ObjectMeta: valid},
		&kgateway.TrafficPolicy{ObjectMeta: metav1.ObjectMeta{
			Name: invalid.Name, Namespace: invalid.Namespace,
			Annotations: map[string]string{annotations.PolicyPrecedenceWeight: "invalid"},
		}},
	)
	common, err := collections.NewCommonCollections(ctx, krtutil.NewKrtOptions(ctx.Done(), nil),
		client, wellknown.DefaultGatewayControllerName, apisettings.Settings{})
	require.NoError(t, err)
	backend := backendconfigpolicy.NewPlugin(ctx, common, nil)
	traffic := trafficpolicy.NewPlugin(ctx, common, "", nil)
	client.RunAndWait(ctx.Done())
	require.Eventually(t, func() bool {
		return backend.HasSynced() && traffic.HasSynced()
	}, 10*time.Second, 10*time.Millisecond)

	gathered := metricstest.MustGatherMetrics(t)
	for _, kind := range []string{"BackendConfigPolicy", "TrafficPolicy"} {
		for name, result := range map[string]string{"valid": "success", "invalid": "error"} {
			labels := []metrics.Label{
				{Name: "name", Value: name},
				{Name: "namespace", Value: "default"},
				{Name: "translator", Value: kind},
			}
			gathered.AssertMetricsLabelsInclude("kgateway_translator_translation_duration_seconds", [][]metrics.Label{labels})
			count := gathered.MustGetMetricValueByLabels("kgateway_translator_translations_total",
				append(labels, metrics.Label{Name: "result", Value: result}))
			require.Equal(t, float64(1), count, "%s %s translations", kind, result)
		}
	}
}
