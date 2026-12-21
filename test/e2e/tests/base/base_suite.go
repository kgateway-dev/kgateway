//go:build e2e

package base

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/stretchr/testify/suite"
	"istio.io/istio/pkg/test/util/assert"
	"istio.io/istio/pkg/test/util/yml"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiserverschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer/yaml"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils"
	"github.com/kgateway-dev/kgateway/v2/test/e2e"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/defaults"
	"github.com/kgateway-dev/kgateway/v2/test/testutils"
)

// GwApiChannel represents the Gateway API release channel
type GwApiChannel string

// Gateway API channel constants
const (
	GwApiChannelStandard     GwApiChannel = "standard"
	GwApiChannelExperimental GwApiChannel = "experimental"
)

// GwApiVersion is its own type to avoid having to import the implementation package in other files.
type GwApiVersion struct {
	semver.Version
}

// GwApiVersionMustParse is a helper function to parse a version string into a GwApiVersion.
func GwApiVersionMustParse(version string) GwApiVersion {
	return GwApiVersion{Version: *semver.MustParse(version)}
}

// Named Gateway API version constants for easy reference
var (
	// TLSRoutes and TCPRoutes were added to experimental in 0.3.0. They are not available in standard as of 1.4.0
	GwApiV0_3_0 = GwApiVersionMustParse("0.3.0")
	// SessionPersistence was added in 1.1.0 experimental and is not available in standard as of 1.4.0
	GwApiV1_1_0 = GwApiVersionMustParse("1.1.0")
	// HTTPRoutes.spec.rules[].name was added in 1.2.0 experimental (added to standard in 1.4.0)
	GwApiV1_2_0 = GwApiVersionMustParse("1.2.0")
	// ListenerSets and CORS filters were added in 1.3.0 experimental.
	GwApiV1_3_0 = GwApiVersionMustParse("1.3.0")
	// BackendTLSPolicy moved to standard/v1 in 1.4.0 and experimental (alpha1v3 version is not supported), HTTPRoutes.spec.rules[].name was added to standard in 1.4.0
	GwApiV1_4_0 = GwApiVersionMustParse("1.4.0")
	// ListenerSet was promoted to gateway.networking.k8s.io/v1 in 1.5.0 and is available in the standard channel.
	GwApiV1_5_0 = GwApiVersionMustParse("1.5.0")
	// TCPRoutes was promoted to gateway.networking.k8s.io/v1 in 1.6.0 and is available in the standard channel.
	GwApiV1_6_0 = GwApiVersionMustParse("1.6.0")
	// SessionPersistence's cookie and header fields replaced sessionName and cookieConfig in 1.7.0 experimental.
	// The -0 prerelease makes 1.7.0 release candidates match.
	GwApiV1_7_0 = GwApiVersionMustParse("1.7.0-0")

	GwApiRequireRouteNames = map[GwApiChannel]*GwApiVersion{
		GwApiChannelExperimental: &GwApiV1_2_0,
		GwApiChannelStandard:     &GwApiV1_4_0,
	}

	GwApiRequireBackendTLSPolicy = map[GwApiChannel]*GwApiVersion{
		GwApiChannelExperimental: &GwApiV1_4_0,
		GwApiChannelStandard:     &GwApiV1_4_0,
	}

	GwApiRequireListenerSets = map[GwApiChannel]*GwApiVersion{
		GwApiChannelExperimental: &GwApiV1_3_0,
		GwApiChannelStandard:     &GwApiV1_5_0,
	}

	GwApiRequireCorsFilters = map[GwApiChannel]*GwApiVersion{
		GwApiChannelExperimental: &GwApiV1_3_0,
	}

	GwApiRequireTlsRoutes = map[GwApiChannel]*GwApiVersion{
		GwApiChannelExperimental: &GwApiV0_3_0,
	}

	// TCPRoute is served as v1alpha2 in experimental before 1.6.0; suites must apply
	// v1alpha2 manifests there (see tcproute.tcpRouteManifestForVersion).
	GwApiRequireTcpRoutes = map[GwApiChannel]*GwApiVersion{
		GwApiChannelExperimental: &GwApiV0_3_0,
		GwApiChannelStandard:     &GwApiV1_6_0,
	}

	// For tests whose manifests use the v1 TCPRoute API, which is only served from 1.6.0.
	GwApiRequireTcpRoutesV1 = map[GwApiChannel]*GwApiVersion{
		GwApiChannelExperimental: &GwApiV1_6_0,
		GwApiChannelStandard:     &GwApiV1_6_0,
	}

	GwApiRequireSessionPersistence = map[GwApiChannel]*GwApiVersion{
		GwApiChannelExperimental: &GwApiV1_1_0,
	}

	GwApiRequireRouteSessionPersistence = map[GwApiChannel]*GwApiVersion{
		GwApiChannelExperimental: &GwApiV1_7_0,
	}

	// Gateway.spec.tls.frontend was added in 1.4.0 experimental
	GwApiRequireFrontendTLSConfig = map[GwApiChannel]*GwApiVersion{
		GwApiChannelExperimental: &GwApiV1_4_0,
	}
)

var (
	currentGwApiVersion *semver.Version
	currentGwApiChannel GwApiChannel
)

