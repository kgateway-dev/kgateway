package routetable

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	apifake "github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

const (
	writerTestTimeout = 10 * time.Second
	writerTestTick    = 20 * time.Millisecond
)

// writerHarness is a Writer on a fake client, with a route table collection the test
// can change.
type writerHarness struct {
	t      *testing.T
	ctx    context.Context
	client apiclient.Client
	tables krt.StaticCollection[ir.GatewayRouteTable]
	writer *Writer
}

// newWriterHarness builds the writer and starts its informers. It does not start the
// writer: the manager does that only on the leader.
func newWriterHarness(t *testing.T, tables []ir.GatewayRouteTable, existing ...client.Object) *writerHarness {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	c := apifake.NewClient(t, existing...)
	krtopts := krtutil.NewKrtOptions(ctx.Done(), nil)
	collection := krt.NewMutableCollection(nil, tables, krtopts.ToOptions("GatewayRouteTables")...)
	writer := NewWriter(c, testInstallNamespace, collection.AsCollection(), krtopts)
	c.RunAndWait(ctx.Done())

	return &writerHarness{t: t, ctx: ctx, client: c, tables: collection, writer: writer}
}

// start runs the writer as the leader would, and waits for it to return when the
// test ends.
func (h *writerHarness) start() {
	ctx, cancel := context.WithCancel(h.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		assert.NoError(h.t, h.writer.Start(ctx))
	}()
	h.t.Cleanup(func() {
		cancel()
		<-done
	})
}

