package serviceentry

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	networking "istio.io/api/networking/v1alpha3"
	networkingclient "istio.io/client-go/pkg/apis/networking/v1"
	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
)

func TestSelectedWorkloadsUsesMergedWorkloadEntryLabels(t *testing.T) {
	se := newTestServiceEntry("ratings-v2", "ratings-v2.mesh.internal", nil)
	se.Spec.WorkloadSelector = &networking.WorkloadSelector{
		Labels: map[string]string{"app": "ratings", "version": "v2"},
	}
	// labels exist only in spec, so selection must use the merged label set
	we := &networkingclient.WorkloadEntry{
		ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: "default"},
		Spec: networking.WorkloadEntry{
			Address: "10.10.0.2",
			Labels:  map[string]string{"app": "ratings", "version": "v2"},
		},
	}

	ses := krt.NewStaticCollection[*networkingclient.ServiceEntry](nil, []*networkingclient.ServiceEntry{se})
	selectors := krt.NewCollection(ses, func(_ krt.HandlerContext, s *networkingclient.ServiceEntry) *seSelector {
		return &seSelector{ServiceEntry: s}
	})
	wes := krt.NewStaticCollection[*networkingclient.WorkloadEntry](nil, []*networkingclient.WorkloadEntry{we})
	pods := krt.NewStaticCollection[krtcollections.LocalityPod](nil, nil)
	netw := krt.NewStatic[string](nil, true)

	workloads, _ := selectedWorkloads(selectors, wes, pods, netw, nil, nil, nil)
	workloads.WaitUntilSynced(context.Background().Done())

	got := workloads.List()
	require.Len(t, got, 1, "WorkloadEntry with matching spec.labels should be selected")
	assert.Equal(t, []string{"10.10.0.2"}, got[0].Addresses)
}
