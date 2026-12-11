package deployer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiserverschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"

	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	pkgdeployer "github.com/kgateway-dev/kgateway/v2/pkg/deployer"
	internaldeployer "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/deployer"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/envutils"
	// Register every Envoy type, so the rendered bootstrap can be parsed.
	_ "github.com/kgateway-dev/kgateway/v2/pkg/utils/filter_types"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
	"github.com/kgateway-dev/kgateway/v2/test/testutils"
)

type HelmTestCase struct {
	Name   string
	Inputs *pkgdeployer.Inputs
	// InputFile is just the name of the manifest omitting the file extension suffix
	InputFile string
	// Validate is an optional function to run additional validation on the output YAML
	Validate func(t *testing.T, outputYaml string)
	// HelmValuesGeneratorOverride is an optional function to modify deployer inputs before rendering.
	// This is useful for tests that need special configuration like TLS.
	HelmValuesGeneratorOverride func(inputs *pkgdeployer.Inputs) pkgdeployer.HelmValuesGenerator
}

type DeployerTester struct {
	ControllerName string
	ClassName      string
}

// NoSecurityContextValidator returns a validation function that ensures no securityContext appears in output.
// Use this for null-based deletion with server-side apply, which completely removes the field.
func NoSecurityContextValidator() func(t *testing.T, outputYaml string) {
	return func(t *testing.T, outputYaml string) {
		t.Helper()
		assert.NotContains(t, outputYaml, "securityContext:",
			"output YAML should not contain securityContext when omitDefaultSecurityContext is true")
	}
}

// EmptySecurityContextValidator returns a validation function that allows
// securityContext: {} but ensures no actual security values are configured.
// Use this for $patch: delete, which sets securityContext to empty struct.
// OpenShift treats an empty securityContext the same as a nonexistent one --
// the SCC (by default, `restricted-v2`) will fill in the securityContext.
func EmptySecurityContextValidator() func(t *testing.T, outputYaml string) {
	return func(t *testing.T, outputYaml string) {
		t.Helper()
		// These are actual security values that should NOT be present when using $patch: delete
		forbiddenValues := []string{
			"runAsUser:",
			"runAsGroup:",
			"runAsNonRoot:",
			"allowPrivilegeEscalation:",
			"capabilities:",
			"readOnlyRootFilesystem:",
			"privileged:",
			"fsGroup:",
			"supplementalGroups:",
		}
		for _, val := range forbiddenValues {
			assert.NotContains(t, outputYaml, val,
				"output YAML should not contain security values when $patch: delete is used, found: %s", val)
		}
	}
}

// VerifyAllYAMLFilesReferenced ensures every YAML file in testDataDir has a corresponding test case.
// The exclude parameter allows skipping files that are tested elsewhere (e.g., TLS tests).
func VerifyAllYAMLFilesReferenced(t *testing.T, testDataDir string, testCases []HelmTestCase, exclude ...string) {
	t.Helper()
	if envutils.IsEnvTruthy("REFRESH_GOLDEN") {
		t.Log("Skipping reference validation because REFRESH_GOLDEN is set")
		return
	}
	yamlFiles, err := filepath.Glob(filepath.Join(testDataDir, "*.yaml"))
	require.NoError(t, err, "failed to list YAML files in %s", testDataDir)

	referencedFiles := make(map[string]bool)
	for _, tc := range testCases {
		referencedFiles[tc.InputFile] = true
	}
	for _, excl := range exclude {
		referencedFiles[excl] = true
	}

	var unreferenced []string
	for _, yamlFile := range yamlFiles {
		baseName := filepath.Base(yamlFile)
		// Skip golden files
		if strings.HasSuffix(baseName, "-out.yaml") {
			continue
		}
		inputName := strings.TrimSuffix(baseName, ".yaml")
		if !referencedFiles[inputName] {
			unreferenced = append(unreferenced, baseName)
		}
	}

	require.Empty(t, unreferenced, "Found YAML files in %s without corresponding test cases: %v", testDataDir, unreferenced)
}

