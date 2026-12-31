package validator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"

	eiutils "github.com/kgateway-dev/kgateway/v2/internal/envoyinit/pkg/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/bootstrapoverlay"
)

// sdsBootstrapYAML is a proxy bootstrap whose xDS cluster reads its CA and its token
// through file-based SDS, nested in Any fields as in the generated bootstrap.
const sdsBootstrapYAML = `
node:
  cluster: gw
static_resources:
  clusters:
  - name: xds_cluster
    type: STATIC
    connect_timeout: 5s
    load_assignment:
      cluster_name: xds_cluster
      endpoints:
      - lb_endpoints:
        - endpoint: {address: {socket_address: {address: 127.0.0.1, port_value: 9977}}}
    transport_socket:
      name: envoy.transport_sockets.tls
      typed_config:
        "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.UpstreamTlsContext
        common_tls_context:
          validation_context_sds_secret_config:
            name: xds-ca
            sds_config:
              path_config_source: {path: /etc/envoy/xds_ca_sds.json}
              resource_api_version: V3
    typed_extension_protocol_options:
      envoy.extensions.upstreams.http.v3.HttpProtocolOptions:
        "@type": type.googleapis.com/envoy.extensions.upstreams.http.v3.HttpProtocolOptions
        explicit_http_config: {http2_protocol_options: {}}
        http_filters:
        - name: envoy.filters.http.credential_injector
          typed_config:
            "@type": type.googleapis.com/envoy.extensions.filters.http.credential_injector.v3.CredentialInjector
            credential:
              name: envoy.http.injected_credentials.generic
              typed_config:
                "@type": type.googleapis.com/envoy.extensions.http.injected_credentials.generic.v3.Generic
                credential:
                  name: xds-jwt-token
                  sds_config:
                    path_config_source: {path: /etc/envoy/xds_service_account_token.json}
                    resource_api_version: V3
        - name: envoy.filters.http.upstream_codec
          typed_config:
            "@type": type.googleapis.com/envoy.extensions.filters.http.upstream_codec.v3.UpstreamCodec
`

func parseTestBootstrap(t *testing.T, y string) *envoybootstrapv3.Bootstrap {
	t.Helper()
	bs, err := bootstrapoverlay.ParseBootstrap([]byte(y))
	require.NoError(t, err)
	return bs
}

// configSourcePaths returns each ConfigSource file path in bs, in walk order.
func configSourcePaths(t *testing.T, bs *envoybootstrapv3.Bootstrap) []string {
	t.Helper()
	var paths []string
	err := walkMessages(proto.CloneOf(bs).ProtoReflect(), func(m protoreflect.Message) error {
		if cs, ok := m.Interface().(*envoycorev3.ConfigSource); ok && cs.GetPathConfigSource() != nil {
			paths = append(paths, cs.GetPathConfigSource().GetPath())
		}
		return nil
	})
	require.NoError(t, err)
	return paths
}

func TestPrepareProxyBootstrap(t *testing.T) {
	// Prepare a bootstrap whose second cluster reads the same CA file as the first.
	bs := parseTestBootstrap(t, sdsBootstrapYAML)
	second := proto.CloneOf(bs.GetStaticResources().GetClusters()[0])
	second.Name = "second"
	bs.StaticResources.Clusters = append(bs.StaticResources.Clusters, second)
	original := proto.CloneOf(bs)
	out, err := prepareProxyBootstrap(bs)
	require.NoError(t, err)
	require.True(t, proto.Equal(original, bs), "preparing must not change the bootstrap")

	// The copy has the node id and the system CA secret the proxy pod gets.
	prepared := &envoybootstrapv3.Bootstrap{}
	require.NoError(t, protojson.Unmarshal(out, prepared))
	assert.Equal(t, validationNodeID, prepared.GetNode().GetId())
	assert.Equal(t, "gw", prepared.GetNode().GetCluster(), "the rest of node is kept")
	secrets := prepared.GetStaticResources().GetSecrets()
	require.Len(t, secrets, 1)
	assert.Equal(t, eiutils.SystemCaSecretName, secrets[0].GetName())

	// Each file path, including those nested in Any fields, is replaced with a file that
	// exists where Envoy validates.
	assert.ElementsMatch(t, []string{
		"/etc/envoy/xds_ca_sds.json", "/etc/envoy/xds_service_account_token.json",
		"/etc/envoy/xds_ca_sds.json", "/etc/envoy/xds_service_account_token.json",
	}, configSourcePaths(t, bs))
	assert.Equal(t, []string{"/dev/null", "/dev/null", "/dev/null", "/dev/null"}, configSourcePaths(t, prepared))
}

