package envoyinit

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/testing/protocmp"
	"sigs.k8s.io/yaml"

	"github.com/kgateway-dev/kgateway/v2/internal/envoyinit/pkg/utils"
	// Register the Envoy types used in typed_config attributes, so decodeBootstrap can
	// parse them.
	_ "github.com/kgateway-dev/kgateway/v2/pkg/utils/filter_types"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/protoutils"
)

// runEnvoyEnv makes TestMain call RunEnvoy instead of running the tests. RunEnvoy
// replaces its process with Envoy, so a test runs it by starting the test binary again
// with this env var set.
const runEnvoyEnv = "ENVOYINIT_TEST_RUN_ENVOY"

// fakeEnvoyScript stands in for Envoy. It prints each of its arguments followed by a NUL
// character, so a test can read the arguments that RunEnvoy passed.
const fakeEnvoyScript = `#!/bin/sh
printf '%s\0' "$@"
`

// testBootstrap has a listener with typed configs. Three of its values look like Go
// templates: two valid templates and a malformed one.
const testBootstrap = `
node:
  id: "{{ .PodName }}"
  cluster: "{{ unclosed"
static_resources:
  listeners:
  - name: prometheus_listener
    address:
      socket_address:
        address: 127.0.0.1
        port_value: 9091
    filter_chains:
    - filters:
      - name: envoy.filters.network.http_connection_manager
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
          stat_prefix: prometheus
          route_config:
            name: prometheus_route
            virtual_hosts:
            - name: prometheus_host
              domains: ["*"]
              routes:
              - match:
                  prefix: /metrics
                route:
                  cluster: admin_port_cluster
                  prefix_rewrite: "{{ .PodNamespace }}"
          http_filters:
          - name: envoy.filters.http.router
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
`

func TestMain(m *testing.M) {
	if os.Getenv(runEnvoyEnv) != "" {
		RunEnvoy(GetEnvoyExecutable(), GetInputConfigPath(), GetOutputConfigPath())
		// RunEnvoy replaces the process or exits. Stop here if it returns, so the
		// subprocess does not run the tests.
		panic("RunEnvoy returned")
	}
	os.Exit(m.Run())
}

// TestRunEnvoyPassesBootstrapToEnvoy checks that the bootstrap Envoy gets is the input
// bootstrap with only the node locality and the system CA secret added. The input has
// values that look like Go templates, and Envoy should get them unchanged.
func TestRunEnvoyPassesBootstrapToEnvoy(t *testing.T) {
	tests := []struct {
		name         string
		env          []string
		wantLocality *envoycorev3.Locality
	}{
		{
			// With no locality to add, locality.AddToBootstrap returns the bootstrap
			// bytes unchanged.
			name: "without a locality",
		},
		{
			// With a locality, locality.AddToBootstrap decodes the bootstrap and
			// encodes it again as YAML.
			name:         "with a locality",
			env:          []string{"KGATEWAY_NODE_REGION=region-1", "KGATEWAY_NODE_ZONE=zone-a"},
			wantLocality: &envoycorev3.Locality{Region: "region-1", Zone: "zone-a"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Run RunEnvoy and decode the bootstrap that Envoy gets.
			run := runEnvoyOnBootstrap(t, testBootstrap, tt.env, nil)
			require.Len(t, run.envoyArgs, 2, "Envoy should get the flag and the config")
			assert.Equal(t, "--config-yaml", run.envoyArgs[0], "Envoy should get the config in --config-yaml")
			got := decodeBootstrap(t, run.envoyArgs[1])
			assert.Equal(t, "{{ .PodName }}", got.GetNode().GetId(), "text that looks like a template should reach Envoy unchanged")

			// Build the bootstrap that Envoy should get: the input with the locality and
			// the system CA secret. RunEnvoy adds the secret only when the machine running
			// the test has a CA bundle.
			want := decodeBootstrap(t, testBootstrap)
			want.GetNode().Locality = tt.wantLocality
			if caPath, _ := getOSRootFilePath(); caPath != "" {
				want.GetStaticResources().Secrets = append(want.GetStaticResources().GetSecrets(), &envoytlsv3.Secret{
					Name: utils.SystemCaSecretName,
					Type: &envoytlsv3.Secret_ValidationContext{
						ValidationContext: &envoytlsv3.CertificateValidationContext{
							TrustedCa: &envoycorev3.DataSource{
								Specifier: &envoycorev3.DataSource_Filename{Filename: caPath},
							},
						},
					},
				})
			}

			// Check that nothing else differs from the input.
			assert.Empty(t, cmp.Diff(want, got, protocmp.Transform()), "Envoy should get the input bootstrap with only the locality and the system CA secret added")
		})
	}
}

