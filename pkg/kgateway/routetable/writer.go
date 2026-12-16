package routetable

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"time"

	"golang.org/x/time/rate"
	"istio.io/istio/pkg/kube"
	"istio.io/istio/pkg/kube/controllers"
	"istio.io/istio/pkg/kube/kclient"
	"istio.io/istio/pkg/kube/krt"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/logging"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

var (
	logger = logging.New("routetable")

	_ manager.LeaderElectionRunnable = (*Writer)(nil)
)

// Writer keeps the RouteTableRecord objects in the cluster equal to the route tables
// the translator recorded. It writes only while this replica is the leader.
type Writer struct {
	installNamespace string
	client           kclient.Client[*kgateway.RouteTableRecord]
	records          krt.Collection[record]
	queue            controllers.Queue
}

// record is a RouteTableRecord that should exist in the cluster.
type record struct {
	// +noKrtEquals digest is compared instead
	obj *kgateway.RouteTableRecord
	// digest is a hash of obj.
	digest string
}

func (r record) ResourceName() string {
	return types.NamespacedName{Namespace: r.obj.Namespace, Name: r.obj.Name}.String()
}

func (r record) Equals(other record) bool {
	return r.digest == other.digest
}

func newRecord(obj *kgateway.RouteTableRecord) record {
	// Marshalling a generated API type does not fail.
	data, _ := json.Marshal(obj)
	sum := sha256.Sum256(data)
	return record{obj: obj, digest: hex.EncodeToString(sum[:])}
}

// NewWriter returns a writer for the records of the given route tables.
// installNamespace is the namespace of this controller. It is written to the install
// label, and the writer reads and deletes only records that have it.
func NewWriter(
	client apiclient.Client,
	installNamespace string,
	tables krt.Collection[ir.GatewayRouteTable],
	krtopts krtutil.KrtOptions,
) *Writer {
	w := &Writer{
		installNamespace: installNamespace,
		client: kclient.NewFilteredDelayed[*kgateway.RouteTableRecord](client, wellknown.RouteTableRecordGVR, kclient.Filter{
			ObjectFilter:  client.ObjectFilter(),
			LabelSelector: InstallLabel + "=" + installNamespace,
		}),
	}
	w.records = krt.NewManyCollection(tables, func(_ krt.HandlerContext, table ir.GatewayRouteTable) []record {
		var records []record
		for _, obj := range Records(table, installNamespace) {
			records = append(records, newRecord(obj))
		}
		return records
	}, krtopts.ToOptions("RouteTableRecords")...)

	// Retry a failed write with a per-record backoff, and cap the overall retry rate.
	rateLimiter := workqueue.NewTypedMaxOfRateLimiter(
		workqueue.NewTypedItemExponentialFailureRateLimiter[any](500*time.Millisecond, 10*time.Second),
		&workqueue.TypedBucketRateLimiter[any]{Limiter: rate.NewLimiter(rate.Limit(10), 100)},
	)
	w.queue = controllers.NewQueue("RouteTableRecords",
		controllers.WithReconciler(w.reconcile),
		controllers.WithMaxAttempts(math.MaxInt),
		controllers.WithRateLimiter(rateLimiter),
	)
	return w
}

// NeedLeaderElection makes the manager start the writer only on the leader.
func (w *Writer) NeedLeaderElection() bool {
	return true
}

// Start writes records until ctx is cancelled.
func (w *Writer) Start(ctx context.Context) error {
	logger.Info("starting route table record writer", "install", w.installNamespace)
	if !kube.WaitForCacheSync("route table records", ctx.Done(), w.client.HasSynced, w.records.HasSynced) {
		return nil
	}

	// Reconcile the records this install wrote before. One that no route table
	// accounts for any more is deleted.
	for _, existing := range w.client.List(metav1.NamespaceAll, labels.Everything()) {
		w.queue.AddObject(existing)
	}

	// Reconcile a record when the route table changes it, and when someone else
	// changes or deletes the object.
	w.records.Register(func(event krt.Event[record]) {
		obj := event.Latest().obj
		w.queue.Add(types.NamespacedName{Namespace: obj.Namespace, Name: obj.Name})
	})
	w.client.AddEventHandler(controllers.ObjectHandler(w.queue.AddObject))

	w.queue.Run(ctx.Done())
	controllers.ShutdownAll(w.client)
	return nil
}

// reconcile creates, updates or deletes one record so that the cluster matches the
// route table.
func (w *Writer) reconcile(key types.NamespacedName) error {
	existing := w.client.Get(key.Name, key.Namespace)
	wanted := w.records.GetKey(key.String())

	// No route table has the record: delete it.
	if wanted == nil {
		if existing == nil {
			return nil
		}
		logger.Debug("deleting route table record", "ref", key.String())
		if err := w.client.Delete(key.Name, key.Namespace); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		return nil
	}

	// The record does not exist yet: create it.
	if existing == nil {
		logger.Debug("creating route table record", "ref", key.String())
		_, err := w.client.Create(wanted.obj.DeepCopy())
		return err
	}

	// The record exists: update it if it differs.
	if sameRecord(existing, wanted.obj) {
		return nil
	}
	logger.Debug("updating route table record", "ref", key.String())
	updated := wanted.obj.DeepCopy()
	updated.ResourceVersion = existing.ResourceVersion
	_, err := w.client.Update(updated)
	return err
}

// sameRecord reports whether the object in the cluster has everything the writer sets.
func sameRecord(existing, wanted *kgateway.RouteTableRecord) bool {
	for key, value := range wanted.Labels {
		if existing.Labels[key] != value {
			return false
		}
	}
	return apiequality.Semantic.DeepEqual(existing.OwnerReferences, wanted.OwnerReferences) &&
		apiequality.Semantic.DeepEqual(existing.Spec, wanted.Spec)
}