// fileTLSClusterYAML is a proxy bootstrap with a static cluster whose client
// certificate, key and CA are files mounted only in the proxy pod. The file names are
// nested in the cluster's transport socket Any.
const fileTLSClusterYAML = `
static_resources:
  clusters:
  - name: user_otel
    type: STATIC
    connect_timeout: 5s
    load_assignment:
      cluster_name: user_otel
      endpoints:
      - lb_endpoints:
        - endpoint: {address: {socket_address: {address: 127.0.0.1, port_value: 4317}}}
    transport_socket:
      name: envoy.transport_sockets.tls
      typed_config:
        "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.UpstreamTlsContext
        common_tls_context:
          tls_certificates:
          - certificate_chain: {filename: /proxy/only/tls.crt}
            private_key: {filename: /proxy/only/tls.key}
          validation_context:
            trusted_ca: {filename: /proxy/only/ca.crt}
`

// fileTLSSecretYAML is a proxy bootstrap with a static secret whose CA is a file
// mounted only in the proxy pod.
const fileTLSSecretYAML = `
static_resources:
  secrets:
  - name: user_ca
    validation_context:
      trusted_ca: {filename: /proxy/only/ca.crt}
`

func TestPrepareProxyBootstrapKeepsTLSFiles(t *testing.T) {
	// Prepare a bootstrap whose static cluster names TLS files only the proxy pod has.
	out, err := prepareProxyBootstrap(parseTestBootstrap(t, fileTLSClusterYAML))
	require.NoError(t, err)

	// The copy keeps each path in the cluster's transport socket, so Envoy opens the
	// files where the controller runs it.
	prepared := &envoybootstrapv3.Bootstrap{}
	require.NoError(t, protojson.Unmarshal(out, prepared))
	tlsContext := &envoytlsv3.UpstreamTlsContext{}
	require.NoError(t, prepared.GetStaticResources().GetClusters()[0].GetTransportSocket().GetTypedConfig().UnmarshalTo(tlsContext))
	common := tlsContext.GetCommonTlsContext()
	assert.Equal(t, "/proxy/only/tls.crt", common.GetTlsCertificates()[0].GetCertificateChain().GetFilename())
	assert.Equal(t, "/proxy/only/tls.key", common.GetTlsCertificates()[0].GetPrivateKey().GetFilename())
	assert.Equal(t, "/proxy/only/ca.crt", common.GetValidationContext().GetTrustedCa().GetFilename())

	// Prepare a bootstrap whose static secret names a CA file only the proxy pod has.
	out, err = prepareProxyBootstrap(parseTestBootstrap(t, fileTLSSecretYAML))
	require.NoError(t, err)

	// The copy keeps the secret's path.
	prepared = &envoybootstrapv3.Bootstrap{}
	require.NoError(t, protojson.Unmarshal(out, prepared))
	assert.Equal(t, "/proxy/only/ca.crt", prepared.GetStaticResources().GetSecrets()[0].GetValidationContext().GetTrustedCa().GetFilename())
}

// emptyTypedConfigYAML is a bootstrap with a listener filter whose typed_config has no
// `@type`.
const emptyTypedConfigYAML = `
static_resources:
  listeners:
  - name: user_l
    address: {socket_address: {address: 127.0.0.1, port_value: 9000}}
    filter_chains:
    - filters:
      - name: f
        typed_config: {}
`

func TestPrepareProxyBootstrapKeepsEmptyTypedConfig(t *testing.T) {
	// Prepare a bootstrap with an empty typed_config.
	out, err := prepareProxyBootstrap(parseTestBootstrap(t, emptyTypedConfigYAML))
	require.NoError(t, err)

	// The copy still has the empty typed_config, so Envoy validates it.
	prepared := &envoybootstrapv3.Bootstrap{}
	require.NoError(t, protojson.Unmarshal(out, prepared))
	typedConfig := prepared.GetStaticResources().GetListeners()[0].GetFilterChains()[0].GetFilters()[0].GetTypedConfig()
	require.NotNil(t, typedConfig)
	assert.Empty(t, typedConfig.GetTypeUrl())
}