func TestRunEnvoyPassesArgumentsToEnvoy(t *testing.T) {
	run := runEnvoyOnBootstrap(t, testBootstrap, nil, []string{"--log-level", "debug"})
	require.Len(t, run.envoyArgs, 4, "Envoy should get the flag, the config and both arguments")
	assert.Equal(t, "--config-yaml", run.envoyArgs[0], "the config should come before the other arguments")
	assert.Equal(t, []string{"--log-level", "debug"}, run.envoyArgs[2:], "the arguments should follow the config unchanged")
}

func TestRunEnvoyWritesConfigToOutputFile(t *testing.T) {
	run := runEnvoyOnBootstrap(t, testBootstrap, nil, nil)
	require.Len(t, run.envoyArgs, 2, "Envoy should get the flag and the config")
	written, err := os.ReadFile(run.outputPath)
	require.NoError(t, err, "the output file should be written")
	assert.Equal(t, run.envoyArgs[1], string(written), "the output file should have the config that Envoy gets")
}

// TestRunEnvoyFailsWhenInputFileIsMissing checks the exit code and message that the
// envoy-wrapper container-structure test (test/container-structure/envoy-wrapper.yaml)
// relies on.
func TestRunEnvoyFailsWhenInputFileIsMissing(t *testing.T) {
	// Run RunEnvoy on a bootstrap file that does not exist.
	dir := t.TempDir()
	stdout, stderr, err := runEnvoySubprocess(t, filepath.Join(dir, "missing.yaml"), filepath.Join(dir, "envoy-out.yaml"), nil, nil)

	// Check that envoyinit exits with code 1 and the message, and does not start Envoy.
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, "RunEnvoy should exit with an error")
	assert.Equal(t, 1, exitErr.ExitCode(), "RunEnvoy should exit with code 1")
	assert.Contains(t, stderr, "initializer failed", "the log should say that envoyinit failed")
	assert.Empty(t, stdout, "Envoy should not be started")
}

// TestRunEnvoyFailsWhenBootstrapIsNotYaml checks the message an operator sees when the
// pod has a locality and the bootstrap file is not valid YAML.
func TestRunEnvoyFailsWhenBootstrapIsNotYaml(t *testing.T) {
	// Run RunEnvoy on a malformed bootstrap. A zone is set, so locality.AddToBootstrap
	// decodes the bootstrap.
	dir := t.TempDir()
	inputPath := writeBootstrapFile(t, dir, "node: [unclosed")
	env := []string{"KGATEWAY_NODE_ZONE=zone-a"}
	stdout, stderr, err := runEnvoySubprocess(t, inputPath, filepath.Join(dir, "envoy-out.yaml"), env, nil)

	// Check that envoyinit exits with code 1, names the step and the bootstrap file, and
	// does not start Envoy.
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, "RunEnvoy should exit with an error")
	assert.Equal(t, 1, exitErr.ExitCode(), "RunEnvoy should exit with code 1")
	assert.Contains(t, stderr, "initializer failed: could not add the node locality to the bootstrap "+inputPath, "the log should name the step and the bootstrap file")
	assert.Empty(t, stdout, "Envoy should not be started")
}

// TestRunEnvoyStartsEnvoyWhenOutputFileCannotBeWritten checks that a failed write of the
// output file does not stop Envoy from starting. RunEnvoy writes the file for debugging,
// and the write fails on a read-only root filesystem.
func TestRunEnvoyStartsEnvoyWhenOutputFileCannotBeWritten(t *testing.T) {
	// Run RunEnvoy with an output file in a directory that does not exist.
	dir := t.TempDir()
	inputPath := writeBootstrapFile(t, dir, testBootstrap)
	outputPath := filepath.Join(dir, "missing-dir", "envoy-out.yaml")
	stdout, stderr, err := runEnvoySubprocess(t, inputPath, outputPath, nil, nil)

	// Check that Envoy is started with the config and that no output file is written.
	require.NoErrorf(t, err, "RunEnvoy should start Envoy, stderr: %s", stderr)
	envoyArgs := fakeEnvoyArgs(stdout)
	require.Len(t, envoyArgs, 2, "Envoy should get the flag and the config")
	assert.Equal(t, "--config-yaml", envoyArgs[0], "Envoy should get the config in --config-yaml")
	assert.NoFileExists(t, outputPath, "the output file should not be written")
}