// VerifyAllEnvoyBootstrapAreValid ensures that envoy bootstrap configs are accepted by envoy
// without warnings, so removed runtime guards and deprecated fields fail on the Envoy bump PR.
func VerifyAllEnvoyBootstrapAreValid(t *testing.T, testDataDir string) {
	t.Helper()

	if envutils.IsEnvTruthy("REFRESH_GOLDEN") {
		t.Log("Skipping envoy bootstrap validation because REFRESH_GOLDEN is set")
		return
	}

	yamlFiles, err := filepath.Glob(filepath.Join(testDataDir, "*-out.yaml"))
	require.NoError(t, err, "failed to list YAML files in %s", testDataDir)

	// split
	var wg sync.WaitGroup
	var envoyErr error
	var once sync.Once
	validator := validator.NewDocker(
		validator.EtcEnvoyVolume(filepath.Join(testDataDir, "etc-envoy")),
		validator.FailOnWarnings(),
	)

	for _, yamlFile := range yamlFiles {
		// deserialize the YAML file
		data, err := os.ReadFile(yamlFile)
		require.NoError(t, err, "failed to read YAML file %s", yamlFile)

		documents := strings.Split(string(data), "\n---\n")
		for i, doc := range documents {
			if d := strings.TrimSpace(doc); d == "" || d == "---" {
				continue
			}
			var obj corev1.ConfigMap
			err := yaml.Unmarshal([]byte(doc), &obj)
			if err != nil && obj.Kind == "ConfigMap" {
				require.NoErrorf(t, err, "failed to unmarshal document %d in %s", i+1, yamlFile)
			}
			envoyYaml, ok := obj.Data["envoy.yaml"]
			if !ok {
				continue
			}
			envoyJsn, err := yaml.YAMLToJSON([]byte(envoyYaml))
			require.NoErrorf(t, err, "failed to convert envoy.yaml to JSON for document %d in %s", i+1, yamlFile)
			var bootstrap envoybootstrapv3.Bootstrap
			err = protojson.Unmarshal(envoyJsn, &bootstrap)
			require.NoErrorf(t, err, "failed to unmarshal envoy.yaml as Envoy bootstrap config for document %d in %s", i+1, yamlFile)

			wg.Go(func() {
				// validate envoy bootstrap
				err := validator.Validate(t.Context(), &bootstrap)
				if err != nil {
					once.Do(func() {
						envoyErr = fmt.Errorf("envoy bootstrap validation failed for document %d in %s: %w", i+1, yamlFile, err)
					})
				}
			})
		}
		wg.Wait()
		require.NoErrorf(t, envoyErr, "envoy bootstrap validation failed")
	}
}

// ExtractCommonObjs will return a collection containing only objects necessary for collections.CommonCollections,
// so we don't add unknown objects to avoid logging from krttest package re: objects not consumed
func ExtractCommonObjs(t *testing.T, objs []client.Object) ([]client.Object, *gwv1.Gateway) {
	var commonObjs []client.Object
	var gtw *gwv1.Gateway
	for i := range objs {
		switch obj := objs[i].(type) {
		case *gwv1.Gateway:
			if gtw != nil {
				t.Log("found extraneous Gateway in input manifests", client.ObjectKeyFromObject(obj).String())
				t.Fail()
			}
			gtw = obj
			commonObjs = append(commonObjs, gtw)
		case *gwv1.GatewayClass:
			commonObjs = append(commonObjs, obj)
		case *gwv1.ListenerSet:
			commonObjs = append(commonObjs, obj)
		}
	}
	return commonObjs, gtw
}

func (dt DeployerTester) GetObjects(
	t *testing.T,
	tt HelmTestCase,
	scheme *runtime.Scheme,
	dir string,
	crdDir string,
) []client.Object {
	filePath := filepath.Join(dir, "testdata/", tt.InputFile)
	inputFile := filePath + ".yaml"

	gvkToStructuralSchema, err := structuralSchemas(crdDir)
	require.NoError(t, err, "error getting structural schemas")

	objs, err := testutils.LoadFromFiles(inputFile, scheme, gvkToStructuralSchema)
	require.NoError(t, err, "error loading files from input file")

	return objs
}