// gatewayBootstrapYAML is a proxy bootstrap for Gateway %[1]s in namespace %[2]s. Like
// the generated bootstrap, it uses the Gateway's local cluster name for:
//   - node.cluster
//   - cluster_manager.local_cluster_name
//   - a static cluster's name
//
// As an overlay might, it also uses that name in a route inside an Any, and as a map
// key.
const gatewayBootstrapYAML = `
node:
  cluster: %[1]s.%[2]s
  metadata:
    role: kgateway-kube-gateway-api~%[2]s~%[1]s
cluster_manager:
  local_cluster_name: %[1]s.%[2]s
static_resources:
  clusters:
  - name: %[1]s.%[2]s
    type: STATIC
    connect_timeout: 1s
    metadata:
      filter_metadata:
        %[1]s.%[2]s: {owner: %[1]s.%[2]s}
  listeners:
  - name: overlay
    address: {socket_address: {address: 0.0.0.0, port_value: 8081}}
    filter_chains:
    - filters:
      - name: envoy.filters.network.http_connection_manager
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
          stat_prefix: overlay
          route_config:
            virtual_hosts:
            - name: local
              domains: ["*"]
              routes:
              - match: {prefix: /}
                route: {cluster: %[1]s.%[2]s}
          http_filters:
          - name: envoy.filters.http.router
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
`

func gatewayBootstrap(t *testing.T, name, namespace string) *envoybootstrapv3.Bootstrap {
	t.Helper()
	return parseTestBootstrap(t, fmt.Sprintf(gatewayBootstrapYAML, name, namespace))
}

// adminAddressBootstrap returns a Gateway's bootstrap with node.cluster set to the same
// string as the admin address, as an overlay can.
func adminAddressBootstrap(t *testing.T) *envoybootstrapv3.Bootstrap {
	t.Helper()
	bs := gatewayBootstrap(t, "a", "ns1")
	bs.Node.Cluster = "127.0.0.1"
	bs.Admin = &envoybootstrapv3.Admin{Address: &envoycorev3.Address{Address: &envoycorev3.Address_SocketAddress{
		SocketAddress: &envoycorev3.SocketAddress{
			Address:       "127.0.0.1",
			PortSpecifier: &envoycorev3.SocketAddress_PortValue{PortValue: 19000},
		},
	}}}
	return bs
}

// genericKey returns the ContentKey of bs with its per-Gateway values replaced.
func genericKey(t *testing.T, bs *envoybootstrapv3.Bootstrap) ContentKey {
	t.Helper()
	generic, _, err := withIdentityPlaceholders(bs)
	require.NoError(t, err)
	key, err := ContentKeyOf(generic)
	require.NoError(t, err)
	return key
}

