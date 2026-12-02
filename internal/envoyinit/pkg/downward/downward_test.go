package downward

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Downward", func() {
	// Clear the locality env vars so values set in the shell running the tests are not read.
	BeforeEach(func() {
		GinkgoT().Setenv(envRegion, "")
		GinkgoT().Setenv(envZone, "")
		GinkgoT().Setenv(envSubzone, "")
	})

	It("should parse labels", func() {
		labels := parsePodLabels([]byte(`
		kgateway="kgateway.dev"

		`))
		Expect(labels).To(HaveKeyWithValue("kgateway", "kgateway.dev"))
	})

	It("should ignore bad labels", func() {
		labels := parsePodLabels([]byte(`
		 bad label...
		not=quoted
		`))
		Expect(labels).To(BeEmpty())
	})

	It("should read the node locality from the env vars", func() {
		// Set the node's topology.
		GinkgoT().Setenv(envZone, "us-east1-b")
		GinkgoT().Setenv(envRegion, "us-east1")
		GinkgoT().Setenv(envSubzone, "rack-a")

		// Check that each value is read from its env var.
		locality := localityFromEnvOrLabels(nil)
		Expect(locality.GetZone()).To(Equal("us-east1-b"))
		Expect(locality.GetRegion()).To(Equal("us-east1"))
		Expect(locality.GetSubZone()).To(Equal("rack-a"))
	})

	It("should return no locality when nothing sets it", func() {
		labels := map[string]string{"app.kubernetes.io/name": "zone-gw"}
		Expect(localityFromEnvOrLabels(labels)).To(BeNil())
	})
})
