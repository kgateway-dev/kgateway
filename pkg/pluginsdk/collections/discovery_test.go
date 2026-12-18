package collections_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	apifake "github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

// TestOAuth2HMACSecretVisibleWhenControllerNamespaceNotDiscovered verifies that the controller's
// internally managed OAuth2 HMAC Secret stays visible to the shared Secret index even when
// discoveryNamespaceSelectors only selects application namespaces.
func TestOAuth2HMACSecretVisibleWhenControllerNamespaceNotDiscovered(t *testing.T) {
	ctx := t.Context()
	controllerNamespace := wellknown.OAuth2HMACSecret.Namespace
	appNamespace := "apps"
	oauth2HMACSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      wellknown.OAuth2HMACSecret.Name,
			Namespace: controllerNamespace,
		},
		Data: map[string][]byte{wellknown.OAuth2HMACSecretKey: []byte("hmac")},
	}
	otherControllerNamespaceSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "other-secret",
			Namespace: controllerNamespace,
		},
		Data: map[string][]byte{"key": []byte("value")},
	}
	appSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "app-secret",
			Namespace: appNamespace,
		},
		Data: map[string][]byte{"key": []byte("value")},
	}

	fakeClient := apifake.NewClient(t,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: controllerNamespace}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   appNamespace,
			Labels: map[string]string{"kgateway-discovery": "enabled"},
		}},
		oauth2HMACSecret,
		otherControllerNamespaceSecret,
		appSecret,
	)
	settings := apisettings.Settings{
		DiscoveryNamespaceSelectors: `[{"matchLabels":{"kgateway-discovery":"enabled"}}]`,
	}
	commoncol, err := collections.NewCommonCollections(
		ctx, krtutil.NewKrtOptions(ctx.Done(), nil), fakeClient, wellknown.DefaultGatewayControllerName, settings,
	)
	require.NoError(t, err)

	require.True(t, fakeClient.RunAndWait(ctx.Done()))
	require.Eventually(t, commoncol.Secrets.HasSynced, 10*time.Second, 10*time.Millisecond, "secrets should sync")

	krtctx := krt.TestingDummyContext{}
	hmac, err := commoncol.Secrets.GetSecretWithoutRefGrant(
		krtctx, wellknown.OAuth2HMACSecret.Name, wellknown.OAuth2HMACSecret.Namespace,
	)
	require.NoError(t, err, "the OAuth2 HMAC Secret must be visible even though its namespace is not selected for discovery")
	require.Equal(t, []byte("hmac"), hmac.Data[wellknown.OAuth2HMACSecretKey])

	_, err = commoncol.Secrets.GetSecretWithoutRefGrant(krtctx, otherControllerNamespaceSecret.Name, controllerNamespace)
	require.Error(t, err, "other Secrets in the unselected controller namespace must remain filtered")

	discoveredAppSecret, err := commoncol.Secrets.GetSecretWithoutRefGrant(krtctx, appSecret.Name, appNamespace)
	require.NoError(t, err, "Secrets in selected namespaces must remain visible")
	require.Equal(t, appSecret.Name, discoveredAppSecret.Name)

	filter := commoncol.DiscoveryNamespacesFilter
	require.NotNil(t, filter)
	require.True(t, filter.Filter(oauth2HMACSecret))
	require.False(t, filter.Filter(otherControllerNamespaceSecret))
	require.True(t, filter.Filter(appSecret))
}