func TestWithIdentityPlaceholders(t *testing.T) {
	t.Run("replaces every use of the per-Gateway values", func(t *testing.T) {
		// Replace the values in a Gateway's bootstrap.
		bs := gatewayBootstrap(t, "a", "ns1")
		original := proto.CloneOf(bs)
		generic, _, err := withIdentityPlaceholders(bs)
		require.NoError(t, err)

		// No use is left, including the route in the Any and the map key, and the input
		// is unchanged.
		out, err := protojson.Marshal(generic)
		require.NoError(t, err)
		assert.NotContains(t, string(out), "a.ns1")
		assert.NotContains(t, string(out), "ns1~a")
		assert.True(t, proto.Equal(original, bs), "the input bootstrap should not change")
	})

	t.Run("Gateways with the same overlay share a key", func(t *testing.T) {
		assert.Equal(t, genericKey(t, gatewayBootstrap(t, "a", "ns1")), genericKey(t, gatewayBootstrap(t, "b", "ns2")))
	})

	t.Run("Gateways with different overlays have different keys", func(t *testing.T) {
		b := gatewayBootstrap(t, "b", "ns2")
		b.StaticResources.Listeners[0].Name = "other"
		assert.NotEqual(t, genericKey(t, gatewayBootstrap(t, "a", "ns1")), genericKey(t, b))
	})

	t.Run("cluster names that an overlay sets are not replaced", func(t *testing.T) {
		// Set node.cluster to the admin address.
		bs := adminAddressBootstrap(t)
		generic, _, err := withIdentityPlaceholders(bs)
		require.NoError(t, err)

		// Only the role is replaced.
		assert.Equal(t, "127.0.0.1", generic.GetNode().GetCluster())
		assert.Equal(t, "127.0.0.1", generic.GetAdmin().GetAddress().GetSocketAddress().GetAddress())
		assert.Equal(t, "a.ns1", generic.GetClusterManager().GetLocalClusterName())
		assert.Equal(t, rolePlaceholder, generic.GetNode().GetMetadata().GetFields()["role"].GetStringValue())
	})

	t.Run("a role that an overlay sets is not replaced", func(t *testing.T) {
		for _, role := range []string{"127.0.0.1", "kgateway-kube-gateway-api~ns1~a("} {
			// Set the role and a listener name to the same string.
			bs := gatewayBootstrap(t, "a", "ns1")
			bs.Node.Metadata.Fields["role"] = structpb.NewStringValue(role)
			bs.StaticResources.Listeners[0].Name = role
			generic, _, err := withIdentityPlaceholders(bs)
			require.NoError(t, err)

			// Only the cluster name is replaced.
			assert.Equal(t, role, generic.GetNode().GetMetadata().GetFields()["role"].GetStringValue())
			assert.Equal(t, role, generic.GetStaticResources().GetListeners()[0].GetName())
			assert.Equal(t, localClusterPlaceholder, generic.GetNode().GetCluster())
		}
	})

	t.Run("matching cluster names and role that an overlay sets are not replaced", func(t *testing.T) {
		for _, cluster := range []string{"user_(", "user_(.ns1"} {
			// Point the node cluster, the local cluster and the role at an overlay's cluster.
			bs := gatewayBootstrap(t, "a", "ns1")
			bs.Node.Cluster = cluster
			bs.ClusterManager.LocalClusterName = cluster
			bs.StaticResources.Clusters[0].Name = cluster
			bs.Node.Metadata.Fields["role"] = structpb.NewStringValue("kgateway-kube-gateway-api~ns1~user_(")

			// Nothing is replaced.
			generic, restore, err := withIdentityPlaceholders(bs)
			require.NoError(t, err)
			assert.Same(t, bs, generic)
			assert.Nil(t, restore)
		}
	})

	t.Run("a bootstrap without per-Gateway values is returned as is", func(t *testing.T) {
		bs := &envoybootstrapv3.Bootstrap{}
		generic, restore, err := withIdentityPlaceholders(bs)
		require.NoError(t, err)
		assert.Same(t, bs, generic)
		assert.Nil(t, restore)
	})

	t.Run("a bootstrap that holds a placeholder is refused", func(t *testing.T) {
		bs := gatewayBootstrap(t, "a", "ns1")
		bs.StaticResources.Listeners[0].Name = rolePlaceholder
		_, _, err := withIdentityPlaceholders(bs)
		require.ErrorIs(t, err, errPlaceholderInBootstrap)
	})
}