// get reads a record from the API server. It returns nil when the record does not exist.
func (h *writerHarness) get(key types.NamespacedName) *kgateway.RouteTableRecord {
	record, err := h.client.Kgateway().GatewayKgateway().RouteTableRecords(key.Namespace).Get(h.ctx, key.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	require.NoError(h.t, err)
	return record
}

// requireRecord waits until the record in the API server satisfies check.
func (h *writerHarness) requireRecord(key types.NamespacedName, check func(c *assert.CollectT, record *kgateway.RouteTableRecord)) {
	h.t.Helper()
	require.EventuallyWithT(h.t, func(c *assert.CollectT) {
		record := h.get(key)
		if !assert.NotNil(c, record, "record %s must exist", key) {
			return
		}
		check(c, record)
	}, writerTestTimeout, writerTestTick)
}

// requireNoRecord waits until the record is gone from the API server.
func (h *writerHarness) requireNoRecord(key types.NamespacedName) {
	h.t.Helper()
	require.EventuallyWithT(h.t, func(c *assert.CollectT) {
		assert.Nil(c, h.get(key), "record %s must not exist", key)
	}, writerTestTimeout, writerTestTick)
}

// recordKey returns the namespace and name of the record of an HTTPRoute on the test
// Gateway.
func recordKey(namespace, route string) types.NamespacedName {
	return types.NamespacedName{
		Namespace: namespace,
		Name:      recordName(testInstallNamespace, testGateway, httpRouteRef(namespace, route)),
	}
}

// storedRecord returns a record as it would be in the cluster, written by the given
// install for an HTTPRoute that no route table has.
func storedRecord(install, namespace, route string) *kgateway.RouteTableRecord {
	record := &kgateway.RouteTableRecord{
		ObjectMeta: metav1.ObjectMeta{
			Name:      recordName(install, testGateway, httpRouteRef(namespace, route)),
			Namespace: namespace,
		},
		Spec: kgateway.RouteTableRecordSpec{RouteRef: httpRouteReference(namespace, route)},
	}
	if install != "" {
		record.Labels = recordLabels(install)
	}
	return record
}

func TestWriterCreatesRecords(t *testing.T) {
	h := newWriterHarness(t, []ir.GatewayRouteTable{testTable()})
	want := Records(testTable(), testInstallNamespace)

	h.start()

	// Each route of the table gets its record.
	for _, wanted := range want {
		h.requireRecord(client.ObjectKeyFromObject(wanted), func(c *assert.CollectT, record *kgateway.RouteTableRecord) {
			assert.Equal(c, wanted.Labels, record.Labels)
			assert.Equal(c, wanted.OwnerReferences, record.OwnerReferences)
			assert.Equal(c, wanted.Spec, record.Spec)
		})
	}
}

func TestWriterCreatesRecordForNewTable(t *testing.T) {
	h := newWriterHarness(t, nil)
	h.start()

	// A Gateway is translated after the writer started.
	h.tables.UpdateObject(testTable())

	h.requireRecord(recordKey("infra", "parent"), func(*assert.CollectT, *kgateway.RouteTableRecord) {})
	h.requireRecord(recordKey("a", "child"), func(*assert.CollectT, *kgateway.RouteTableRecord) {})
}

func TestWriterUpdatesRecord(t *testing.T) {
	h := newWriterHarness(t, []ir.GatewayRouteTable{testTable()})
	h.start()
	key := recordKey("infra", "parent")
	h.requireRecord(key, func(c *assert.CollectT, record *kgateway.RouteTableRecord) {
		assert.Equal(c, kgateway.RouteTableAction("Forward"), record.Spec.Rules[0].Paths[0].Matches[0].Action)
	})

	// The parent route's match is now shadowed.
	table := testTable()
	table.Routes[0].Matches[0].Action = ir.RouteTableActionShadowed
	table.Routes[0].Matches[0].ShadowedBy = &ir.RouteTableMatchRef{Route: httpRouteRef("b", "earlier")}
	h.tables.UpdateObject(table)

	// The record is updated in place.
	h.requireRecord(key, func(c *assert.CollectT, record *kgateway.RouteTableRecord) {
		match := record.Spec.Rules[0].Paths[0].Matches[0]
		assert.Equal(c, kgateway.RouteTableAction("Shadowed"), match.Action)
		if assert.NotNil(c, match.ShadowedBy) {
			assert.Equal(c, httpRouteReference("b", "earlier"), match.ShadowedBy.Route)
		}
	})
}

func TestWriterRestoresChangedRecord(t *testing.T) {
	h := newWriterHarness(t, []ir.GatewayRouteTable{testTable()})
	h.start()
	key := recordKey("infra", "parent")
	want := Records(testTable(), testInstallNamespace)[0]
	h.requireRecord(key, func(c *assert.CollectT, record *kgateway.RouteTableRecord) {
		assert.Equal(c, want.Spec, record.Spec)
	})

	// Someone else changes the record's spec and removes its owner.
	changed := h.get(key).DeepCopy()
	changed.Spec.Rules = nil
	changed.OwnerReferences = nil
	_, err := h.client.Kgateway().GatewayKgateway().RouteTableRecords(key.Namespace).Update(h.ctx, changed, metav1.UpdateOptions{})
	require.NoError(t, err)

	// The writer puts both back.
	h.requireRecord(key, func(c *assert.CollectT, record *kgateway.RouteTableRecord) {
		assert.Equal(c, want.Spec, record.Spec)
		assert.Equal(c, want.OwnerReferences, record.OwnerReferences)
	})
}

func TestWriterRecreatesDeletedRecord(t *testing.T) {
	h := newWriterHarness(t, []ir.GatewayRouteTable{testTable()})
	h.start()
	key := recordKey("infra", "parent")
	h.requireRecord(key, func(*assert.CollectT, *kgateway.RouteTableRecord) {})

	// Someone else deletes the record.
	err := h.client.Kgateway().GatewayKgateway().RouteTableRecords(key.Namespace).Delete(h.ctx, key.Name, metav1.DeleteOptions{})
	require.NoError(t, err)
	require.Nil(t, h.get(key))

	// The writer creates it again.
	h.requireRecord(key, func(c *assert.CollectT, record *kgateway.RouteTableRecord) {
		assert.NotEmpty(c, record.Spec.Rules)
	})
}

func TestWriterDeletesRecords(t *testing.T) {
	t.Run("of a route that left the table", func(t *testing.T) {
		h := newWriterHarness(t, []ir.GatewayRouteTable{testTable()})
		h.start()
		h.requireRecord(recordKey("infra", "parent"), func(*assert.CollectT, *kgateway.RouteTableRecord) {})
		h.requireRecord(recordKey("a", "child"), func(*assert.CollectT, *kgateway.RouteTableRecord) {})

		// The child route is no longer in the Gateway's table.
		table := testTable()
		table.Routes = table.Routes[:1]
		h.tables.UpdateObject(table)

		// Only the child's record is deleted.
		h.requireNoRecord(recordKey("a", "child"))
		assert.NotNil(t, h.get(recordKey("infra", "parent")))
	})

	t.Run("of a Gateway that has no table any more", func(t *testing.T) {
		h := newWriterHarness(t, []ir.GatewayRouteTable{testTable()})
		h.start()
		h.requireRecord(recordKey("infra", "parent"), func(*assert.CollectT, *kgateway.RouteTableRecord) {})
		h.requireRecord(recordKey("a", "child"), func(*assert.CollectT, *kgateway.RouteTableRecord) {})

		// The Gateway is deleted.
		h.tables.DeleteObject(testTable().ResourceName())

		h.requireNoRecord(recordKey("infra", "parent"))
		h.requireNoRecord(recordKey("a", "child"))
	})
}

func TestWriterDeletesStaleRecordsOnStart(t *testing.T) {
	// The cluster has records from before this controller started:
	// - one of this install for a route that is gone
	// - one of this install for a route that still exists, with an old spec
	// - one of another install
	// - one with no install label
	stale := storedRecord(testInstallNamespace, "infra", "gone")
	outdated := storedRecord(testInstallNamespace, "infra", "parent")
	otherInstall := storedRecord("other-install", "infra", "gone")
	unlabelled := storedRecord("", "infra", "gone")
	unlabelled.Name = "unlabelled"
	h := newWriterHarness(t, []ir.GatewayRouteTable{testTable()}, stale, outdated, otherInstall, unlabelled)
	want := Records(testTable(), testInstallNamespace)[0]
	require.Equal(t, want.Name, outdated.Name)

	h.start()

	// The stale record is deleted and the outdated one is updated.
	h.requireNoRecord(client.ObjectKeyFromObject(stale))
	h.requireRecord(client.ObjectKeyFromObject(outdated), func(c *assert.CollectT, record *kgateway.RouteTableRecord) {
		assert.Equal(c, want.Spec, record.Spec)
		assert.Equal(c, want.OwnerReferences, record.OwnerReferences)
	})

	// Records the install does not own are left alone.
	assert.NotNil(t, h.get(client.ObjectKeyFromObject(otherInstall)))
	assert.NotNil(t, h.get(client.ObjectKeyFromObject(unlabelled)))
}

func TestWriterWritesOnlyAsLeader(t *testing.T) {
	stale := storedRecord(testInstallNamespace, "infra", "gone")
	h := newWriterHarness(t, []ir.GatewayRouteTable{testTable()}, stale)

	// The manager starts the writer only on the leader.
	assert.True(t, h.writer.NeedLeaderElection())

	// Before it is started, the writer creates and deletes nothing, also when the
	// route table changes.
	table := testTable()
	table.Routes = table.Routes[:1]
	h.tables.UpdateObject(table)
	assert.Never(t, func() bool {
		return h.get(recordKey("infra", "parent")) != nil || h.get(client.ObjectKeyFromObject(stale)) == nil
	}, 300*time.Millisecond, writerTestTick)

	// Once this replica is the leader, it writes the current table.
	h.start()
	h.requireRecord(recordKey("infra", "parent"), func(*assert.CollectT, *kgateway.RouteTableRecord) {})
	h.requireNoRecord(client.ObjectKeyFromObject(stale))
	assert.Nil(t, h.get(recordKey("a", "child")))
}

func TestSameRecord(t *testing.T) {
	wanted := Records(testTable(), testInstallNamespace)[0]

	tests := []struct {
		name   string
		change func(existing *kgateway.RouteTableRecord)
		want   bool
	}{
		{name: "unchanged", change: func(*kgateway.RouteTableRecord) {}, want: true},
		{
			name: "fields set by the API server are ignored",
			change: func(existing *kgateway.RouteTableRecord) {
				existing.ResourceVersion = "7"
				existing.UID = "uid"
				existing.Generation = 3
			},
			want: true,
		},
		{
			name: "labels added by someone else are ignored",
			change: func(existing *kgateway.RouteTableRecord) {
				existing.Labels["example.com/team"] = "a"
			},
			want: true,
		},
		{
			name: "empty and missing lists are the same",
			change: func(existing *kgateway.RouteTableRecord) {
				existing.Spec.Rules[0].Paths[0].Chain = []kgateway.RouteTableHop{}
			},
			want: true,
		},
		{
			name: "install label removed",
			change: func(existing *kgateway.RouteTableRecord) {
				delete(existing.Labels, InstallLabel)
			},
			want: false,
		},
		{
			name: "owner removed",
			change: func(existing *kgateway.RouteTableRecord) {
				existing.OwnerReferences = nil
			},
			want: false,
		},
		{
			name: "spec changed",
			change: func(existing *kgateway.RouteTableRecord) {
				existing.Spec.Rules[0].Paths[0].Matches[0].Servers[0].Order = new(int32(9))
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			existing := wanted.DeepCopy()
			tt.change(existing)

			assert.Equal(t, tt.want, sameRecord(existing, wanted))
		})
	}
}