const testCAPath = "/etc/ssl/certs/ca-certificates.crt"

// systemCASecret is the secret addSystemCASecret appends, as a generic map.
var systemCASecret = map[string]any{
	"name": "SYSTEM_CA_CERT",
	"validation_context": map[string]any{
		"trusted_ca": map[string]any{"filename": testCAPath},
	},
}

func TestAddSystemCASecretAppendsToSecrets(t *testing.T) {
	// A bootstrap with an existing secret and a static cluster.
	in := []byte(`
static_resources:
  secrets:
  - name: existing
    validation_context:
      trusted_ca: {filename: /etc/existing.crt}
  clusters:
  - name: xds_cluster
    connect_timeout: 5s
`)

	// The secret is appended after the existing one, and the cluster is untouched.
	out, err := addSystemCASecret(in, testCAPath)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"static_resources": map[string]any{
			"secrets": []any{
				map[string]any{
					"name": "existing",
					"validation_context": map[string]any{
						"trusted_ca": map[string]any{"filename": "/etc/existing.crt"},
					},
				},
				systemCASecret,
			},
			"clusters": []any{
				map[string]any{"name": "xds_cluster", "connect_timeout": "5s"},
			},
		},
	}, decodeYAML(t, out))

	// The result still parses as a Bootstrap, with the secret Envoy expects.
	secrets := decodeBootstrap(t, string(out)).GetStaticResources().GetSecrets()
	require.Len(t, secrets, 2, "the bootstrap should have the existing secret and the system CA secret")
	assert.Equal(t, "SYSTEM_CA_CERT", secrets[1].GetName())
	assert.Equal(t, testCAPath, secrets[1].GetValidationContext().GetTrustedCa().GetFilename())
}

func TestAddSystemCASecretCreatesStaticResources(t *testing.T) {
	// A bootstrap without static_resources gets one holding only the secret.
	out, err := addSystemCASecret([]byte("node: {id: proxy}\n"), testCAPath)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"node":             map[string]any{"id": "proxy"},
		"static_resources": map[string]any{"secrets": []any{systemCASecret}},
	}, decodeYAML(t, out))

	// An empty bootstrap gets the same.
	out, err = addSystemCASecret(nil, testCAPath)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"static_resources": map[string]any{"secrets": []any{systemCASecret}},
	}, decodeYAML(t, out))
}

func TestAddSystemCASecretUsesCamelCase(t *testing.T) {
	// A bootstrap that spells the field staticResources keeps that spelling, so the
	// field is not set twice.
	out, err := addSystemCASecret([]byte("staticResources:\n  clusters: []\n"), testCAPath)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"staticResources": map[string]any{
			"clusters": []any{},
			"secrets":  []any{systemCASecret},
		},
	}, decodeYAML(t, out))
}

func TestAddSystemCASecretKeepsUnknownFieldsAndNumbers(t *testing.T) {
	// Each of these keeps its value, because the bootstrap is not parsed as a proto and
	// integers are not rounded through float64:
	//   - a field no Envoy proto has
	//   - an unregistered extension type
	//   - an integer too large for a float64
	in := []byte(`
field_from_a_newer_envoy: 9007199254740993
bootstrap_extensions:
- name: custom
  typed_config:
    "@type": type.googleapis.com/example.NotRegistered
    value: 1
`)
	out, err := addSystemCASecret(in, testCAPath)
	require.NoError(t, err)
	assert.Contains(t, string(out), "field_from_a_newer_envoy: 9007199254740993\n")
	assert.Contains(t, string(out), "'@type': type.googleapis.com/example.NotRegistered")
}

