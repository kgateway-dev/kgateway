package listenerpolicy

import (
	"testing"

	"github.com/stretchr/testify/assert"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestConvertClientCertificateValidationConfig(t *testing.T) {
	refs := []gwv1.ObjectReference{{Name: "ca", Kind: "Secret"}}
	tests := []struct {
		name   string
		config *kgateway.ClientCertificateValidationConfig
		want   *ir.ClientCertificateValidationIR
	}{
		{
			name: "unset",
		},
		{
			name:   "require without trustChainVerification verifies the chain",
			config: &kgateway.ClientCertificateValidationConfig{Mode: kgateway.ClientCertificateValidationModeRequire, CACertificateRefs: refs},
			want:   &ir.ClientCertificateValidationIR{CACertificateRefs: refs, RequireClientCertificate: true},
		},
		{
			name: "optional with Verify verifies the chain",
			config: &kgateway.ClientCertificateValidationConfig{
				Mode:                   kgateway.ClientCertificateValidationModeOptional,
				CACertificateRefs:      refs,
				TrustChainVerification: new(kgateway.TrustChainVerificationVerify),
			},
			want: &ir.ClientCertificateValidationIR{CACertificateRefs: refs},
		},
		{
			name: "require with AcceptUntrusted requires a certificate but accepts an untrusted one",
			config: &kgateway.ClientCertificateValidationConfig{
				Mode:                   kgateway.ClientCertificateValidationModeRequire,
				CACertificateRefs:      refs,
				TrustChainVerification: new(kgateway.TrustChainVerificationAcceptUntrusted),
			},
			want: &ir.ClientCertificateValidationIR{CACertificateRefs: refs, RequireClientCertificate: true, AllowInsecureFallback: true},
		},
		{
			name: "optional with AcceptUntrusted",
			config: &kgateway.ClientCertificateValidationConfig{
				Mode:                   kgateway.ClientCertificateValidationModeOptional,
				CACertificateRefs:      refs,
				TrustChainVerification: new(kgateway.TrustChainVerificationAcceptUntrusted),
			},
			want: &ir.ClientCertificateValidationIR{CACertificateRefs: refs, AllowInsecureFallback: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, convertClientCertificateValidationConfig(ir.ObjectSource{}, tt.config))
		})
	}
}

func TestClientCertificateValidationIREqualsTrustChainVerification(t *testing.T) {
	a := &ir.ClientCertificateValidationIR{RequireClientCertificate: true}
	b := &ir.ClientCertificateValidationIR{RequireClientCertificate: true, AllowInsecureFallback: true}
	assert.False(t, a.Equals(b), "a change of trust chain verification must be detected")
	assert.True(t, b.Equals(&ir.ClientCertificateValidationIR{RequireClientCertificate: true, AllowInsecureFallback: true}))
}