// schemaCache holds one structural schema load per CRD directory. The directories
// a DeployerTester is pointed at are checked-in charts, so a load is good for the
// whole run, and LoadFromFiles only reads the map.
var schemaCache sync.Map // crdDir -> func() (map[schema.GroupVersionKind]*apiserverschema.Structural, error)

func structuralSchemas(crdDir string) (map[schema.GroupVersionKind]*apiserverschema.Structural, error) {
	load, _ := schemaCache.LoadOrStore(crdDir, sync.OnceValues(func() (map[schema.GroupVersionKind]*apiserverschema.Structural, error) {
		return testutils.GetStructuralSchemas(crdDir)
	}))
	return load.(func() (map[schema.GroupVersionKind]*apiserverschema.Structural, error))()
}

func (dt DeployerTester) RunHelmChartTest(
	t *testing.T,
	tt HelmTestCase,
	scheme *runtime.Scheme,
	dir string,
	crdDir string,
	fakeClient apiclient.Client,
	envTestCfg *rest.Config,
) {
	dt.RunHelmChartTestWithObjects(t, tt, scheme, dir, dt.GetObjects(t, tt, scheme, dir, crdDir), fakeClient, envTestCfg)
}

// RunHelmChartTestWithObjects is RunHelmChartTest for a caller that has already
// loaded the test case's objects with GetObjects, usually to build fakeClient.
func (dt DeployerTester) RunHelmChartTestWithObjects(
	t *testing.T,
	tt HelmTestCase,
	scheme *runtime.Scheme,
	dir string,
	objs []client.Object,
	fakeClient apiclient.Client,
	envTestCfg *rest.Config,
) {
	filePath := filepath.Join(dir, "testdata/", tt.InputFile)
	outputFile := filePath + "-out.yaml"

	commonObjs, gtw := ExtractCommonObjs(t, objs)
	if gtw == nil {
		t.Log("No Gateway found in test files, failing...")
		t.FailNow()
	}
	commonCols := NewCommonCols(t, commonObjs...)
	inputs := DefaultDeployerInputs(dt, commonCols)
	if tt.Inputs != nil {
		inputs = tt.Inputs
	}

	gwParams := internaldeployer.NewGatewayParameters(
		fakeClient,
		inputs,
	)
	if tt.HelmValuesGeneratorOverride != nil {
		gwParams.WithHelmValuesGeneratorOverride(tt.HelmValuesGeneratorOverride(inputs))
	}
	deployer, err := internaldeployer.NewGatewayDeployer(
		dt.ControllerName,
		scheme,
		fakeClient,
		gwParams,
	)
	assert.NoError(t, err, "error creating gateway deployer")

	ctx := t.Context()
	fakeClient.RunAndWait(ctx.Done())

	// Get post-processed objects (what actually gets deployed)
	deployObjs, err := deployer.GetObjsToDeploy(ctx, gtw)
	assert.NoError(t, err, "error getting objects to deploy")
	checksum := elideCurrentRevision(t, deployObjs)

	got, err := objectsToYAML(deployObjs)
	assert.NoError(t, err, "error converting objects to YAML")
	got = sanitizeOutput(got, checksum)

	if envutils.IsEnvTruthy("REFRESH_GOLDEN") {
		t.Log("REFRESH_GOLDEN is set, writing output file", outputFile)
		err = os.WriteFile(outputFile, got, 0o644) //nolint:gosec // G306: Golden test file can be readable
		assert.NoError(t, err, "error writing output file")
	}
	data, err := os.ReadFile(outputFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			t.Log("outputFile does not exist, writing output file", outputFile)
			err = os.WriteFile(outputFile, got, 0o644) //nolint:gosec // G306: Golden test file can be readable
			assert.NoError(t, err, "error writing output file")
			t.FailNow()
		} else {
			t.Log("could not read outputFile", outputFile, err)
			t.FailNow()
		}
	}

	// Validate the output YAML
	validateYAML(t, outputFile, data)

	diff := cmp.Diff(data, got)
	outputStr := "%s\nthe golden file, which can be refreshed via `REFRESH_GOLDEN=true go test ./test/deployer`, is\n%s"
	assert.Empty(t, diff, outputStr, diff, outputFile)

	// Hand the rendered objects to the envtest API server via dry-run Create.
	// The API server runs the same admission/schema validation it would for a
	// real apply, but discards the object — so this catches malformed
	// metadata, label/annotation length limits, schema violations, etc. that
	// the golden-file diff would otherwise let through.
	if envTestCfg != nil {
		validateObjectsAgainstAPIServer(t, ctx, envTestCfg, scheme, gtw.GetNamespace(), deployObjs)
	}

	// Run additional validation if provided
	if tt.Validate != nil {
		tt.Validate(t, string(data))
	}
}