func TestAddSystemCASecretRejectsWrongShapes(t *testing.T) {
	// static_resources must be a mapping.
	_, err := addSystemCASecret([]byte("static_resources: [a]\n"), testCAPath)
	assert.EqualError(t, err, "the bootstrap's static_resources is not a mapping")

	// secrets must be a list.
	_, err = addSystemCASecret([]byte("staticResources:\n  secrets: {a: b}\n"), testCAPath)
	assert.EqualError(t, err, "the bootstrap's staticResources.secrets is not a list")

	// The bootstrap must be a mapping.
	_, err = addSystemCASecret([]byte("- a\n"), testCAPath)
	assert.ErrorContains(t, err, "the bootstrap is not a YAML mapping")
}

func TestWaitForFilePresent(t *testing.T) {
	// Write the bootstrap file before waiting.
	path := filepath.Join(t.TempDir(), "envoy-abc.yaml")
	require.NoError(t, os.WriteFile(path, []byte("node: {}"), 0o600))

	// The wait returns without polling or logging.
	var logs []string
	waitForFile(path, time.Hour, os.Stat, func(format string, _ ...any) { logs = append(logs, format) })
	assert.Empty(t, logs, "a present file should not be waited for")
}

func TestWaitForFileAppearsLater(t *testing.T) {
	// Report the file missing for the first three checks.
	path := "/etc/envoy/envoy-abc.yaml"
	calls := 0
	stat := func(name string) (fs.FileInfo, error) {
		calls++
		assert.Equal(t, path, name)
		if calls <= 3 {
			return nil, fs.ErrNotExist
		}
		return nil, nil
	}

	// The wait returns once the file is found, logging the start and the end.
	var logs []string
	waitForFile(path, time.Millisecond, stat, func(format string, _ ...any) { logs = append(logs, format) })
	assert.Equal(t, 4, calls, "the wait should check until the file is found")
	assert.Len(t, logs, 2, "the wait should log when it starts and when the file appears")
}

func TestWaitForFileOtherError(t *testing.T) {
	// Fail the check with an error other than a missing file.
	calls := 0
	stat := func(string) (fs.FileInfo, error) {
		calls++
		return nil, fs.ErrPermission
	}

	// The wait returns at once, leaving the read to report the error.
	waitForFile("/etc/envoy/envoy-abc.yaml", time.Hour, stat, func(string, ...any) {})
	assert.Equal(t, 1, calls, "only a missing file should be waited for")
}

func TestWaitForInputConfigWithoutEnv(t *testing.T) {
	// Leave INPUT_CONF unset and point at a file that never appears.
	t.Setenv(inputConfigPathEnv, "")
	configDir := t.TempDir()
	path := filepath.Join(configDir, "envoy.yaml")

	// The wait returns at once.
	done := startWaitForInputConfig(path, configDir)
	require.Eventually(t, isClosed(done), 5*time.Second, 10*time.Millisecond, "without INPUT_CONF the default path should not be waited for")
}

func TestWaitForInputConfigOutsideConfigDir(t *testing.T) {
	// Set INPUT_CONF to a file that never appears, outside the directory the generated
	// ConfigMap is mounted at.
	path := filepath.Join(t.TempDir(), "envoy.yaml")
	t.Setenv(inputConfigPathEnv, path)

	// The wait returns at once, so reading the file reports that it is missing.
	done := startWaitForInputConfig(path, t.TempDir())
	require.Eventually(t, isClosed(done), 5*time.Second, 10*time.Millisecond, "a file outside the generated ConfigMap's mount should not be waited for")
}

func TestWaitForInputConfigWithEnv(t *testing.T) {
	// Set INPUT_CONF to a file that does not exist yet, in the directory the generated
	// ConfigMap is mounted at.
	configDir := t.TempDir()
	path := filepath.Join(configDir, "envoy-abc.yaml")
	t.Setenv(inputConfigPathEnv, path)

	// Start waiting, and check the wait has not returned.
	done := startWaitForInputConfig(path, configDir)
	assert.Never(t, isClosed(done), 1500*time.Millisecond, 100*time.Millisecond, "the wait should last while the file is missing")

	// Write the file, and check that the wait returns.
	require.NoError(t, os.WriteFile(path, []byte("node: {}"), 0o600))
	require.Eventually(t, isClosed(done), 5*time.Second, 10*time.Millisecond, "the wait should return once the file appears")
}

// startWaitForInputConfig runs waitForInputConfig in a goroutine and returns a channel
// that is closed when it returns.
func startWaitForInputConfig(path, configDir string) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		waitForInputConfig(path, configDir)
		close(done)
	}()
	return done
}

