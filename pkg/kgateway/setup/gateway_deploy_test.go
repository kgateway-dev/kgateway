package setup_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	istiokube "istio.io/istio/pkg/kube"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
	"github.com/kgateway-dev/kgateway/v2/test/envtestutil"
)

// TestGatewayProgrammedWithRejectedServiceApply runs the Gateway deployer and the status
// syncer together while the API server rejects an immutable update on the proxy Service.
// The Deployment and resource pruning must still converge, Gateway addresses must remain
// populated, Programmed must settle on False/DeployFailed with no status rewrites during
// retries, and fixing the Service configuration must restore Programmed=True.
func TestGatewayProgrammedWithRejectedServiceApply(t *testing.T) {
	st, err := envtestutil.BuildSettings()
	require.NoError(t, err)
	setupEnvTestAndRun(t, st, func(t *testing.T, ctx context.Context, _ *krt.DebugHandler, client istiokube.CLIClient, _ int) {
		const ns = "gwdeploy"
		_, err := client.Kube().CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		require.NoError(t, err)
		require.NoError(t, client.ApplyYAMLContents(ns, `kind: GatewayClass
apiVersion: gateway.networking.k8s.io/v1
metadata:
  name: gwdeploy-class
spec:
  controllerName: kgateway.dev/kgateway`, `apiVersion: gateway.kgateway.dev/v1alpha1
kind: GatewayParameters
metadata:
  name: gwp
spec:
  kube:
    deployment:
      replicas: 1
    service:
      type: ClusterIP
    podDisruptionBudget: {}`, `kind: Gateway
apiVersion: gateway.networking.k8s.io/v1
metadata:
  name: gw
spec:
  gatewayClassName: gwdeploy-class
  infrastructure:
    parametersRef:
      group: gateway.kgateway.dev
      kind: GatewayParameters
      name: gwp
  listeners:
  - protocol: HTTP
    port: 80
    name: http`))

		gateways := client.GatewayAPI().GatewayV1().Gateways(ns)
		gwpClient := client.Dynamic().Resource(wellknown.GatewayParametersGVR).Namespace(ns)
		getGW := func(c *assert.CollectT) *gwv1.Gateway {
			gw, err := gateways.Get(ctx, "gw", metav1.GetOptions{})
			require.NoError(c, err)
			return gw
		}
		programmed := func(gw *gwv1.Gateway) *metav1.Condition {
			return meta.FindStatusCondition(gw.Status.Conditions, string(gwv1.GatewayConditionProgrammed))
		}

		// Wait for the initial deploy, PDB, address lookup, and Programmed=True status.
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			dep, err := client.Kube().AppsV1().Deployments(ns).Get(ctx, "gw", metav1.GetOptions{})
			require.NoError(c, err)
			require.NotNil(c, dep.Spec.Replicas)
			require.Equal(c, int32(1), *dep.Spec.Replicas)

			_, err = client.Kube().PolicyV1().PodDisruptionBudgets(ns).Get(ctx, "gw", metav1.GetOptions{})
			require.NoError(c, err)

			gw := getGW(c)
			require.NotEmpty(c, gw.Status.Addresses)
			cond := programmed(gw)
			require.NotNil(c, cond)
			require.Equal(c, metav1.ConditionTrue, cond.Status)
			require.Equal(c, string(gwv1.GatewayReasonProgrammed), cond.Reason)
		}, 30*time.Second, 100*time.Millisecond, "initial Gateway deploy should reach Programmed=True")

		// Request an immutable ipFamilies change on the existing IPv4 Service, bump replicas
		// on the Deployment, and remove the PDB in the same update.
		_, err = gwpClient.Patch(ctx, "gwp", types.MergePatchType,
			[]byte(`{"spec":{"kube":{"deployment":{"replicas":2},"service":{"ipFamilies":["IPv6"]},"podDisruptionBudget":null}}}`),
			metav1.PatchOptions{})
		require.NoError(t, err)

		var settled *gwv1.Gateway
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			dep, err := client.Kube().AppsV1().Deployments(ns).Get(ctx, "gw", metav1.GetOptions{})
			require.NoError(c, err)
			require.NotNil(c, dep.Spec.Replicas)
			require.Equal(c, int32(2), *dep.Spec.Replicas)

			_, err = client.Kube().PolicyV1().PodDisruptionBudgets(ns).Get(ctx, "gw", metav1.GetOptions{})
			require.True(c, apierrors.IsNotFound(err), "removed PDB should be pruned, got err=%v", err)

			gw := getGW(c)
			require.NotEmpty(c, gw.Status.Addresses, "Gateway addresses should remain populated from the existing Service")
			cond := programmed(gw)
			require.NotNil(c, cond)
			require.Equal(c, metav1.ConditionFalse, cond.Status)
			require.Equal(c, string(reports.GatewayReasonDeployFailed), cond.Reason)
			require.Contains(c, cond.Message, "/v1, Kind=Service gwdeploy/gw")
			settled = gw
		}, 30*time.Second, 100*time.Millisecond, "Gateway should settle on Programmed=False/DeployFailed while updating Deployment and pruning PDB")

		// Nothing may rewrite the Gateway status while the Service apply keeps failing with
		// the same error across deployer backoff retries.
		seen := map[string]string{settled.ResourceVersion: reasonOf(programmed(settled))}
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			gw, err := gateways.Get(ctx, "gw", metav1.GetOptions{})
			require.NoError(t, err)
			if _, ok := seen[gw.ResourceVersion]; !ok {
				t.Logf("Gateway rewritten at resourceVersion %s: %+v", gw.ResourceVersion, gw.Status)
			}
			seen[gw.ResourceVersion] = reasonOf(programmed(gw))
			time.Sleep(50 * time.Millisecond)
		}
		require.Len(t, seen, 1, "the Gateway was rewritten while the Service apply kept failing: %v", seen)

		// Reverting the rejected Service field lets apply succeed and restores Programmed=True.
		_, err = gwpClient.Patch(ctx, "gwp", types.MergePatchType,
			[]byte(`{"spec":{"kube":{"service":{"ipFamilies":null}}}}`),
			metav1.PatchOptions{})
		require.NoError(t, err)
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			gw := getGW(c)
			cond := programmed(gw)
			require.NotNil(c, cond)
			require.Equal(c, metav1.ConditionTrue, cond.Status)
			require.Equal(c, string(gwv1.GatewayReasonProgrammed), cond.Reason)
			require.Equal(c, gw.Generation, cond.ObservedGeneration)
		}, 30*time.Second, 100*time.Millisecond, "reverting the invalid Service field should restore Programmed=True")
	})
}
