package bootstrap

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	apifake "github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

// TestReconcileSeesExistingOAuth2HMACSecretWhenControllerNamespaceNotDiscovered verifies that a
// restarted controller recognizes its existing OAuth2 HMAC Secret even when
// discoveryNamespaceSelectors does not select the controller namespace.
func TestReconcileSeesExistingOAuth2HMACSecretWhenControllerNamespaceNotDiscovered(t *testing.T) {
	ctx := t.Context()
	controllerNamespace := wellknown.OAuth2HMACSecret.Namespace
	existingSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      wellknown.OAuth2HMACSecret.Name,
			Namespace: controllerNamespace,
		},
		Data: map[string][]byte{wellknown.OAuth2HMACSecretKey: []byte("existing-hmac")},
	}
	fakeClient := apifake.NewClient(t,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: controllerNamespace}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   "apps",
			Labels: map[string]string{"kgateway-discovery": "enabled"},
		}},
		existingSecret,
	)
	settings := apisettings.Settings{
		DiscoveryNamespaceSelectors: `[{"matchLabels":{"kgateway-discovery":"enabled"}}]`,
	}
	_, err := collections.NewCommonCollections(
		ctx, krtutil.NewKrtOptions(ctx.Done(), nil), fakeClient, wellknown.DefaultGatewayControllerName, settings,
	)
	require.NoError(t, err)

	bootstrapController := NewController(fakeClient)
	require.True(t, fakeClient.RunAndWait(ctx.Done()))
	require.Eventually(t, bootstrapController.secretClient.HasSynced, 10*time.Second, 10*time.Millisecond, "secret client should sync")

	err = bootstrapController.reconcile(wellknown.OAuth2HMACSecret)
	require.NoError(t, err, "an existing OAuth2 HMAC Secret must not be recreated")
	err = bootstrapController.reconcile(wellknown.OAuth2HMACSecret)
	require.NoError(t, err, "repeated reconciliation of an existing OAuth2 HMAC Secret must be a no-op")

	got, err := fakeClient.Kube().CoreV1().Secrets(controllerNamespace).Get(ctx, wellknown.OAuth2HMACSecret.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, existingSecret.Data, got.Data, "the existing OAuth2 HMAC Secret must be preserved")
}
