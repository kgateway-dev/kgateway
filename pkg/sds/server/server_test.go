package server_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	envoy_service_discovery_v3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	envoy_service_secret_v3 "github.com/envoyproxy/go-control-plane/envoy/service/secret/v3"
	"github.com/spf13/afero"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/pkg/sds/server"
	"github.com/kgateway-dev/kgateway/v2/pkg/sds/testutils"
)

const (
	serverAddr = "127.0.0.1:8888"
	sdsClient  = "test-client"
)

type sdsFixture struct {
	keyFile, certFile, caFile, ocspResponseFile afero.File
	srv                                         *server.Server
}

func newSDSFixture(t *testing.T) *sdsFixture {
	t.Helper()
	g := NewWithT(t)
	f := &sdsFixture{}

	fs := afero.NewOsFs()
	dir, err := afero.TempDir(fs, "", "")
	g.Expect(err).NotTo(HaveOccurred())
	t.Cleanup(func() { _ = fs.RemoveAll(dir) })

	keyPEM, certPEM, caPEM := testutils.MustSelfSignedPEM()

	f.keyFile, err = afero.TempFile(fs, dir, "")
	g.Expect(err).NotTo(HaveOccurred())
	_, err = f.keyFile.Write(keyPEM)
	g.Expect(err).NotTo(HaveOccurred())

	f.certFile, err = afero.TempFile(fs, dir, "")
	g.Expect(err).NotTo(HaveOccurred())
	_, err = f.certFile.Write(certPEM)
	g.Expect(err).NotTo(HaveOccurred())

	f.caFile, err = afero.TempFile(fs, dir, "")
	g.Expect(err).NotTo(HaveOccurred())
	_, err = f.caFile.Write(caPEM)
	g.Expect(err).NotTo(HaveOccurred())

	f.ocspResponseFile, err = afero.TempFile(fs, dir, "")
	g.Expect(err).NotTo(HaveOccurred())
	ocspResp, err := os.ReadFile("certs/ocsp_response.der")
	g.Expect(err).NotTo(HaveOccurred())
	_, err = f.ocspResponseFile.Write(ocspResp)
	g.Expect(err).NotTo(HaveOccurred())
	secrets := []server.Secret{
		{
			ServerCert:        "test-server",
			SslCaFile:         f.caFile.Name(),
			SslCertFile:       f.certFile.Name(),
			SslKeyFile:        f.keyFile.Name(),
			ValidationContext: "test-validation",
		},
	}
	f.srv = server.SetupEnvoySDS(context.Background(), secrets, sdsClient, serverAddr)
	return f
}

func TestSDSServerSnapshotVersionFromFiles(t *testing.T) {
	g := NewWithT(t)
	f := newSDSFixture(t)
	keyFile, certFile, caFile := f.keyFile, f.certFile, f.caFile

	certs, err := testutils.FilesToBytes(keyFile.Name(), certFile.Name(), caFile.Name())
	g.Expect(err).NotTo(HaveOccurred())

	snapshotVersionBefore, err := server.GetSnapshotVersion(certs)
	g.Expect(err).NotTo(HaveOccurred())

	// Test that the snapshot version changes if the contents of the file changes
	_, err = keyFile.WriteString(`newFileString`)
	g.Expect(err).NotTo(HaveOccurred())
	certs, err = testutils.FilesToBytes(keyFile.Name(), certFile.Name(), caFile.Name())
	g.Expect(err).NotTo(HaveOccurred())

	snapshotVersionAfter, err := server.GetSnapshotVersion(certs)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(snapshotVersionAfter).NotTo(Equal(snapshotVersionBefore))
}

func TestSDSServerOCSPStaple(t *testing.T) {
	g := NewWithT(t)
	f := newSDSFixture(t)

	ocspServerAddr := "127.0.0.1:8889"
	ocspSrv := server.SetupEnvoySDS(context.Background(), []server.Secret{{
		ServerCert:        "test-server",
		SslCaFile:         f.caFile.Name(),
		SslCertFile:       f.certFile.Name(),
		SslKeyFile:        f.keyFile.Name(),
		SslOcspFile:       f.ocspResponseFile.Name(),
		ValidationContext: "test-validation",
	}}, sdsClient, ocspServerAddr)

	ctx := t.Context()

	_, err := ocspSrv.Run(ctx)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(ocspSrv.UpdateSDSConfig(ctx)).To(Succeed())

	conn, err := grpc.NewClient(ocspServerAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	g.Expect(err).NotTo(HaveOccurred())
	defer conn.Close()

	client := envoy_service_secret_v3.NewSecretDiscoveryServiceClient(conn)
	var resp *envoy_service_discovery_v3.DiscoveryResponse
	g.Eventually(func() bool {
		resp, err = client.FetchSecrets(ctx, &envoy_service_discovery_v3.DiscoveryRequest{})
		return err == nil
	}, "10s", "200ms").Should(BeTrue())

	ocspBytes, err := os.ReadFile(f.ocspResponseFile.Name())
	g.Expect(err).NotTo(HaveOccurred())

	var serverSecret *envoytlsv3.Secret
	for _, resource := range resp.GetResources() {
		parsed := new(envoytlsv3.Secret)
		g.Expect(resource.UnmarshalTo(parsed)).To(Succeed())
		if parsed.GetName() == "test-server" {
			serverSecret = parsed
			break
		}
	}
	g.Expect(serverSecret).NotTo(BeNil())
	g.Expect(serverSecret.GetTlsCertificate()).NotTo(BeNil())
	g.Expect(serverSecret.GetTlsCertificate().GetOcspStaple()).NotTo(BeNil())
	g.Expect(serverSecret.GetTlsCertificate().GetOcspStaple().GetInlineBytes()).To(Equal(ocspBytes))
}

func TestSDSServerGRPC(t *testing.T) {
	g := NewWithT(t)
	srv := newSDSFixture(t).srv

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	_, err := srv.Run(ctx)
	// Give it a second to come up + read the certs
	time.Sleep(time.Second * 1)
	g.Expect(err).NotTo(HaveOccurred())

	t.Run("accepts client connections & updates secrets", func(t *testing.T) {
		g := NewWithT(t)
		// Check that it's answering
		var conn *grpc.ClientConn

		// Initiate a connection with the server
		conn, err := grpc.NewClient(serverAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		g.Expect(err).NotTo(HaveOccurred())
		defer conn.Close()

		client := envoy_service_secret_v3.NewSecretDiscoveryServiceClient(conn)

		// Before any snapshot is set, expect an error when fetching secrets
		resp, err := client.FetchSecrets(ctx, &envoy_service_discovery_v3.DiscoveryRequest{})
		g.Expect(err).To(HaveOccurred())
		g.Expect(resp).To(BeNil())

		// After snapshot is set, expect to see the secrets
		srv.UpdateSDSConfig(ctx)
		resp, err = client.FetchSecrets(ctx, &envoy_service_discovery_v3.DiscoveryRequest{})
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(resp.GetResources()).To(HaveLen(2))
		g.Expect(resp.Validate()).To(Succeed())

		// Check that the resources contain the expected data
		for _, resource := range resp.GetResources() {
			if resource.GetTypeUrl() == "type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.Secret" {
				resourceData := resource.String()
				if strings.Contains(resourceData, "test-server") {
					g.Expect(resource.String()).To(ContainSubstring("certificate_chain"))
					g.Expect(resource.String()).To(ContainSubstring("private_key"))
				} else if strings.Contains(resourceData, "test-validation") {
					g.Expect(resource.String()).To(ContainSubstring("trusted_ca"))
				}
			}
		}
	})
}
