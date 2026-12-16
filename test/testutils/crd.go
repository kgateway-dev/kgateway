package testutils

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"istio.io/istio/pkg/config/schema/gvr"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiserverschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	structuraldefaulting "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	structuralpruning "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
)

var AllCRDs = []schema.GroupVersionResource{
	// Gateway API
	gvr.KubernetesGateway,
	gvr.GatewayClass,
	gvr.HTTPRoute,
	gvr.GRPCRoute,
	gvr.TCPRoute,
	wellknown.TCPRouteV1GVR,
	gvr.TLSRoute,
	wellknown.TLSRouteV1Alpha3GVR,
	gvr.ReferenceGrant,
	gvr.BackendTLSPolicy,
	wellknown.XListenerSetGVR,
	wellknown.ListenerSetGVR,
	wellknown.BackendTLSPolicyGVR,
	// K8s API
	gvr.Service,
	gvr.Pod,
	// Istio API
	gvr.ServiceEntry,
	gvr.WorkloadEntry,
	gvr.AuthorizationPolicy,
	// kgateway API
	wellknown.BackendGVR,
	wellknown.BackendConfigPolicyGVR,
	wellknown.TrafficPolicyGVR,
	wellknown.ListenerPolicyGVR,
	wellknown.DirectResponseGVR,
	wellknown.GatewayExtensionGVR,
	wellknown.GatewayParametersGVR,
	wellknown.RouteTableRecordGVR,
}

const (
	CRDPath = "install/helm/kgateway-crds/templates"
)

// GetGatewayAPICRDDir returns the path to Gateway API CRDs from the active module.
// It looks for the experimental CRDs which include XListenerSet and other experimental features.
func GetGatewayAPICRDDir() (string, error) {
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "sigs.k8s.io/gateway-api")
	cmd.Dir = GitRootDirectory()

	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to resolve gateway-api module directory: %w: %s", err, strings.TrimSpace(string(out)))
	}

	modDir := strings.TrimSpace(string(out))
	if modDir == "" {
		return "", errors.New("gateway-api module directory is empty")
	}
	crdDir := filepath.Join(modDir, "config", "crd", "experimental")

	if _, err := os.Stat(crdDir); err != nil {
		return "", fmt.Errorf("gateway-api CRD directory not found: %w", err)
	}

	return crdDir, nil
}

// GetStructuralSchemas returns a map of GroupVersionKind to Structural schemas for all CRDs in the given directories.
func GetStructuralSchemas(
	crdDir string,
) (map[schema.GroupVersionKind]*apiserverschema.Structural, error) {
	crds, err := getCRDs(crdDir)
	if err != nil {
		return nil, err
	}
	return buildStructuralSchemaMap(crds)
}

// GetStructuralSchemasForAllCharts returns a map of GroupVersionKind to Structural schemas for all CRDs
// from the kgateway-crds chart. The schemas are built once per process; each call returns a new map,
// so callers may add to it, but the schemas it points to are shared and must not be modified.
func GetStructuralSchemasForAllCharts() (map[schema.GroupVersionKind]*apiserverschema.Structural, error) {
	schemas, err := allChartsStructuralSchemas()
	if err != nil {
		return nil, err
	}
	return maps.Clone(schemas), nil
}

var allChartsStructuralSchemas = sync.OnceValues(func() (map[schema.GroupVersionKind]*apiserverschema.Structural, error) {
	gitRoot := GitRootDirectory()
	kgatewayCRDDir := filepath.Join(gitRoot, CRDPath)

	crds, err := getCRDs(kgatewayCRDDir)
	if err != nil {
		return nil, fmt.Errorf("error loading kgateway CRDs: %w", err)
	}

	return buildStructuralSchemaMap(crds)
})

// buildStructuralSchemaMap converts a list of CRDs to a map of GVK to structural schemas
func buildStructuralSchemaMap(crds []*apiextensions.CustomResourceDefinition) (map[schema.GroupVersionKind]*apiserverschema.Structural, error) {
	gvkToStructuralSchema := map[schema.GroupVersionKind]*apiserverschema.Structural{}

	for _, crd := range crds {
		versions := crd.Spec.Versions
		if len(versions) == 0 {
			return nil, fmt.Errorf("spec.versions not set for CRD %s.%s", crd.Kind, crd.Spec.Group)
		}

		for _, ver := range versions {
			crd.Status.StoredVersions = append(crd.Status.StoredVersions, ver.Name)

			gvk := schema.GroupVersionKind{
				Group:   crd.Spec.Group,
				Version: ver.Name,
				Kind:    crd.Spec.Names.Kind,
			}
			validationSchema, err := apiextensions.GetSchemaForVersion(crd, ver.Name)
			if err != nil {
				return nil, err
			}
			structuralSchema, err := apiserverschema.NewStructural(validationSchema.OpenAPIV3Schema)
			if err != nil {
				return nil, err
			}
			gvkToStructuralSchema[gvk] = structuralSchema
		}
	}
	return gvkToStructuralSchema, nil
}