func TestBinaryValidator_ValidateBootstrap(t *testing.T) {
	tests := []struct {
		name      string
		bootstrap string
		script    string
		// wantErr is the rejection; empty when Envoy accepts the bootstrap.
		wantErr string
	}{
		{
			name:   "accepted",
			script: "#!/bin/sh\nexit 0\n",
		},
		{
			name: "rejected",
			script: `#!/bin/sh
echo "[error] something earlier" >&2
echo "error initializing configuration '': Proto constraint validation failed" >&2
exit 1
`,
			wantErr: "Envoy rejected the bootstrap: error initializing configuration '': Proto constraint validation failed",
		},
		{
			// The mock echoes its arguments, so the rejection shows them.
			name: "runs at critical level with a bare log format",
			script: `#!/bin/sh
echo "$@" >&2
exit 1
`,
			wantErr: "Envoy rejected the bootstrap: --mode validate --config-path /dev/fd/0 -l critical --log-format %v",
		},
		{
			// Envoy rejects the proxy's log format before applying it, so it writes the
			// reason with its default log prefix. Without the log format, the mock
			// passes. The mock echoes its arguments, so the rejection shows them.
			name:      "keeps the proxy's log format",
			bootstrap: `{application_log_config: {log_format: {json_format: {message: "%v"}}}}`,
			script: `#!/bin/sh
case "$*" in *--log-format*) exit 0 ;; esac
echo "[2026-11-24 05:01:30.246][1][critical][main] [source/server/config_validation/server.cc:76] error initializing configuration '': setJsonLogFormat error: $*" >&2
exit 1
`,
			wantErr: "Envoy rejected the bootstrap: error initializing configuration '': setJsonLogFormat error: --mode validate --config-path /dev/fd/0 -l critical",
		},
		{
			// The proxy's log format leaves Envoy's reason out, so the reason comes from
			// validating again without it.
			name:      "a reason the proxy's log format leaves out",
			bootstrap: `{application_log_config: {log_format: {json_format: {message: "%LOCAL_REPLY_BODY%"}}}}`,
			script: `#!/bin/sh
case "$*" in *--log-format*) echo "error initializing configuration '': duplicate cluster" >&2; exit 1 ;; esac
echo '{"message":"COCAL_REPLY_BODY%"}' >&2
exit 1
`,
			wantErr: "Envoy rejected the bootstrap: error initializing configuration '': duplicate cluster",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Validate with a mock Envoy.
			bs := &envoybootstrapv3.Bootstrap{}
			if tt.bootstrap != "" {
				bs = parseTestBootstrap(t, tt.bootstrap)
			}
			err := NewBinary(createMockBinary(t, tt.script)).(BootstrapValidator).ValidateBootstrap(t.Context(), bs)

			// Check the verdict.
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrInvalidBootstrap)
			assert.Equal(t, tt.wantErr, err.Error())
		})
	}

	t.Run("Envoy cannot be run", func(t *testing.T) {
		err := NewBinary("/nonexistent/envoy").(BootstrapValidator).ValidateBootstrap(t.Context(), &envoybootstrapv3.Bootstrap{})
		require.ErrorIs(t, err, ErrBootstrapValidatorUnavailable)
		assert.NotErrorIs(t, err, ErrInvalidBootstrap, "a failure to run Envoy is not a verdict on the bootstrap")
	})
}

func TestBinaryValidator_ValidateBootstrapFailures(t *testing.T) {
	validate := func(t *testing.T, ctx context.Context, script string) error {
		t.Helper()
		return NewBinary(createMockBinary(t, script)).(BootstrapValidator).ValidateBootstrap(ctx, &envoybootstrapv3.Bootstrap{})
	}

	t.Run("a crash rejects the bootstrap", func(t *testing.T) {
		// Envoy crashes on a signal after logging why.
		err := validate(t, t.Context(), "#!/bin/sh\necho 'caught Segmentation fault' >&2\nkill -SEGV $$\n")

		// The crash is a verdict on the bootstrap, since the proxy would crash too.
		require.ErrorIs(t, err, ErrInvalidBootstrap)
		assert.Equal(t, `Envoy rejected the bootstrap: Envoy crashed with signal "segmentation fault": caught Segmentation fault`, err.Error())
	})

	t.Run("SIGKILL is not a verdict", func(t *testing.T) {
		// Envoy is killed from outside, as by the out-of-memory killer.
		err := validate(t, t.Context(), "#!/bin/sh\nkill -KILL $$\n")

		// Validating again can succeed, so the error is neither a rejection nor permanent.
		require.EqualError(t, err, "Envoy was killed while validating the bootstrap, possibly because the controller ran out of memory")
		assert.NotErrorIs(t, err, ErrInvalidBootstrap)
		assert.NotErrorIs(t, err, ErrBootstrapValidatorUnavailable)
	})

	t.Run("the caller's context ending is not a verdict", func(t *testing.T) {
		// The caller stops waiting while Envoy runs; Envoy is killed with SIGKILL.
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		err := validate(t, ctx, "#!/bin/sh\nsleep 5\n")

		// The error is the context's.
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.NotErrorIs(t, err, ErrInvalidBootstrap)
	})

	t.Run("the validation timeout is not a verdict", func(t *testing.T) {
		// Run an Envoy that outlasts the timeout.
		path := createMockBinary(t, "#!/bin/sh\nsleep 5\n")
		err := validateProxyBootstrap(t.Context(), &envoybootstrapv3.Bootstrap{}, 200*time.Millisecond,
			func(ctx context.Context, args []string, config []byte) (string, error) {
				return runEnvoy(exec.CommandContext(ctx, path, args...), config)
			})

		// Validating again can succeed on a less busy controller. So the error is not
		// a rejection, is not permanent, and is not the caller's context error.
		require.EqualError(t, err, "Envoy did not finish validating the bootstrap within 200ms")
		assert.NotErrorIs(t, err, ErrInvalidBootstrap)
		assert.NotErrorIs(t, err, ErrBootstrapValidatorUnavailable)
		assert.NotErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("no temporary directory is needed", func(t *testing.T) {
		// Point the temporary directory at a path that does not exist, after writing the
		// mock Envoy. This stands in for a controller with a read-only root filesystem.
		path := createMockBinary(t, "#!/bin/sh\nexit 0\n")
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))

		// A bootstrap with file-based SDS still validates.
		require.NoError(t, NewBinary(path).(BootstrapValidator).ValidateBootstrap(t.Context(), parseTestBootstrap(t, sdsBootstrapYAML)))
	})
}