// selfManagedGatewayAnnotation is the annotation used to mark a Gateway as self-managed in e2e tests
const selfManagedGatewayAnnotation = "e2e.kgateway.dev/self-managed"

const (
	imagePullerPodPrefix = "image-puller-"
	// imagePullerPodNameMaxLength leaves room for the "-" separator and the 5
	// random characters GenerateName appends within the 63 character limit.
	imagePullerPodNameMaxLength = 63 - 6
	imagePullerPodHashLength    = 12
)

// pulledImages records the images this test process has already pre-pulled
// to each cluster, so later test cases that use the same image skip the
// puller pod.
var pulledImages = newImageSet()

// imageSet holds one entry per (kube context, image). Each entry has its own
// lock so concurrent pulls of the same image wait for the first one instead
// of starting a second puller pod, while different images pull in parallel.
type imageSet struct {
	mu     sync.Mutex
	images map[imageKey]*pulledImage
}

type imageKey struct {
	kubeContext string
	image       string
}

type pulledImage struct {
	mu     sync.Mutex
	pulled bool
}

func newImageSet() *imageSet {
	return &imageSet{images: make(map[imageKey]*pulledImage)}
}

// entry returns the entry for image on the cluster behind kubeContext,
// creating it on first use. Callers hold entry.mu while reading or setting
// pulled.
func (s *imageSet) entry(kubeContext, image string) *pulledImage {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := imageKey{kubeContext: kubeContext, image: image}
	e, ok := s.images[key]
	if !ok {
		e = &pulledImage{}
		s.images[key] = e
	}
	return e
}

// TestCase defines the manifests and resources used by a test or test suite.
type TestCase struct {
	// Manifests contains a list of manifest filenames.
	Manifests []string

	// ManifestsWithTransform maps a manifest filename to a function that transforms its contents before applying it
	ManifestsWithTransform map[string]func(string) string

	// manifestResources contains the resources automatically loaded from the manifest files for
	// this test case.
	manifestResources []client.Object

	// dynamicResources contains the expected dynamically provisioned resources for any Gateways
	// contained in this test case's manifests.
	dynamicResources []client.Object

	// MinGwApiVersion specifies the minimum Gateway API version required per channel.
	// Map key is the channel (GwApiChannelStandard or GwApiChannelExperimental), value is the minimum version.
	// If the map is empty/nil, the test runs on any channel/version.
	// The test will only run if the Gateway API version is >= the specified minimum version.
	// For minimum requirements, if only experimental constraints exist, the test is considered experimental-only and will skip on standard channel.
	// Matching logic based on installed channel:
	//   - experimental: If experimental key exists, check version; otherwise run
	//   - standard: If standard key exists, check version; if only experimental exists, skip; otherwise runs on any standard version.
	MinGwApiVersion map[GwApiChannel]*GwApiVersion

	// MaxGwApiVersion specifies the maximum Gateway API version required per channel.
	// Map key is the channel (GwApiChannelStandard or GwApiChannelExperimental), value is the maximum version.
	// If the map is empty/nil, the test runs on any channel/version.
	// The test will only run if the Gateway API version is < the specified maximum version.
	// Maximum constraints are channel-specific - experimental constraints don't affect standard channel execution.
	// If the maximum version is less than the minimum version, the test will be skipped.
	MaxGwApiVersion map[GwApiChannel]*GwApiVersion
}

type BaseTestingSuite struct {
	suite.Suite
	Ctx              context.Context
	TestInstallation *e2e.TestInstallation
	Setup            TestCase
	TestCases        map[string]*TestCase

	// (Optional) Path of directory (relative to git root) containing the CRDs that will be used to read
	// the objects from the manifests. If empty then defaults to "install/helm/kgateway-crds/templates"
	CrdPath string

	// used internally to parse the manifest files
	gvkToStructuralSchema map[schema.GroupVersionKind]*apiserverschema.Structural

	// gwApiVersion stores the detected Gateway API version (detected once and cached)
	gwApiVersion *semver.Version

	// gwApiChannel stores the detected Gateway API channel (detected once and cached)
	gwApiChannel GwApiChannel

	// MinGwApiVersion specifies the minimum Gateway API version required for this entire suite.
	// This is needed on the suite level, because individual tests are skipped after the suite is setup, and the suite setup may apply manifests that are not compatible with the current Gateway API version.
	// Map key is the channel (GwApiChannelStandard or GwApiChannelExperimental), value is the minimum version.
	// If the map is empty/nil, the suite runs on any channel/version.
	// The suite will only run if the Gateway API version is >= the specified minimum version.
	// For minimum requirements, if only experimental constraints exist, the suite is considered experimental-only and will skip on standard channel.
	// Matching logic based on installed channel:
	//   - experimental: If experimental key exists, check version; otherwise run
	//   - standard: If standard key exists, check version; if only experimental exists, skip; otherwise runs on any standard version.
	MinGwApiVersion map[GwApiChannel]*GwApiVersion

	// setupByVersion allows defining different setup configurations for different GW API versions and channels.
	// The outer map key is the channel (standard or experimental).
	// The inner map key is the minimum version, and the value is the TestCase to use.
	// The system will select the setup with the highest matching version for the current channel.
	// If no setups match, falls back to the Setup field.
	// Example:
	//   setupByVersion: map[GwApiChannel]map[KGatewayVersion]*TestCase{
	//     GwApiChannelExperimental: {
	//       GwApiV1_3_0: &setupExperimentalV1_4,
	//     },
	//     GwApiChannelStandard: {
	//       GwApiV1_3_0: &setupStandardV1_4,
	//     },
	//   }
	setupByVersion map[GwApiChannel]map[GwApiVersion]*TestCase

	// selectedSetup tracks which setup was actually used, so we can clean it up in TearDownSuite
	selectedSetup *TestCase
}

