package deployer

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// staticValues is a HelmValuesGenerator that always returns the same values.
type staticValues map[string]any

func (v staticValues) GetValues(context.Context, client.Object) (map[string]any, error) {
	return v, nil
}

func (v staticValues) GetCacheSyncHandlers() []cache.InformerSynced {
	return nil
}

// TestGetObjsToDeployRejectsOtherNamespaces checks that a rendered object naming a
// namespace other than the release namespace fails the render instead of being deployed.
func TestGetObjsToDeployRejectsOtherNamespaces(t *testing.T) {
	const template = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: test\n" +
		"{{- with .Values.namespace }}\n  namespace: {{ . }}\n{{- end }}\n"
	testChart := &chart.Chart{
		Metadata:  &chart.Metadata{APIVersion: chart.APIVersionV2, Name: "test", Version: "0.1.0"},
		Templates: []*chart.File{{Name: "templates/configmap.yaml", Data: []byte(template)}},
	}
	gw := &gwv1.Gateway{ObjectMeta: metav1.ObjectMeta{Name: "gw", Namespace: "default"}}

	tests := []struct {
		name      string
		namespace string
		wantErr   string
	}{
		{name: "namespace left empty"},
		{name: "release namespace", namespace: "default"},
		{name: "other namespace", namespace: "other", wantErr: `rendered ConfigMap other/test is outside the release namespace "default"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := NewDeployer("test", runtime.NewScheme(), nil, testChart, staticValues{"namespace": tt.namespace},
				func(client.Object) (string, string) { return "test", "default" })

			objs, err := d.GetObjsToDeploy(t.Context(), gw)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Nil(t, objs, "no objects should be returned for a rejected render")
				return
			}
			require.NoError(t, err)
			require.Len(t, objs, 1, "the chart should render the ConfigMap")
		})
	}
}