func TestDockerValidator_ValidateBootstrapDockerFailures(t *testing.T) {
	tests := []struct {
		name     string
		exitCode int
		// permanent is whether validating again fails the same way.
		permanent bool
		wantErr   string
	}{
		{
			name:     "docker cannot run the container",
			exitCode: 125,
			wantErr:  "failed to run Envoy to validate the bootstrap: docker could not run the Envoy container: docker: Error response from daemon: manifest unknown",
		},
		{
			name:      "the image cannot run Envoy",
			exitCode:  126,
			permanent: true,
		},
		{
			name:      "the image has no Envoy",
			exitCode:  127,
			permanent: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Put a docker CLI on PATH that fails with the exit code.
			bin := t.TempDir()
			script := fmt.Sprintf("#!/bin/sh\necho 'docker: Error response from daemon: manifest unknown' >&2\nexit %d\n", tt.exitCode)
			require.NoError(t, os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755)) //nolint:gosec // G306: the script must be executable
			t.Setenv("PATH", bin)

			// Validate with it.
			err := NewDocker().(BootstrapValidator).ValidateBootstrap(t.Context(), &envoybootstrapv3.Bootstrap{})

			// Docker's failure is never a verdict on the bootstrap.
			require.Error(t, err)
			assert.NotErrorIs(t, err, ErrInvalidBootstrap)
			if tt.permanent {
				assert.ErrorIs(t, err, ErrBootstrapValidatorUnavailable)
			} else {
				assert.NotErrorIs(t, err, ErrBootstrapValidatorUnavailable)
			}
			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
			}
		})
	}
}

// stubBootstrapValidator is an inner validator that counts proxy bootstrap
// validations and returns a programmed response.
type stubBootstrapValidator struct {
	stubValidator
	bootstrapCalls int
	bootstrapErr   error
}

func (s *stubBootstrapValidator) ValidateBootstrap(context.Context, *envoybootstrapv3.Bootstrap) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bootstrapCalls++
	return s.bootstrapErr
}