// SuiteOption is a functional option for configuring BaseTestingSuite
type SuiteOption func(*BaseTestingSuite)

// WithMinGwApiVersion sets the minimum Gateway API version requirements for the suite
func WithMinGwApiVersion(minVersions map[GwApiChannel]*GwApiVersion) SuiteOption {
	return func(s *BaseTestingSuite) {
		s.MinGwApiVersion = minVersions
	}
}

// WithSetupByVersion sets version-specific setup configurations for the suite
func WithSetupByVersion(setupByVersion map[GwApiChannel]map[GwApiVersion]*TestCase) SuiteOption {
	return func(s *BaseTestingSuite) {
		s.setupByVersion = setupByVersion
	}
}

func WithCrdPath(crdPath string) SuiteOption {
	return func(s *BaseTestingSuite) {
		s.CrdPath = crdPath
	}
}

// NewBaseTestingSuite returns a BaseTestingSuite that performs all the pre-requisites of upgrading helm installations,
// applying manifests and verifying resources exist before a suite and tests and the corresponding post-run cleanup.
// The pre-requisites for the suite are defined in the setup parameter and for each test in the individual testCase.
func NewBaseTestingSuite(ctx context.Context, testInst *e2e.TestInstallation, setupTestCase TestCase, testCases map[string]*TestCase, opts ...SuiteOption) *BaseTestingSuite {
	suite := &BaseTestingSuite{
		Ctx:              ctx,
		TestInstallation: testInst,
		Setup:            setupTestCase,
		TestCases:        testCases,
	}

	for _, opt := range opts {
		opt(suite)
	}

	return suite
}

// versionChecker is a function type for checking version constraints
type versionChecker func(current, required GwApiVersion) bool

// getChannelRequirements returns the version checker logic for a specific channel
func getChannelRequirements(requirements map[GwApiChannel]*GwApiVersion, channel GwApiChannel, checker versionChecker, isMinRequirement bool) func(GwApiVersion) bool {
	switch channel {
	case GwApiChannelExperimental:
		if requiredVersion, exists := requirements[GwApiChannelExperimental]; exists {
			return func(currentVersion GwApiVersion) bool {
				return checker(currentVersion, *requiredVersion)
			}
		}
		return func(GwApiVersion) bool { return true } // No experimental requirements = matches any experimental

	case GwApiChannelStandard:
		if requiredVersion, exists := requirements[GwApiChannelStandard]; exists {
			return func(currentVersion GwApiVersion) bool {
				return checker(currentVersion, *requiredVersion)
			}
		}
		// If experimental defined but not standard - don't match (test uses experimental-only features)
		// This logic only applies to minimum requirements, not maximum requirements
		if isMinRequirement {
			if _, hasExperimental := requirements[GwApiChannelExperimental]; hasExperimental {
				return func(GwApiVersion) bool { return false }
			}
		}
		return func(GwApiVersion) bool { return true } // No requirements = matches any standard

	default:
		return func(GwApiVersion) bool { return false } // Unknown channel
	}
}

// checkCompatibleWithApiVersion checks if the requirements for a test are satisfied by the current channel/version.
func checkCompatibleWithApiVersion(minRequirements, maxRequirements map[GwApiChannel]*GwApiVersion, currentChannel GwApiChannel, currentVersion GwApiVersion) bool {
	minChecker := func(current, required GwApiVersion) bool {
		return current.GreaterThan(&required.Version) || current.Equal(&required.Version) // >=
	}
	maxChecker := func(current, required GwApiVersion) bool {
		return current.LessThan(&required.Version) // <
	}

	minConstraint := getChannelRequirements(minRequirements, currentChannel, minChecker, true)
	maxConstraint := getChannelRequirements(maxRequirements, currentChannel, maxChecker, false)

	return minConstraint(currentVersion) && maxConstraint(currentVersion)
}