// validateObjectsAgainstAPIServer sends each rendered object to the API server
// with client.DryRunAll. The server validates the object as if it were being
// created (admission webhooks, schema, label/annotation rules, etc.) but does
// not persist it. All errors are collected and reported together so the caller
// sees every problem in one run rather than just the first.
//
// Objects whose GVK has no REST mapping in the test API server (typically
// CRDs that weren't installed, e.g. VPA) are skipped with a log line — the
// goal is to validate the well-known Kubernetes objects the deployer
// produces, not to require every CRD to be present in envtest.
//
// Each object is converted to unstructured.Unstructured before being sent.
// The deployer produces typed objects for some kinds (e.g. PodDisruptionBudget,
// HorizontalPodAutoscaler) that aren't registered in the test scheme, and the
// controller-runtime client would otherwise refuse to encode them. Converting
// to unstructured mirrors what the API server actually receives over the wire
// and makes this helper robust to any kind the deployer might emit.
func validateObjectsAgainstAPIServer(
	t *testing.T,
	ctx context.Context,
	cfg *rest.Config,
	scheme *runtime.Scheme,
	defaultNamespace string,
	objs []client.Object,
) {
	t.Helper()

	ctrlClient, err := client.New(cfg, client.Options{Scheme: scheme})
	require.NoError(t, err, "failed to create controller-runtime client for dry-run validation")

	var errs []error
	for _, obj := range objs {
		gvk := obj.GetObjectKind().GroupVersionKind()
		u := &unstructured.Unstructured{}
		raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj.DeepCopyObject())
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to convert %s %s/%s to unstructured: %w",
				gvk.Kind, obj.GetNamespace(), obj.GetName(), err))
			continue
		}
		u.Object = raw
		u.GetObjectKind().SetGroupVersionKind(gvk)
		// Owner references carry the source Gateway's UID, which the test
		// inputs don't populate. Dry-run admission would reject the reference
		// as malformed; drop it — we're validating the object shape, not the
		// owner graph.
		u.SetOwnerReferences(nil)
		if kubeutils.IsNamespacedGVK(gvk) && u.GetNamespace() == "" {
			u.SetNamespace(defaultNamespace)
		}

		// Validate the object with a dry-run create. If the test inputs already created
		// it, validate it with a dry-run update instead.
		err = ctrlClient.Create(ctx, u, client.DryRunAll)
		if apierrors.IsAlreadyExists(err) {
			existing := &unstructured.Unstructured{}
			existing.SetGroupVersionKind(gvk)
			if err = ctrlClient.Get(ctx, client.ObjectKeyFromObject(u), existing); err == nil {
				u.SetResourceVersion(existing.GetResourceVersion())
				err = ctrlClient.Update(ctx, u, client.DryRunAll)
			}
		}
		if err != nil {
			if meta.IsNoMatchError(err) {
				t.Logf("skipping dry-run for %s/%s: no API server mapping (CRD not installed): %v",
					gvk.Kind, u.GetName(), err)
				continue
			}
			errs = append(errs, fmt.Errorf("API server rejected %s %s/%s: %w",
				gvk.Kind, u.GetNamespace(), u.GetName(), err))
		}
	}
	assert.NoError(t, errors.Join(errs...), "rendered objects must pass API server validation")
}