func TestCachingValidator_ValidateBootstrap(t *testing.T) {
	t.Run("memoizes acceptance", func(t *testing.T) {
		// Validate the same content twice and different content once.
		stub := &stubBootstrapValidator{}
		v := NewCaching(stub, 0).(BootstrapValidator)
		for range 2 {
			require.NoError(t, v.ValidateBootstrap(t.Context(), bootstrapForNode("a")))
		}
		require.NoError(t, v.ValidateBootstrap(t.Context(), bootstrapForNode("b")))

		// Envoy ran once for each distinct bootstrap, and xDS validation was not used.
		assert.Equal(t, 2, stub.bootstrapCalls)
		assert.Equal(t, 0, stub.Calls())
	})

	t.Run("memoizes rejection", func(t *testing.T) {
		// Validate a rejected bootstrap twice.
		stub := &stubBootstrapValidator{bootstrapErr: errors.Join(ErrInvalidBootstrap, errors.New("bad"))}
		v := NewCaching(stub, 0).(BootstrapValidator)
		err1 := v.ValidateBootstrap(t.Context(), bootstrapForNode("a"))
		err2 := v.ValidateBootstrap(t.Context(), bootstrapForNode("a"))

		// Both get the same rejection, from one run.
		require.ErrorIs(t, err1, ErrInvalidBootstrap)
		require.ErrorIs(t, err2, ErrInvalidBootstrap)
		assert.Equal(t, err1.Error(), err2.Error())
		assert.Equal(t, 1, stub.bootstrapCalls)
	})

	t.Run("does not memoize a failure to run Envoy", func(t *testing.T) {
		// Fail to run Envoy twice.
		stub := &stubBootstrapValidator{bootstrapErr: errors.New("exec format error")}
		v := NewCaching(stub, 0).(BootstrapValidator)
		for range 2 {
			require.Error(t, v.ValidateBootstrap(t.Context(), bootstrapForNode("a")))
		}
		assert.Equal(t, 2, stub.bootstrapCalls)
	})

	t.Run("Gateways with the same overlay share a result", func(t *testing.T) {
		// Make Envoy reject the bootstrap with a message that names the placeholder.
		stub := &stubBootstrapValidator{bootstrapErr: fmt.Errorf("%w: cluster %s is bad", ErrInvalidBootstrap, localClusterPlaceholder)}
		v := NewCaching(stub, 0).(BootstrapValidator)
		errA := v.ValidateBootstrap(t.Context(), gatewayBootstrap(t, "a", "ns1"))
		errB := v.ValidateBootstrap(t.Context(), gatewayBootstrap(t, "b", "ns2"))

		// Envoy ran once, and each error names its own Gateway's cluster.
		assert.Equal(t, 1, stub.bootstrapCalls)
		require.ErrorIs(t, errA, ErrInvalidBootstrap)
		require.ErrorIs(t, errB, ErrInvalidBootstrap)
		assert.True(t, strings.HasSuffix(errA.Error(), "cluster a.ns1 is bad"), errA.Error())
		assert.True(t, strings.HasSuffix(errB.Error(), "cluster b.ns2 is bad"), errB.Error())
	})

	t.Run("refuses when the inner validator cannot validate bootstraps", func(t *testing.T) {
		err := NewCaching(&stubValidator{}, 0).(BootstrapValidator).ValidateBootstrap(t.Context(), bootstrapForNode("a"))
		require.ErrorIs(t, err, ErrBootstrapValidatorUnavailable)
		require.EqualError(t, err, "the controller cannot run Envoy to validate the bootstrap: the configured validator cannot validate proxy bootstraps")
	})
}

func TestBootstrapValidatorFor(t *testing.T) {
	// A validator that can validate bootstraps is used as is.
	binary := NewBinary()
	assert.Same(t, binary, BootstrapValidatorFor(binary))
	caching := NewCaching(NewBinary(), 0)
	assert.Same(t, caching, BootstrapValidatorFor(caching))

	// Otherwise, the Envoy binary is used behind a cache.
	for _, v := range []Validator{nil, &stubValidator{}, NewCaching(&stubValidator{}, 0)} {
		bv := BootstrapValidatorFor(v)
		cv, ok := bv.(*cachingValidator)
		require.True(t, ok, "expected a caching validator, got %T", bv)
		assert.IsType(t, &binaryValidator{}, cv.inner)
	}
}