// selectSetup chooses the appropriate setup TestCase based on the current Gateway API version and channel.
// If SetupByVersion is defined, it selects the setup with the highest matching version requirement.
// Otherwise, it returns the default Setup.
func (s *BaseTestingSuite) selectSetup() *TestCase {
	// If versioned setups are not defined, use the default Setup
	if len(s.setupByVersion) == 0 {
		return &s.Setup
	}

	currentVersion := s.getCurrentGwApiVersion()
	currentChannel := s.getCurrentGwApiChannel()

	if currentVersion.Version.String() == "" {
		// Can't determine version, something is wrong
		s.Require().FailNow("cannot determine Gateway API version")
	}

	// Get the version map for the current channel
	versionMap, hasChannel := s.setupByVersion[currentChannel]
	if !hasChannel || len(versionMap) == 0 {
		// No setups defined for this channel, fall back to default
		return &s.Setup
	}

	// Find the highest version that's <= current version
	// Get all version keys and sort in descending order (highest first)
	var versions []GwApiVersion
	for version := range versionMap {
		versions = append(versions, version)
	}
	slices.SortFunc(versions, func(a, b GwApiVersion) int {
		return a.Compare(&b.Version) * -1 // sort in descending order
	})

	// Find the first (highest) version that satisfies the requirement
	for _, minVersion := range versions {
		if currentVersion.GreaterThan(&minVersion.Version) || currentVersion.Equal(&minVersion.Version) {
			return versionMap[minVersion]
		}
	}

	// Fallback to default Setup if no match
	return &s.Setup
}

func (s *BaseTestingSuite) SetupSuite() {
	// Detect and cache Gateway API version and channel once
	s.detectAndCacheGwApiInfo()

	// Check suite-level version requirements before proceeding.
	// Skipping here skips the entire suite: testify calls SetupSuite on the
	// suite-level T before running any test method, so t.Skip aborts the whole
	// suite with a single SKIP rather than skipping each test individually.
	// This must stay above any setup so no (potentially incompatible) resources
	// are applied; TearDownSuite does not run after a SetupSuite skip, which is
	// fine here because nothing was set up.
	if s.SkipSuite() {
		s.T().Skipf("Suite requires Gateway API %s, but current is %s/%s",
			s.MinGwApiVersion, s.getCurrentGwApiChannel(), s.getCurrentGwApiVersion())
	}

	// set up the helpers once and store them on the suite
	s.setupHelpers()

	// Select the appropriate setup based on Gateway API version
	s.selectedSetup = s.selectSetup()
	s.ApplyManifests(s.selectedSetup)
}

func (s *BaseTestingSuite) TearDownSuite() {
	if testutils.ShouldSkipCleanup(s.T()) || s.SkipSuite() {
		return
	}

	// Use the selected setup if available, otherwise fall back to default Setup
	setupToDelete := s.selectedSetup
	s.DeleteManifests(setupToDelete)
}

func (s *BaseTestingSuite) BeforeTest(suiteName, testName string) {
	// apply test-specific manifests
	testCase, ok := s.TestCases[testName]
	if !ok {
		return
	}

	// Check version requirements before applying manifests
	if shouldSkip := s.skipTest(testCase); shouldSkip {
		s.T().Skipf("Test requires Gateway API min %s, max (exclusive) %s, but current is %s/%s",
			testCase.MinGwApiVersion, testCase.MaxGwApiVersion, s.getCurrentGwApiChannel(), s.getCurrentGwApiVersion())
		return
	}

	s.ApplyManifests(testCase)
}

func (s *BaseTestingSuite) AfterTest(suiteName, testName string) {
	if s.T().Failed() && !testutils.ShouldSkipBugReport() {
		s.TestInstallation.PerTestPreFailHandler(s.Ctx, s.T(), testName)
	}

	// Delete test-specific manifests
	testCase, ok := s.TestCases[testName]
	if !ok {
		return
	}

	// Check if the test was skipped due to version requirements
	// If so, don't try to delete resources that were never applied
	if s.skipTest(testCase) || s.SkipSuite() {
		return
	}

	if testutils.ShouldSkipCleanup(s.T()) {
		return
	}
	s.DeleteManifests(testCase)
}

func (s *BaseTestingSuite) GetKubectlOutput(command ...string) string {
	out, _, err := s.TestInstallation.Actions.Kubectl().Execute(s.Ctx, command...)
	s.TestInstallation.AssertionsT(s.T()).Require.NoError(err)

	return out
}

// prePullImages extracts container images from the test case manifests and pre-pulls them
// with a long timeout to avoid flakiness due to slow image pulls or rate limiting.
func (s *BaseTestingSuite) prePullImages(testCase *TestCase) {
	// First load the manifest resources so we can extract images
	s.loadManifestResources(testCase)

	// Extract unique images from pods and deployments
	images := make(map[string]struct{})
	for _, obj := range testCase.manifestResources {
		if pod, ok := obj.(*corev1.Pod); ok {
			for _, container := range pod.Spec.Containers {
				images[container.Image] = struct{}{}
			}
			for _, container := range pod.Spec.InitContainers {
				images[container.Image] = struct{}{}
			}
		} else if deployment, ok := obj.(*appsv1.Deployment); ok {
			for _, container := range deployment.Spec.Template.Spec.Containers {
				images[container.Image] = struct{}{}
			}
			for _, container := range deployment.Spec.Template.Spec.InitContainers {
				images[container.Image] = struct{}{}
			}
		}
	}

	if len(images) == 0 {
		return
	}

	// Pull the images in parallel: each pull is mostly waiting on the node, and a suite can need
	// several (redis and ratelimit, keycloak and httpbin). Failures are reported back here, on the
	// test goroutine, because FailNow must not be called from another goroutine.
	var wg sync.WaitGroup
	errs := make([]error, 0, len(images))
	var errsMu sync.Mutex
	for image := range images {
		wg.Go(func() {
			if err := s.pullImage(image); err != nil {
				errsMu.Lock()
				errs = append(errs, err)
				errsMu.Unlock()
			}
		})
	}
	wg.Wait()
	s.Require().NoError(errors.Join(errs...), "pre-pull images")
}

