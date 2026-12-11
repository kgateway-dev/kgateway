package admin_test

import (
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/admin"
)

func TestSnapshotResponseDataMarshalJSONString(t *testing.T) {
	// TODO(tim): these tests are brittle and coupled to K8s serialization internals. we should
	// refactor to test semantic equality (unmarshal and compare structs) rather than exact JSON
	// string matching since this is an internal only API.
	tests := []struct {
		name     string
		response admin.SnapshotResponseData
		expected string
	}{
		{
			name: "successful response can be formatted as json",
			response: admin.SnapshotResponseData{
				Data:  "my data",
				Error: nil,
			},
			expected: `{"data":"my data","error":""}`,
		},
		{
			name: "errored response can be formatted as json",
			response: admin.SnapshotResponseData{
				Data:  "",
				Error: errors.New("one error"),
			},
			expected: `{"data":"","error":"one error"}`,
		},
		{
			name: "CR list can be formatted as json",
			response: admin.SnapshotResponseData{
				Data: []corev1.Namespace{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "name",
							Namespace: "namespace",
							ManagedFields: []metav1.ManagedFieldsEntry{{
								Manager: "manager",
							}},
						},
						TypeMeta: metav1.TypeMeta{
							Kind:       "kind",
							APIVersion: "version",
						},
					},
				},
				Error: nil,
			},
			expected: `{"data":[{"kind":"kind","apiVersion":"version","metadata":{"name":"name","namespace":"namespace","managedFields":[{"manager":"manager"}]},"spec":{},"status":{}}],"error":""}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			responseStr := tt.response.MarshalJSONString()
			g.Expect(responseStr).To(MatchJSON(tt.expected))
		})
	}
}