func TestDockerValidator_ValidateBootstrap(t *testing.T) {
	v := NewDocker().(BootstrapValidator)

	t.Run("the copy with placeholders keeps a route to the local cluster", func(t *testing.T) {
		cached := NewCaching(NewDocker(), 0).(BootstrapValidator)
		require.NoError(t, cached.ValidateBootstrap(t.Context(), gatewayBootstrap(t, "a", "ns1")))
	})

	t.Run("a node.cluster with the same string as the admin address passes", func(t *testing.T) {
		cached := NewCaching(NewDocker(), 0).(BootstrapValidator)
		require.NoError(t, cached.ValidateBootstrap(t.Context(), adminAddressBootstrap(t)))
	})

	t.Run("a duplicate of the local cluster is rejected with its real name", func(t *testing.T) {
		// Add a second static cluster with the local cluster's name.
		bs := gatewayBootstrap(t, "b", "ns2")
		bs.StaticResources.Clusters = append(bs.StaticResources.Clusters, proto.CloneOf(bs.StaticResources.Clusters[0]))

		// Envoy rejects it, and the reason names the Gateway's cluster.
		err := NewCaching(NewDocker(), 0).(BootstrapValidator).ValidateBootstrap(t.Context(), bs)
		require.ErrorIs(t, err, ErrInvalidBootstrap)
		assert.Contains(t, err.Error(), "b.ns2")
		assert.NotContains(t, err.Error(), localClusterPlaceholder)
	})

	t.Run("file-based SDS passes with the placeholder path", func(t *testing.T) {
		// Envoy requires each path_config_source file to exist, so without the
		// placeholder path the bootstrap fails.
		bs := parseTestBootstrap(t, sdsBootstrapYAML)
		err := NewDocker().Validate(t.Context(), bs)
		require.ErrorIs(t, err, ErrInvalidXDS)
		require.Contains(t, err.Error(), "does not exist")

		// With it, the bootstrap passes.
		require.NoError(t, v.ValidateBootstrap(t.Context(), bs))
	})

	t.Run("a static cluster's TLS files only the proxy pod has are rejected", func(t *testing.T) {
		// Envoy opens each TLS file, and the validator does not have them.
		err := v.ValidateBootstrap(t.Context(), parseTestBootstrap(t, fileTLSClusterYAML))
		require.ErrorIs(t, err, ErrInvalidBootstrap)
		assert.Contains(t, err.Error(), "/proxy/only/")
	})

	t.Run("a static secret a cluster uses, with a CA file only the proxy pod has, is rejected", func(t *testing.T) {
		bs := parseTestBootstrap(t, fileTLSSecretYAML+`
  clusters:
  - name: user_otel
    type: STATIC
    connect_timeout: 5s
    load_assignment:
      cluster_name: user_otel
      endpoints:
      - lb_endpoints:
        - endpoint: {address: {socket_address: {address: 127.0.0.1, port_value: 4317}}}
    transport_socket:
      name: envoy.transport_sockets.tls
      typed_config:
        "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.UpstreamTlsContext
        common_tls_context:
          validation_context_sds_secret_config: {name: user_ca}
`)
		err := v.ValidateBootstrap(t.Context(), bs)
		require.ErrorIs(t, err, ErrInvalidBootstrap)
		assert.Contains(t, err.Error(), "/proxy/only/ca.crt")
	})

	t.Run("an unused static secret with a CA file only the proxy pod has passes", func(t *testing.T) {
		require.NoError(t, v.ValidateBootstrap(t.Context(), parseTestBootstrap(t, fileTLSSecretYAML)))
	})

	t.Run("a filter with an empty typed_config is rejected", func(t *testing.T) {
		err := v.ValidateBootstrap(t.Context(), parseTestBootstrap(t, emptyTypedConfigYAML))
		require.ErrorIs(t, err, ErrInvalidBootstrap)
		assert.Contains(t, err.Error(), "Didn't find a registered implementation for 'f'")
	})

	t.Run("an invalid log format is rejected", func(t *testing.T) {
		bs := parseTestBootstrap(t, `{application_log_config: {log_format: {json_format: {message: "%v"}}}}`)
		err := v.ValidateBootstrap(t.Context(), bs)
		require.ErrorIs(t, err, ErrInvalidBootstrap)
		assert.Contains(t, err.Error(), "%v")
	})

	t.Run("the reason is readable with a log format that leaves it out", func(t *testing.T) {
		// Validate a bootstrap with duplicate clusters. Its log format writes only an
		// access log operator, which application logs do not have.
		bs := parseTestBootstrap(t, `{application_log_config: {log_format: {json_format: {message: "%LOCAL_REPLY_BODY%"}}}, static_resources: {clusters: [{name: dup}, {name: dup}]}}`)
		err := v.ValidateBootstrap(t.Context(), bs)

		// Envoy's reason is reported.
		require.ErrorIs(t, err, ErrInvalidBootstrap)
		assert.Contains(t, err.Error(), "duplicate cluster")
	})
}