// pullImage creates a temporary pod to pull the given image with a long timeout.
// Images this process already pulled to the cluster are skipped. The pod gets
// a generated name so concurrent pulls, including from other test processes
// against the same cluster, never share or delete each other's puller pod.
//
// It is safe to call from several goroutines: it reports a failed pull as an error instead of
// failing the test, and only logs otherwise.
func (s *BaseTestingSuite) pullImage(image string) error {
	cluster := s.TestInstallation.ClusterContext
	entry := pulledImages.entry(cluster.KubeContext, image)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.pulled {
		return nil
	}

	start := time.Now()
	pods := cluster.Clientset.CoreV1().Pods("default")
	pullerPod, err := pods.Create(s.Ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: imagePullerPodName(image) + "-",
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			TerminationGracePeriodSeconds: new(int64),
			Containers: []corev1.Container{{
				Name:    "puller",
				Image:   image,
				Command: []string{"true"},
			}},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		s.T().Logf("Warning: failed to create image puller pod for %s: %v", image, err)
		return nil
	}
	podName := pullerPod.Name
	defer func() { _ = pods.Delete(s.Ctx, podName, metav1.DeleteOptions{}) }()

	// Wait for the pod to start or finish, which means the image is on the node. Pulls usually
	// take a second or two, so poll often: a coarse interval rounds every pull up to it.
	var phase corev1.PodPhase
	var lastGetErr error
	err = wait.PollUntilContextTimeout(s.Ctx, 100*time.Millisecond, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		pod, getErr := pods.Get(ctx, podName, metav1.GetOptions{})
		// Retry transient API errors until the timeout, as before; the last one goes in the error.
		lastGetErr = getErr
		if getErr == nil {
			phase = pod.Status.Phase
		}
		return phase == corev1.PodSucceeded || phase == corev1.PodRunning || phase == corev1.PodFailed, nil
	})
	if err != nil {
		return fmt.Errorf("waiting for image %s to be pulled (pod phase %q): %w", image, phase, errors.Join(err, lastGetErr))
	}
	entry.pulled = true
	s.T().Logf("Pre-pulled image %s in %s", image, time.Since(start).Round(time.Millisecond))
	return nil
}

func imagePullerPodName(image string) string {
	safeName := sanitizeDNSName(image)

	hash := sha256.Sum256([]byte(image))
	hashStr := hex.EncodeToString(hash[:])[:imagePullerPodHashLength]

	// Keep the name DNS-safe and <=63 chars while preserving uniqueness across
	// different images that may sanitize or truncate to the same prefix.
	maxSafeNameLength := imagePullerPodNameMaxLength - len(imagePullerPodPrefix) - len(hashStr) - 1
	if len(safeName) > maxSafeNameLength {
		safeName = strings.Trim(safeName[:maxSafeNameLength], "-")
	}

	return fmt.Sprintf("%s%s-%s", imagePullerPodPrefix, safeName, hashStr)
}

func sanitizeDNSName(value string) string {
	value = strings.ToLower(value)

	var builder strings.Builder
	builder.Grow(len(value))

	lastWasDash := false
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			builder.WriteRune(r)
			lastWasDash = false
		case r >= '0' && r <= '9':
			builder.WriteRune(r)
			lastWasDash = false
		case builder.Len() > 0 && !lastWasDash:
			builder.WriteByte('-')
			lastWasDash = true
		}
	}

	return strings.Trim(builder.String(), "-")
}