// elideCurrentRevision checks the bootstrap revision that the pod template's checksum
// names in the generated ConfigMap. It checks that:
//   - INPUT_CONF points the proxy at that revision
//   - the revision holds the same content as envoy.yaml
//
// It then replaces the revision's value with "<envoy.yaml>", so the golden files do
// not hold the bootstrap twice. The keys, the checksum annotation, and any earlier
// revisions are not changed. It returns the pod template's checksum for
// sanitizeOutput, or "" when there is none.
func elideCurrentRevision(t *testing.T, objs []client.Object) string {
	t.Helper()

	// Find the pod template's checksum and the bootstrap path INPUT_CONF gives the proxy.
	var checksum, inputConf string
	for _, obj := range objs {
		dep, ok := obj.(*appsv1.Deployment)
		if !ok {
			continue
		}
		checksum = dep.Spec.Template.Annotations["kgateway.dev/checksum-config"]
		for _, c := range dep.Spec.Template.Spec.Containers {
			for _, env := range c.Env {
				if env.Name == "INPUT_CONF" {
					inputConf = env.Value
				}
			}
		}
	}

	// A proxy without INPUT_CONF reads no revision.
	if inputConf == "" {
		return checksum
	}

	// Check INPUT_CONF names the pod template's revision.
	key := "envoy-" + checksum + ".yaml"
	assert.Equal(t, "/etc/envoy/"+key, inputConf, "INPUT_CONF should name the revision for the pod template's checksum")

	// Check that the revision holds envoy.yaml's content, then replace its value.
	for _, obj := range objs {
		cm, ok := obj.(*corev1.ConfigMap)
		if !ok {
			continue
		}
		bootstrap, ok := cm.Data["envoy.yaml"]
		if !ok {
			continue
		}
		value, ok := cm.Data[key]
		if !assert.True(t, ok, "the generated ConfigMap should hold the revision INPUT_CONF names") {
			continue
		}
		assert.Equal(t, bootstrap, value, "the revision should hold the same content as envoy.yaml")
		cm.Data[key] = "<envoy.yaml>"
	}
	return checksum
}

// checksumPlaceholder stands in the golden files for the pod template's bootstrap checksum.
const checksumPlaceholder = "<checksum>"

// sanitizeOutput replaces checksum, the pod template's bootstrap checksum, with
// "<checksum>" wherever the rendered YAML holds it:
//   - the checksum annotation
//   - the revision key envoy-<checksum>.yaml
//   - INPUT_CONF
//
// The checksum changes with any bootstrap edit, so the golden files do not hold its
// value. elideCurrentRevision checks that the three places agree.
// pkg/kgateway/deployer/checksum_test.go checks that the checksum changes when the
// bootstrap does. An earlier revision's checksum comes from a test's input and is not
// replaced.
//
// The YAML is changed instead of the objects for two reasons:
//   - a ConfigMap key cannot contain "<" or ">"
//   - the objects are also sent to the API server for validation
func sanitizeOutput(got []byte, checksum string) []byte {
	// A pod template without the checksum annotation leaves nothing to replace.
	if checksum == "" {
		return got
	}

	return bytes.ReplaceAll(got, []byte(checksum), []byte(checksumPlaceholder))
}

// objectsToYAML converts a slice of client.Object to YAML bytes, separated by "---"
func objectsToYAML(objs []client.Object) ([]byte, error) {
	var result []byte
	for i, obj := range objs {
		objYAML, err := yaml.Marshal(obj)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			result = append(result, []byte("---\n")...)
		}
		result = append(result, objYAML...)
	}
	return result, nil
}