// isClosed returns a condition that reports whether ch is closed.
func isClosed(ch <-chan struct{}) func() bool {
	return func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
}

// envoyRun is the result of a RunEnvoy call that started Envoy.
type envoyRun struct {
	// envoyArgs are the arguments that RunEnvoy passed to Envoy.
	envoyArgs []string
	// outputPath is the file that RunEnvoy writes the config to.
	outputPath string
}

// runEnvoyOnBootstrap writes bootstrapYaml to a file and runs RunEnvoy on it in a
// subprocess, as runEnvoySubprocess describes. It fails the test when RunEnvoy does not
// start Envoy.
func runEnvoyOnBootstrap(t *testing.T, bootstrapYaml string, env, args []string) envoyRun {
	t.Helper()

	// Write the bootstrap file.
	dir := t.TempDir()
	inputPath := writeBootstrapFile(t, dir, bootstrapYaml)
	outputPath := filepath.Join(dir, "envoy-out.yaml")

	// Run RunEnvoy and split the fake Envoy's output into its arguments.
	stdout, stderr, err := runEnvoySubprocess(t, inputPath, outputPath, env, args)
	require.NoErrorf(t, err, "RunEnvoy should start Envoy, stderr: %s", stderr)

	return envoyRun{envoyArgs: fakeEnvoyArgs(stdout), outputPath: outputPath}
}

// writeBootstrapFile writes bootstrapYaml to a file in dir and returns the file's path.
func writeBootstrapFile(t *testing.T, dir, bootstrapYaml string) string {
	t.Helper()

	inputPath := filepath.Join(dir, "envoy.yaml")
	require.NoError(t, os.WriteFile(inputPath, []byte(bootstrapYaml), 0o600), "the bootstrap file should be written")
	return inputPath
}

// fakeEnvoyArgs splits the output of fakeEnvoyScript into the arguments it was started
// with.
func fakeEnvoyArgs(stdout string) []string {
	return strings.Split(strings.TrimSuffix(stdout, "\x00"), "\x00")
}

// runEnvoySubprocess starts the test binary again so that TestMain calls RunEnvoy, with
// fakeEnvoyScript in place of Envoy. It returns the subprocess's stdout, stderr and exit
// error. The subprocess gets args as its arguments and only these env vars:
//   - ENVOYINIT_TEST_RUN_ENVOY, so that TestMain calls RunEnvoy
//   - ENVOY, INPUT_CONF and OUTPUT_CONF, which TestMain passes to RunEnvoy
//   - the env vars in env
func runEnvoySubprocess(t *testing.T, inputPath, outputPath string, env, args []string) (string, string, error) {
	t.Helper()

	// Write the script that stands in for Envoy.
	fakeEnvoyPath := filepath.Join(t.TempDir(), "envoy")
	err := os.WriteFile(fakeEnvoyPath, []byte(fakeEnvoyScript), 0o700) //nolint:gosec // G306: the script must be executable
	require.NoError(t, err, "the fake Envoy script should be written")
	testBinary, err := os.Executable()
	require.NoError(t, err, "the test binary's path should be known")

	// Run the test binary. It gets only these env vars, so the KGATEWAY_NODE_* env vars
	// of the shell running the test are not used.
	cmd := exec.CommandContext(t.Context(), testBinary, args...) //nolint:gosec // G204: the test binary runs itself
	cmd.Env = append([]string{
		runEnvoyEnv + "=1",
		envoyExecutableEnv + "=" + fakeEnvoyPath,
		inputConfigPathEnv + "=" + inputPath,
		outputConfigPathEnv + "=" + outputPath,
	}, env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()

	return stdout.String(), stderr.String(), err
}

func decodeBootstrap(t *testing.T, config string) *envoybootstrapv3.Bootstrap {
	t.Helper()

	var bootstrap envoybootstrapv3.Bootstrap
	require.NoError(t, protoutils.UnmarshalYaml([]byte(config), &bootstrap), "the config should parse as a bootstrap")
	return &bootstrap
}

// decodeYAML parses YAML into a generic map for comparison.
func decodeYAML(t *testing.T, in []byte) map[string]any {
	t.Helper()

	var out map[string]any
	require.NoErrorf(t, yaml.Unmarshal(in, &out), "failed to decode %q", in)
	return out
}