// ApplyManifests applies the manifests and waits until the resources are created and ready.
func (s *BaseTestingSuite) ApplyManifests(testCase *TestCase) {
	// Pre-pull images to avoid flakiness from slow image pulls or rate
	// limiting. Any remaining flakes will be more obvious as to the root
	// cause.
	s.prePullImages(testCase)

	transformed := make([]string, 0, len(testCase.ManifestsWithTransform))
	for manifest, transform := range testCase.ManifestsWithTransform {
		cur, err := os.ReadFile(manifest)
		s.Require().NoError(err)
		transformed = append(transformed, transform(string(cur)))
	}

	// The Istio client applies each manifest file (and each document of a YAML string)
	// concurrently, so a Namespace declared in one manifest can land after the resources
	// another manifest puts in it, failing with `namespaces "x" not found`. Apply every
	// declared Namespace first; re-applying it with the rest below is a no-op.
	var namespaces []string
	for _, manifest := range testCase.Manifests {
		d, err := os.ReadFile(manifest)
		s.Require().NoError(err)
		ns, _ := splitNamespaceResources(s.T(), string(d))
		namespaces = append(namespaces, ns...)
	}
	for _, content := range transformed {
		ns, _ := splitNamespaceResources(s.T(), content)
		namespaces = append(namespaces, ns...)
	}
	if len(namespaces) > 0 {
		err := s.TestInstallation.ClusterContext.IstioClient.ApplyYAMLContents("", namespaces...)
		s.Require().NoError(err, "namespaces from manifests %v", testCase.Manifests)
	}

	// apply the manifests
	err := s.TestInstallation.ClusterContext.IstioClient.ApplyYAMLFiles("", testCase.Manifests...)
	s.Require().NoError(err, "manifests %v", testCase.Manifests)

	for _, content := range transformed {
		err = s.TestInstallation.ClusterContext.IstioClient.ApplyYAMLContents("", content)
		s.Require().NoError(err)
	}

	// parse the expected resources and dynamic resources from the manifests, and wait until the resources are created.
	// we must wait until the resources from the manifest exist on the cluster before calling loadDynamicResources,
	// because in order to determine what dynamic resources are expected, certain resources (e.g. Gateways and
	// GatewayParameters) must already exist on the cluster.
	s.loadManifestResources(testCase)
	s.TestInstallation.AssertionsT(s.T()).EventuallyObjectsExist(s.Ctx, testCase.manifestResources...)
	s.loadDynamicResources(testCase)
	s.TestInstallation.AssertionsT(s.T()).EventuallyObjectsExist(s.Ctx, testCase.dynamicResources...)

	// wait until pods are ready; this assumes that pods use a well-known label
	// app.kubernetes.io/name=<name>
	allResources := slices.Concat(testCase.manifestResources, testCase.dynamicResources)
	for _, resource := range allResources {
		var ns, name string
		if pod, ok := resource.(*corev1.Pod); ok {
			ns = pod.Namespace
			name = pod.Name
		} else if deployment, ok := resource.(*appsv1.Deployment); ok {
			ns = deployment.Namespace
			name = deployment.Name
		} else if daemonSet, ok := resource.(*appsv1.DaemonSet); ok {
			ns = daemonSet.Namespace
			name = daemonSet.Name
		} else {
			continue
		}
		s.TestInstallation.AssertionsT(s.T()).EventuallyPodsRunning(s.Ctx, ns, metav1.ListOptions{
			LabelSelector: fmt.Sprintf("%s=%s", defaults.WellKnownAppLabel, name),
			// Provide a longer timeout as the pod needs to be pulled and pass HCs
		}, time.Second*60, time.Millisecond*500)
	}
}

var decUnstructured = yaml.NewDecodingSerializer(unstructured.UnstructuredJSONScheme)

// stripNamespaceResources returns the concatenated manifest contents with any Namespace
// resources removed.
func stripNamespaceResources(t *testing.T, manifests ...string) string {
	cfgs := []string{}
	for _, manifest := range manifests {
		d, err := os.ReadFile(manifest)
		assert.NoError(t, err)
		cfgs = append(cfgs, stripNamespaceResourcesFromContent(t, string(d)))
	}
	return strings.Join(cfgs, "\n---\n")
}

// stripNamespaceResourcesFromContent returns the manifest content with any Namespace
// resources removed.
func stripNamespaceResourcesFromContent(t *testing.T, content string) string {
	_, rest := splitNamespaceResources(t, content)
	return strings.Join(rest, "\n---\n")
}

// splitNamespaceResources splits the manifest content into its Namespace documents and
// all other documents. Documents without a kind are dropped.
func splitNamespaceResources(t *testing.T, content string) (namespaces, rest []string) {
	for _, y := range yml.SplitString(content) {
		obj := &unstructured.Unstructured{}
		_, gvk, err := decUnstructured.Decode([]byte(y), nil, obj)
		if runtime.IsMissingKind(err) {
			continue
		}
		assert.NoError(t, err)
		if gvk != nil && gvk.Kind == "Namespace" {
			namespaces = append(namespaces, y)
		} else {
			rest = append(rest, y)
		}
	}
	return namespaces, rest
}

// DeleteManifests deletes the non-namespace resources in the manifests (fire-and-forget, no wait).
// Namespace resources are intentionally skipped: namespaces are slow to delete, and deleting one
// here would race the follow-up apply on a test retry. Namespaces belong to the base-level
// manifests applied by SetupBaseConfig, whose teardown deletes them and whose setup waits out any
// still terminating from a previous run.
//
// Deletion goes through the Istio client (not client.Delete on parsed objects) so that resources
// whose manifests omit metadata.namespace are resolved to the same default namespace the apply used.
func (s *BaseTestingSuite) DeleteManifests(testCase *TestCase) {
	nf := stripNamespaceResources(s.T(), testCase.Manifests...)
	fp := filepath.Join(s.TestInstallation.GeneratedFiles.TempDir, "delete_manifests.yaml")
	s.Require().NoError(os.WriteFile(fp, []byte(nf), 0o600))
	s.Require().NoError(s.TestInstallation.ClusterContext.IstioClient.DeleteYAMLFiles("", fp))

	if len(testCase.ManifestsWithTransform) == 0 {
		return
	}

	transformedCfgs := []string{}
	for manifest, transform := range testCase.ManifestsWithTransform {
		d, err := os.ReadFile(manifest)
		s.Require().NoError(err)
		transformedCfgs = append(transformedCfgs, stripNamespaceResourcesFromContent(s.T(), transform(string(d))))
	}
	transformedFp := filepath.Join(s.TestInstallation.GeneratedFiles.TempDir, "delete_transformed_manifests.yaml")
	s.Require().NoError(os.WriteFile(transformedFp, []byte(strings.Join(transformedCfgs, "\n---\n")), 0o600))
	s.Require().NoError(s.TestInstallation.ClusterContext.IstioClient.DeleteYAMLFiles("", transformedFp))
}

