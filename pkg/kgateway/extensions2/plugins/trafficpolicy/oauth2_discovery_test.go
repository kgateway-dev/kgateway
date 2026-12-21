package trafficpolicy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	kgwv1a1 "github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	apifake "github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	k8splugin "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/kubernetes"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

// TestBuildOAuth2ProviderConfigWhenControllerNamespaceNotDiscovered verifies that OAuth2
// configuration can still read the controller-managed HMAC Secret when
// discoveryNamespaceSelectors excludes the controller namespace.
func TestBuildOAuth2ProviderConfigWhenControllerNamespaceNotDiscovered(t *testing.T) {
	ctx := t.Context()
	controllerNamespace := wellknown.OAuth2HMACSecret.Namespace
	appNamespace := "apps"

	objects := []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: controllerNamespace}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   appNamespace,
			Labels: map[string]string{"kgateway-discovery": "enabled"},
		}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      wellknown.OAuth2HMACSecret.Name,
				Namespace: controllerNamespace,
			},
			Data: map[string][]byte{wellknown.OAuth2HMACSecretKey: []byte("hmac")},
		},
	}
	objects = append(objects, oauth2Namespace(appNamespace)...)
	fakeClient := apifake.NewClient(t, objects...)

	settings := apisettings.Settings{
		DiscoveryNamespaceSelectors: `[{"matchLabels":{"kgateway-discovery":"enabled"}}]`,
	}
	commoncol, err := collections.NewCommonCollections(
		ctx, krtutil.NewKrtOptions(ctx.Done(), nil), fakeClient, wellknown.DefaultGatewayControllerName, settings,
	)
	require.NoError(t, err)
	commoncol.InitPlugins(ctx, k8splugin.NewPlugin(ctx, commoncol), settings)
	require.True(t, fakeClient.RunAndWait(ctx.Done()))
	require.Eventually(t, func() bool {
		return commoncol.Secrets.HasSynced() && commoncol.BackendIndex.HasSynced()
	}, 10*time.Second, 10*time.Millisecond, "collections should sync")

	ext := &ir.GatewayExtension{
		ObjectSource: ir.ObjectSource{
			Group:     wellknown.GatewayExtensionGVK.Group,
			Kind:      wellknown.GatewayExtensionGVK.Kind,
			Namespace: appNamespace,
			Name:      "oauth",
		},
		OAuth2: &kgwv1a1.OAuth2Provider{
			BackendRef: gwv1.BackendRef{
				BackendObjectReference: gwv1.BackendObjectReference{
					Kind: ptr.To(gwv1.Kind("Service")),
					Name: "idp",
					Port: ptr.To(gwv1.PortNumber(80)),
				},
			},
			TokenEndpoint:         ptr.To(kgwv1a1.HttpsUri("https://idp.example.com/token")),
			AuthorizationEndpoint: ptr.To(kgwv1a1.HttpsUri("https://idp.example.com/auth")),
			LogoutPath:            "/logout",
			Credentials: kgwv1a1.OAuth2Credentials{
				ClientID:        "client",
				ClientSecretRef: corev1.LocalObjectReference{Name: "idp-client-secret"},
			},
		},
	}

	oauthConfig, err := buildOAuth2ProviderConfig(
		krt.TestingDummyContext{}, ext, commoncol.BackendIndex, commoncol.Secrets, nil,
	)
	require.NoError(t, err, "OAuth2 config must build even when the controller namespace is not selected for discovery")
	require.NotNil(t, oauthConfig)
	require.NotNil(t, oauthConfig.cfg)
	require.Equal(t, "client", oauthConfig.cfg.GetConfig().GetCredentials().GetClientId())
}
