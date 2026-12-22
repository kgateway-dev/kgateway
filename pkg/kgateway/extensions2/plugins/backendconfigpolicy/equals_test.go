package backendconfigpolicy

import (
	"testing"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"github.com/stretchr/testify/assert"
)

func TestBackendConfigPolicyIREqualsTLSAutoSni(t *testing.T) {
	a, b := &BackendConfigPolicyIR{}, &BackendConfigPolicyIR{}
	assert.True(t, a.Equals(b), "identical policies must be equal")

	b.tlsAutoSni = &envoycorev3.UpstreamHttpProtocolOptions{AutoSni: true}
	assert.False(t, a.Equals(b), "adding autoSni must invalidate the cached IR")
	assert.False(t, b.Equals(a), "and the comparison must be symmetric")

	a.tlsAutoSni = &envoycorev3.UpstreamHttpProtocolOptions{AutoSni: true, OverrideAutoSniHeader: "x-sni"}
	assert.False(t, a.Equals(b), "a changed autoSni header must invalidate the cached IR")
}