func (s *BaseTestingSuite) setupHelpers() {
	if s.CrdPath == "" {
		s.CrdPath = testutils.CRDPath
	}
	var err error
	s.gvkToStructuralSchema, err = testutils.GetStructuralSchemasForAllCharts()
	s.Require().NoError(err)
}

// loadManifestResources populates the `manifestResources` for the given test case, by parsing each
// manifest file into a list of resources
func (s *BaseTestingSuite) loadManifestResources(testCase *TestCase) {
	if len(testCase.manifestResources) > 0 {
		// resources have already been loaded
		return
	}

	var resources []client.Object
	for _, manifest := range testCase.Manifests {
		objs, err := testutils.LoadFromFiles(manifest, s.TestInstallation.ClusterContext.Client.Scheme(), s.gvkToStructuralSchema)
		s.Require().NoError(err)
		resources = append(resources, objs...)
	}
	for manifest, transform := range testCase.ManifestsWithTransform {
		// we don't need to transform the resource since the transformation applies to the spec and not object metadata,
		// which ensures that parsed Go objects in manifestResources can be used normally
		objs, err := testutils.LoadFromFileWithTransform(manifest, s.TestInstallation.ClusterContext.Client.Scheme(), s.gvkToStructuralSchema, transform)
		s.Require().NoError(err)
		resources = append(resources, objs...)
	}
	testCase.manifestResources = resources
}

// loadDynamicResources populates the `dynamicResources` for the given test case. For each Gateway
// in the test case, if it is not self-managed, then the expected dynamically provisioned resources
// are added to dynamicResources.
//
// This should only be called *after* loadManifestResources has been called and we have waited
// for all the manifest objects to be created. This is because the "is self-managed" check requires
// any dependent Gateways and GatewayParameters to exist on the cluster already.
func (s *BaseTestingSuite) loadDynamicResources(testCase *TestCase) {
	if len(testCase.dynamicResources) > 0 {
		// resources have already been loaded
		return
	}

	var dynamicResources []client.Object
	for _, obj := range testCase.manifestResources {
		if gw, ok := obj.(*gwv1.Gateway); ok {
			selfManaged := IsSelfManagedGateway(gw)

			// if the gateway is not self-managed, then we expect a proxy workload and service
			// to be created, so add them to the dynamic resource list
			if !selfManaged {
				proxyObjectMeta := metav1.ObjectMeta{
					Name:      kubeutils.SafeGatewayLabelValue(gw.GetName()),
					Namespace: gw.GetNamespace(),
				}
				var workload client.Object = &appsv1.Deployment{ObjectMeta: proxyObjectMeta}
				if s.proxyWorkloadKind(gw) == kgateway.WorkloadKindDaemonSet {
					workload = &appsv1.DaemonSet{ObjectMeta: proxyObjectMeta}
				}
				proxyResources := []client.Object{
					workload,
					&corev1.Service{ObjectMeta: proxyObjectMeta},
				}
				dynamicResources = append(dynamicResources, proxyResources...)
			}
		}
	}
	testCase.dynamicResources = dynamicResources
}

// proxyWorkloadKind returns the workload kind the deployer provisions for gw:
// the kind set on the Gateway's GatewayParameters, else on its GatewayClass's,
// else Deployment.
func (s *BaseTestingSuite) proxyWorkloadKind(gw *gwv1.Gateway) kgateway.WorkloadKind {
	c := s.TestInstallation.ClusterContext.Client
	kindOf := func(name, namespace string) *kgateway.WorkloadKind {
		gwp := &kgateway.GatewayParameters{}
		if err := c.Get(s.Ctx, client.ObjectKey{Name: name, Namespace: namespace}, gwp); err != nil {
			return nil
		}
		return gwp.Spec.Kube.GetWorkloadKind()
	}

	if ref := gw.Spec.Infrastructure; ref != nil && ref.ParametersRef != nil &&
		string(ref.ParametersRef.Group) == kgateway.GroupName && ref.ParametersRef.Kind == "GatewayParameters" {
		if kind := kindOf(ref.ParametersRef.Name, gw.GetNamespace()); kind != nil {
			return *kind
		}
	}
	gwc := &gwv1.GatewayClass{}
	if err := c.Get(s.Ctx, client.ObjectKey{Name: string(gw.Spec.GatewayClassName)}, gwc); err == nil {
		if ref := gwc.Spec.ParametersRef; ref != nil &&
			string(ref.Group) == kgateway.GroupName && ref.Kind == "GatewayParameters" && ref.Namespace != nil {
			if kind := kindOf(ref.Name, string(*ref.Namespace)); kind != nil {
				return *kind
			}
		}
	}
	return kgateway.WorkloadKindDeployment
}

func IsSelfManagedGateway(gw *gwv1.Gateway) bool {
	val, ok := gw.Annotations[selfManagedGatewayAnnotation]
	return ok && strings.EqualFold(val, "true")
}