func DefaultDeployerInputs(dt DeployerTester, commonCols *collections.CommonCollections) *pkgdeployer.Inputs {
	return &pkgdeployer.Inputs{
		Dev:               false,
		CommonCollections: commonCols,
		ControlPlane: pkgdeployer.ControlPlaneInfo{
			XdsHost: "xds.cluster.local",
			XdsPort: 9977,
		},
		ImageInfo: &pkgdeployer.ImageInfo{
			Registry: "ghcr.io",
			Tag:      "v2.1.0-dev",
		},
		GatewayClassName: dt.ClassName,
	}
}

// validateYAML checks that the YAML file is valid:
//
// 1. No lines should end with whitespace. This sometimes means you forgot
// something important, such as handling edge cases when certain values are
// absent, e.g. `foo: {{ bar }}` leads to `foo: ` if bar is the empty string,
// and should probably be handled by omitting `foo:` altogether. If it's not a
// real problem, it's lint that can be quickly fixed.
//
// 2. No blank lines appear, which helps ensure good hygiene around usage of
// helm `indent` and `nindent` template functions.
//
// 3. Each YAML document should round-trip: unmarshaling and then marshaling
// should produce the same YAML content.
func validateYAML(t *testing.T, filename string, data []byte) {
	t.Helper()

	// Check for (1,2)
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		if strings.HasSuffix(line, " ") || strings.HasSuffix(line, "\t") {
			t.Errorf("helm chart produced yaml indicative of a buggy helm chart not handling edge cases: line %d in %s ends with whitespace: %q", i+1, filename, line)
		}
		if line == "" && i+1 != len(lines) {
			t.Errorf("helm chart produced yaml with blank lines; please remove these to help ensure good hygiene around usage of helm template functions indent/nindent: line %d in %s is blank", i+1, filename)
		}
	}

	// (3) Split into YAML documents and verify each one round-trips
	documents := strings.Split(string(data), "\n---\n")
	for i, doc := range documents {
		doc = strings.TrimSpace(doc)
		if doc == "" || doc == "---" {
			continue
		}
		var obj any
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Errorf("helm chart produced invalid yaml: failed to unmarshal document %d in %s: %v", i+1, filename, err)
			continue
		}

		// Verify round-trip: marshal back to YAML and compare
		marshaled, err := yaml.Marshal(obj)
		if err != nil {
			t.Errorf("helm chart produced yaml that cannot be marshaled back: failed to marshal document %d in %s: %v", i+1, filename, err)
			continue
		}

		// Unmarshal round-trip and compare objects (handles key ordering)
		var objRoundTrip any
		if err := yaml.Unmarshal(marshaled, &objRoundTrip); err != nil {
			t.Errorf("helm chart produced yaml that fails to unmarshal after round-trip: document %d in %s: %v", i+1, filename, err)
			continue
		}

		// First check: objects should be semantically equal (order-independent)
		if diff := cmp.Diff(obj, objRoundTrip); diff != "" {
			t.Errorf("helm chart produced yaml that does not round-trip semantically: document %d in %s\nDiff (- original, + after round-trip):\n%s", i+1, filename, diff)
			continue
		}

		// Second check: string comparison to catch implicit null becoming
		// explicit, which could be a mistaken use of '{{- with ... }}'
		// Normalize whitespace but preserve the actual YAML syntax differences
		originalNorm := strings.TrimSpace(doc)
		marshaledNorm := strings.TrimSpace(string(marshaled))

		// Check if marshaled version has explicit 'null' that wasn't in original
		if !strings.Contains(originalNorm, ": null") && strings.Contains(marshaledNorm, ": null") {
			diff := cmp.Diff(originalNorm, marshaledNorm)
			t.Errorf("helm chart produced yaml with implicit null that becomes explicit: document %d in %s\nDiff (- original, + after round-trip):\n%s", i+1, filename, diff)
		}
	}
}