// ApplyDefaults applies default values to the given object using the provided structural schema.
// The API defaults are a part of the structural schema.
func ApplyDefaults(
	objYAML []byte,
	structuralSchema *apiserverschema.Structural,
) (*unstructured.Unstructured, []byte, error) {
	// Convert YAML to map without losing any fields (using the Go type with omitempty will drop zero-value fields).
	// Go through JSON and unmarshal with the k8s util json package so that whole numbers become int64 rather than
	// float64. This matches how the apiserver builds unstructured content and is required for CEL validation, which
	// strictly distinguishes int from float (e.g. a Service port stored as float64 fails integer-typed CEL rules).
	jsonBytes, err := yaml.YAMLToJSON(objYAML)
	if err != nil {
		return nil, nil, err
	}
	raw := make(map[string]any)
	if err := utiljson.Unmarshal(jsonBytes, &raw); err != nil {
		return nil, nil, err
	}
	u := &unstructured.Unstructured{
		Object: raw,
	}

	// Pruning:
	// 1. Detect unknown fields
	// 2. Drop null values for non-nullable and non-defaultable fields values
	pruneOpts := apiserverschema.UnknownFieldPathOptions{
		TrackUnknownFieldPaths: true,
	}
	unknownFields := structuralpruning.PruneWithOptions(u.Object, structuralSchema, true, pruneOpts)
	if len(unknownFields) > 0 {
		return nil, nil, fmt.Errorf("got unknown fields: %v", unknownFields)
	}
	structuraldefaulting.PruneNonNullableNullsWithoutDefaults(u.Object, structuralSchema)

	// Apply defaults
	structuraldefaulting.Default(u.UnstructuredContent(), structuralSchema)
	objYAML, err = yaml.Marshal(u.Object)
	if err != nil {
		return nil, nil, err
	}
	return u, objYAML, nil
}

func parseCRDs(path string) ([]*apiextensions.CustomResourceDefinition, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	decoder := utilyaml.NewYAMLOrJSONDecoder(f, 4096)

	// There could be multiple CRDs per file (e.g., for testing)
	var crds []*apiextensions.CustomResourceDefinition
	for {
		// Decode to raw JSON first. A CRD directory is not necessarily CRDs only -
		// the Gateway API ships its kustomization.yaml and a ValidatingAdmissionPolicy
		// alongside them - and decoding a document with no kind straight into an
		// Unstructured fails outright.
		var doc json.RawMessage
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if len(doc) == 0 {
			continue
		}

		content := map[string]any{}
		if err := utiljson.Unmarshal(doc, &content); err != nil {
			return nil, fmt.Errorf("decoding document in %s: %w", path, err)
		}
		raw := &unstructured.Unstructured{Object: content}
		if raw.GetKind() != "CustomResourceDefinition" {
			continue
		}

		// Assume all our CRDs are apiextensions.k8s.io/v1
		crd := new(apiextensions.CustomResourceDefinition)
		crdv1 := new(apiextensionsv1.CustomResourceDefinition)
		if err := runtime.DefaultUnstructuredConverter.
			FromUnstructured(raw.UnstructuredContent(), crdv1); err != nil {
			return nil, err
		}
		if err := apiextensionsv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(crdv1, crd, nil); err != nil {
			return nil, err
		}

		crds = append(crds, crd)
	}

	return crds, nil
}

func getCRDs(crdDir string) ([]*apiextensions.CustomResourceDefinition, error) {
	var crds []*apiextensions.CustomResourceDefinition
	files, err := os.ReadDir(crdDir)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".yaml") {
			continue
		}

		filePath := filepath.Join(crdDir, f.Name())
		specs, err := parseCRDs(filePath)
		if err != nil {
			if errors.As(err, &utilyaml.JSONSyntaxError{}) {
				// If there is a parsing error, ignore the CRD as it is templated
				continue
			}
			return nil, err
		}
		crds = append(crds, specs...)
	}

	return crds, nil
}