// DetectGwApiInfo reads the installed Gateway CRD annotations to determine the Gateway API
// channel and version. It is the standalone form of the detection cached during suite setup,
// so callers that run before any suite (e.g. base config setup in TestKgateway) can select
// version-appropriate manifests.
func DetectGwApiInfo(ctx context.Context, c client.Client) (GwApiChannel, GwApiVersion, error) {
	crd := &apiextensionsv1.CustomResourceDefinition{}
	if err := c.Get(ctx, client.ObjectKey{Name: "gateways.gateway.networking.k8s.io"}, crd); err != nil {
		return "", GwApiVersion{}, fmt.Errorf("failed to get Gateway CRD to detect Gateway API version/channel: %w", err)
	}

	channel, hasChannel := crd.Annotations["gateway.networking.k8s.io/channel"]
	if !hasChannel {
		return "", GwApiVersion{}, errors.New("Gateway CRD missing 'gateway.networking.k8s.io/channel' annotation")
	}

	versionStr, hasVersion := crd.Annotations["gateway.networking.k8s.io/bundle-version"]
	if !hasVersion {
		return "", GwApiVersion{}, errors.New("Gateway CRD missing 'gateway.networking.k8s.io/bundle-version' annotation")
	}

	version, err := semver.NewVersion(versionStr)
	if err != nil {
		return "", GwApiVersion{}, fmt.Errorf("failed to parse Gateway API version %q: %w", versionStr, err)
	}

	return GwApiChannel(channel), GwApiVersion{Version: *version}, nil
}

// SupportsListenerSets reports whether the given Gateway API channel/version implements ListenerSets
func SupportsListenerSets(channel GwApiChannel, version GwApiVersion) bool {
	return checkCompatibleWithApiVersion(GwApiRequireListenerSets, nil, channel, version)
}

// detectAndCacheGwApiInfo detects the Gateway API version and channel from installed CRDs
// and caches the results. This is called once during suite setup.
func (s *BaseTestingSuite) detectAndCacheGwApiInfo() {
	channel, version, err := DetectGwApiInfo(s.Ctx, s.TestInstallation.ClusterContext.Client)
	s.Require().NoError(err)

	s.gwApiChannel = channel
	s.gwApiVersion = &version.Version
	currentGwApiVersion = &version.Version
	currentGwApiChannel = channel
}

// getCurrentGwApiChannel returns the cached Gateway API channel
func (s *BaseTestingSuite) getCurrentGwApiChannel() GwApiChannel {
	return s.gwApiChannel
}

// CurrentGwApiVersion returns the Gateway API version detected for this suite.
// It is only valid once SetupSuite has run.
func (s *BaseTestingSuite) CurrentGwApiVersion() GwApiVersion {
	return s.getCurrentGwApiVersion()
}

// getCurrentGwApiVersion returns the cached Gateway API version
func (s *BaseTestingSuite) getCurrentGwApiVersion() GwApiVersion {
	return GwApiVersion{Version: *s.gwApiVersion}
}

// skipTest determines if a test should be skipped based on channel/version requirements.
// This is the inverse of requirementsMatch - we skip if requirements are NOT met.
func (s *BaseTestingSuite) skipTest(testCase *TestCase) bool {
	if len(testCase.MinGwApiVersion) == 0 && len(testCase.MaxGwApiVersion) == 0 {
		return false // No requirements = run on any channel/version
	}

	currentVersion := s.getCurrentGwApiVersion()
	currentChannel := s.getCurrentGwApiChannel()

	if currentVersion.Version.String() == "" {
		s.Require().FailNow("cannot determine Gateway API version")
	}

	// Use checkCompatibleWithApiVersion and invert the result
	return !checkCompatibleWithApiVersion(testCase.MinGwApiVersion, testCase.MaxGwApiVersion, currentChannel, currentVersion)
}

// SkipSuite determines if the entire suite should be skipped based on suite-level minimum version requirements.
func (s *BaseTestingSuite) SkipSuite() bool {
	if len(s.MinGwApiVersion) == 0 {
		return false // No requirements = run on any channel/version
	}

	currentVersion := s.getCurrentGwApiVersion()
	currentChannel := s.getCurrentGwApiChannel()

	if currentVersion.Version.String() == "" {
		s.Require().FailNow("cannot determine Gateway API version")
	}

	// Use checkCompatibleWithApiVersion with empty max requirements (only check min)
	return !checkCompatibleWithApiVersion(s.MinGwApiVersion, nil, currentChannel, currentVersion)
}

// CheckSkipSuiteBeforeSetup detects and caches the Gateway API version/channel,
// then reports whether the suite should be skipped due to unmet minimum-version
// requirements. SetupSuite performs the same detection and skip check, but a
// suite that overrides SetupSuite to apply resources before delegating must run
// the check first: TearDownSuite does not run after a SetupSuite skip, so any
// resources applied ahead of the skip would leak. Detection is idempotent, so
// the subsequent base SetupSuite call repeats it harmlessly.
func (s *BaseTestingSuite) CheckSkipSuiteBeforeSetup() bool {
	s.detectAndCacheGwApiInfo()
	return s.SkipSuite()
}
