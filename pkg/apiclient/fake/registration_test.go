package fake

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/config/schema/kubeclient"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	"github.com/kgateway-dev/kgateway/v2/test/testutils"
)

// writeClientRegistered reports whether apiclient.RegisterTypes registered T with
// istio's kubeclient. An unregistered kgateway type falls through to kubeclient's
// generated switch, which panics with "Unknown type".
func writeClientRegistered[T runtime.Object](c apiclient.Client) (registered bool) {
	defer func() {
		if r := recover(); r != nil {
			registered = !strings.Contains(fmt.Sprint(r), "Unknown type")
		}
	}()
	return kubeclient.GetWriteClient[T](c, "default") != nil
}

// TestEveryKgatewayCRDIsRegistered fails when a kgateway CRD is added to the API
// scheme without the registrations the client, the fake client and the test
// environment need. Adding a CRD: add a row to kubeclientChecks, then fix whatever
// else this test reports.
func TestEveryKgatewayCRDIsRegistered(t *testing.T) {
	apiclient.RegisterTypes()
	c := NewClient(t)

	kubeclientChecks := map[string]func() bool{
		"Backend":             func() bool { return writeClientRegistered[*kgateway.Backend](c) },
		"BackendConfigPolicy": func() bool { return writeClientRegistered[*kgateway.BackendConfigPolicy](c) },
		"DirectResponse":      func() bool { return writeClientRegistered[*kgateway.DirectResponse](c) },
		"GatewayExtension":    func() bool { return writeClientRegistered[*kgateway.GatewayExtension](c) },
		"GatewayParameters":   func() bool { return writeClientRegistered[*kgateway.GatewayParameters](c) },
		"ListenerPolicy":      func() bool { return writeClientRegistered[*kgateway.ListenerPolicy](c) },
		"TrafficPolicy":       func() bool { return writeClientRegistered[*kgateway.TrafficPolicy](c) },
	}

	scheme := runtime.NewScheme()
	require.NoError(t, kgateway.Install(scheme))
	var kinds []string
	for gvk, typ := range scheme.KnownTypes(kgwGV) {
		if strings.HasSuffix(gvk, "List") || !isKgatewayAPIType(typ.PkgPath()) {
			continue
		}
		kinds = append(kinds, gvk)
	}
	slices.Sort(kinds)
	require.NotEmpty(t, kinds, "the kgateway scheme should register at least one kind")

	plural := crdPlurals(t)

	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			check, ok := kubeclientChecks[kind]
			require.True(t, ok, "add %q to kubeclientChecks in this test", kind)
			require.True(t, check(),
				"register %s with kubeclient.Register in pkg/apiclient/types.go", kind)

			obj, err := scheme.New(kgwGV.WithKind(kind))
			require.NoError(t, err)
			_, kgw := filterObjects(obj.(client.Object))
			require.Len(t, kgw, 1,
				"add *kgateway.%s to filterObjects in pkg/apiclient/fake/fake.go", kind)

			resource, ok := plural[kind]
			require.True(t, ok, "no generated CRD for %s in %s; run make generated-code", kind, testutils.CRDPath)
			want := kgwGV.WithResource(resource)
			require.Contains(t, testutils.AllCRDs, want,
				"add the %s GVR to AllCRDs in test/testutils/crd.go", kind)
		})
	}
}

var kgwGV = schema.GroupVersion{Group: kgateway.GroupVersion.Group, Version: kgateway.GroupVersion.Version}

func isKgatewayAPIType(pkgPath string) bool {
	return strings.HasPrefix(pkgPath, "github.com/kgateway-dev/kgateway/v2/api/")
}

// crdPlurals maps each generated kgateway CRD's kind to its plural resource name.
func crdPlurals(t *testing.T) map[string]string {
	t.Helper()
	dir := filepath.Join(testutils.GitRootDirectory(), testutils.CRDPath)
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	require.NoError(t, err)
	out := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		require.NoError(t, err)
		var crd apiextensionsv1.CustomResourceDefinition
		require.NoError(t, yaml.Unmarshal(data, &crd), "parse %s", f)
		if crd.Spec.Group != kgwGV.Group {
			continue
		}
		out[crd.Spec.Names.Kind] = crd.Spec.Names.Plural
	}
	return out
}
