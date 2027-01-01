package admincli_test

import (
	"context"
	"testing"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/requestutils/curl"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/threadsafe"
	"github.com/kgateway-dev/kgateway/v2/test/controllerutils/admincli"
)

func TestClientWithCurlOptions(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()

	client := admincli.NewClient().WithCurlOptions(
		curl.WithRetries(1, 1, 1), // override
		curl.Silent(),             // new value
	)

	curlCommand := client.Command(ctx).PrettyCommand()
	g.Expect(curlCommand).To(And(
		ContainSubstring("\"--retry\" \"1\""),
		ContainSubstring("\"--retry-delay\" \"1\""),
		ContainSubstring("\"--retry-max-time\" \"1\""),
		ContainSubstring(" \"-s\""),
	))
}

func TestClientAdminAPINotReachable(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	var defaultOutputLocation, errLocation, outLocation threadsafe.Buffer

	// Create a client that points to an address where kgateway is NOT running
	client := admincli.NewClient().
		WithReceiver(&defaultOutputLocation).
		WithCurlOptions(
			curl.WithScheme("http"),
			curl.WithHost("127.0.0.1"),
			curl.WithPort(1111),
			// Since we expect this test to fail, we don't need to use all the reties that the client defaults to use
			curl.WithoutRetries(),
		)

	xdsSnapshotCmd := client.XdsSnapshotCmd(ctx).
		WithStdout(&outLocation).
		WithStderr(&errLocation)

	err := xdsSnapshotCmd.Run().Cause()
	g.Expect(err).To(HaveOccurred(), "running the command should return an error")
	g.Expect(defaultOutputLocation.Bytes()).To(BeEmpty(), "defaultOutputLocation should not be used")
	g.Expect(outLocation.Bytes()).To(BeEmpty(), "failed request should not output to Stdout")
	g.Expect(errLocation.String()).To(ContainSubstring("Failed to connect to 127.0.0.1 port 1111"), "failed request should output to Stderr")
}
