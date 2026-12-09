package trafficpolicy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	apifake "github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	k8splugin "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/kubernetes"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

// TestGatewayExtensionClientIDRefFollowsSecret checks that an OAuth2 GatewayExtension using
// clientIDRef is re-translated when only the referenced Secret changes. The client ID lives in
// its own Secret, separate from the client secret, so the existing clientSecretRef dependency
// cannot mask a missing one on the client-ID Secret.
func TestGatewayExtensionClientIDRefFollowsSecret(t *testing.T) {
	ctx := t.Context()

	gwExt := &kgateway.GatewayExtension{
		ObjectMeta: metav1.ObjectMeta{Name: "oauth", Namespace: "default"},
		Spec: kgateway.GatewayExtensionSpec{
			OAuth2: &kgateway.OAuth2Provider{
				TokenEndpoint:         new(kgateway.HttpsUri("https://idp.example.com/token")),
				AuthorizationEndpoint: new(kgateway.HttpsUri("https://idp.example.com/auth")),
				LogoutPath:            "/logout",
				BackendRef: gwv1.BackendRef{
					BackendObjectReference: gwv1.BackendObjectReference{
						Kind: new(gwv1.Kind("Service")),
						Name: "idp",
						Port: new(gwv1.PortNumber(80)),
					},
				},
				Credentials: kgateway.OAuth2Credentials{
					ClientIDRef:     &corev1.LocalObjectReference{Name: "oauth-client-id"},
					ClientSecretRef: corev1.LocalObjectReference{Name: "oauth-client-secret"},
				},
			},
		},
	}
	clientIDSecret := &corev1.Secret{
		// The fake client never bumps resourceVersion, and ir.Secret equality compares it, so
		// the test sets it explicitly on every write.
		ObjectMeta: metav1.ObjectMeta{Name: "oauth-client-id", Namespace: "default", ResourceVersion: "1"},
		Data:       map[string][]byte{clientIDKey: []byte("client-id-v1")},
	}

	fakeClient := apifake.NewClient(t,
		gwExt,
		clientIDSecret,
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "idp", Namespace: "default"},
			Spec: corev1.ServiceSpec{
				Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(80)}},
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "oauth-client-secret", Namespace: "default"},
			Data:       map[string][]byte{clientSecretKey: []byte("shhh")},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      wellknown.OAuth2HMACSecret.Name,
				Namespace: wellknown.OAuth2HMACSecret.Namespace,
			},
			Data: map[string][]byte{wellknown.OAuth2HMACSecretKey: []byte("hmac")},
		},
	)

	settings := apisettings.Settings{}
	krtopts := krtutil.NewKrtOptions(ctx.Done(), nil)
	commoncol, err := collections.NewCommonCollections(
		ctx, krtopts, fakeClient, wellknown.DefaultGatewayControllerName, settings,
	)
	require.NoError(t, err)
	commoncol.InitPlugins(ctx, k8splugin.NewPlugin(ctx, commoncol), settings)

	discoverer := newOIDCProviderConfigDiscoverer(commoncol.GatewayExtensions.List)
	extensions := krt.NewCollection(commoncol.GatewayExtensions, gatewayExtensionBuilder(ctx, commoncol, discoverer))

	fakeClient.RunAndWait(ctx.Done())
	require.Eventually(t, func() bool {
		return commoncol.HasSynced() && commoncol.BackendIndex.HasSynced() && extensions.HasSynced()
	}, 10*time.Second, 50*time.Millisecond, "collections should sync")

	extName := krt.Named{Name: gwExt.Name, Namespace: gwExt.Namespace}.ResourceName()
	clientID := func() string {
		out := extensions.GetKey(extName)
		if out == nil || out.Err != nil || out.OAuth2 == nil {
			return ""
		}
		return out.OAuth2.cfg.GetConfig().GetCredentials().GetClientId()
	}

	require.Eventually(t, func() bool { return clientID() == "client-id-v1" },
		10*time.Second, 50*time.Millisecond, "client ID should be read from the referenced Secret")

	// Change only the client-ID Secret; the GatewayExtension and client-secret Secret stay as they are.
	clientIDSecret.ResourceVersion = "2"
	clientIDSecret.Data = map[string][]byte{clientIDKey: []byte("client-id-v2")}
	_, err = fakeClient.Kube().CoreV1().Secrets(clientIDSecret.Namespace).Update(ctx, clientIDSecret, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.Eventually(t, func() bool { return clientID() == "client-id-v2" },
		10*time.Second, 50*time.Millisecond, "client ID should follow an update to the referenced Secret")

	// Removing the key fails the extension rather than keeping the stale client ID.
	clientIDSecret.ResourceVersion = "3"
	clientIDSecret.Data = map[string][]byte{"other": []byte("x")}
	_, err = fakeClient.Kube().CoreV1().Secrets(clientIDSecret.Namespace).Update(ctx, clientIDSecret, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		out := extensions.GetKey(extName)
		return out != nil && out.Err != nil
	}, 10*time.Second, 50*time.Millisecond, "extension should fail once the client-id key is removed")
	require.ErrorContains(t, extensions.GetKey(extName).Err, "client-id not found or empty in secret")
}
