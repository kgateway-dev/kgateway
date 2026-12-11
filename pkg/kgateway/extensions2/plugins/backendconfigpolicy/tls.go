package backendconfigpolicy

import (
	"errors"
	"fmt"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	"google.golang.org/protobuf/proto"
	"istio.io/istio/pkg/kube/krt"
	"k8s.io/utils/ptr"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	eiutils "github.com/kgateway-dev/kgateway/v2/internal/envoyinit/pkg/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/pluginutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/sslutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// SecretGetter defines the interface for retrieving secrets
type SecretGetter interface {
	// GetSecret resolves secretRef on behalf of a BackendConfigPolicy in policyNamespace.
	GetSecret(secretRef gwv1.SecretObjectReference, policyNamespace string) (*ir.Secret, error)
}

// DefaultSecretGetter implements SecretGetter using SecretIndex.GetSecret, which
// enforces ReferenceGrants for Secrets outside the policy's namespace.
type DefaultSecretGetter struct {
	secrets *krtcollections.SecretIndex
	krtctx  krt.HandlerContext
}

func NewDefaultSecretGetter(secrets *krtcollections.SecretIndex, krtctx krt.HandlerContext) *DefaultSecretGetter {
	return &DefaultSecretGetter{
		secrets: secrets,
		krtctx:  krtctx,
	}
}

func (g *DefaultSecretGetter) GetSecret(secretRef gwv1.SecretObjectReference, policyNamespace string) (*ir.Secret, error) {
	from := krtcollections.From{
		GroupKind: wellknown.BackendConfigPolicyGVK.GroupKind(),
		Namespace: policyNamespace,
	}
	return g.secrets.GetSecret(g.krtctx, from, secretRef)
}

func buildTLSContext(tlsConfig *kgateway.TLS, secretGetter SecretGetter, namespace string, tlsContext *envoytlsv3.CommonTlsContext) error {
	// Extract TLS data from config
	tlsData, err := extractTLSData(tlsConfig, secretGetter, namespace)
	if err != nil {
		return fmt.Errorf("failed to extract TLS data: %w", err)
	}

	// Skip client certificate processing for simple TLS
	if tlsConfig.SimpleTLS != nil && *tlsConfig.SimpleTLS {
		return buildValidationContext(tlsData, tlsConfig, tlsContext)
	}

	// Process client certificate for mutual TLS, if provided
	if err := buildCertificateContext(tlsData, tlsContext); err != nil {
		return err
	}

	return buildValidationContext(tlsData, tlsConfig, tlsContext)
}

type tlsData struct {
	certChain        string
	privateKey       string
	rootCA           string
	inlineDataSource bool
}

func extractTLSData(tlsConfig *kgateway.TLS, secretGetter SecretGetter, namespace string) (*tlsData, error) {
	data := &tlsData{}

	if tlsConfig.SecretRef != nil {
		if err := extractFromSecret(tlsConfig.SecretRef, secretGetter, namespace, data); err != nil {
			return nil, err
		}
	} else if tlsConfig.Files != nil {
		extractFromFiles(tlsConfig.Files, data)
	}

	return data, nil
}

func extractFromSecret(secretRef *gwv1.SecretObjectReference, secretGetter SecretGetter, namespace string, data *tlsData) error {
	secret, err := secretGetter.GetSecret(*secretRef, namespace)
	if err != nil {
		return err
	}

	data.certChain = string(secret.Data["tls.crt"])
	data.privateKey = string(secret.Data["tls.key"])
	data.rootCA = string(secret.Data["ca.crt"])
	data.inlineDataSource = true

	return nil
}

func extractFromFiles(tlsFiles *kgateway.TLSFiles, data *tlsData) {
	data.certChain = ptr.Deref(tlsFiles.TLSCertificate, "")
	data.privateKey = ptr.Deref(tlsFiles.TLSKey, "")
	data.rootCA = ptr.Deref(tlsFiles.RootCA, "")
	data.inlineDataSource = false
}

func buildCertificateContext(tlsData *tlsData, tlsContext *envoytlsv3.CommonTlsContext) error {
	// For mTLS, both the certificate chain and the private key are required.
	// If neither is provided, we assume mTLS is not intended, so we can exit early.
	if tlsData.certChain == "" && tlsData.privateKey == "" {
		return nil
	}

	// If one is provided without the other, it's a configuration error.
	if tlsData.certChain == "" || tlsData.privateKey == "" {
		return errors.New("invalid TLS config: for if providing a client certificate, both certChain and privateKey must be provided")
	}

	var certChainData, privateKeyData *envoycorev3.DataSource
	if tlsData.inlineDataSource {
		// Validate the certificate and key pair, and get a sanitized version of the certificate chain.
		cleanedCertChain, err := pluginutils.CleanedSslKeyPair(tlsData.certChain, tlsData.privateKey)
		if err != nil {
			return fmt.Errorf("invalid certificate and key pair: %w", err)
		}
		certChainData = pluginutils.InlineStringDataSource(cleanedCertChain)
		privateKeyData = pluginutils.InlineStringDataSource(tlsData.privateKey)
	} else {
		// Files are paths inside the Envoy container, so the controller cannot
		// read them; Envoy loads and validates them.
		certChainData = pluginutils.FileDataSource(tlsData.certChain)
		privateKeyData = pluginutils.FileDataSource(tlsData.privateKey)
	}

	tlsContext.TlsCertificates = []*envoytlsv3.TlsCertificate{
		{
			CertificateChain: certChainData,
			PrivateKey:       privateKeyData,
		},
	}

	return nil
}

func buildValidationContext(tlsData *tlsData, tlsConfig *kgateway.TLS, tlsContext *envoytlsv3.CommonTlsContext) error {
	sanMatchers := sslutils.VerifySanListToTypedMatchSanList(tlsConfig.VerifySubjectAltNames)

	// If the user opted to use the system CA bundle, or named no trust source at all,
	// configure a CombinedValidationContext that references the SDS secret for the
	// system CA set, and attach SAN matchers if any.
	if wellKnown := effectiveWellKnownCACertificates(tlsConfig); wellKnown != nil {
		switch *wellKnown {
		case gwv1.WellKnownCACertificatesSystem:
			// A public CA vouches for every hostname it has issued for, so without an
			// explicit SAN list, pin the certificate to the SNI we are sending.
			if pinsSANToSNI(tlsConfig) {
				sanMatchers = sslutils.VerifySanListToTypedMatchSanList([]string{*tlsConfig.Sni})
			}
			combined := &envoytlsv3.CommonTlsContext_CombinedValidationContext{
				CombinedValidationContext: &envoytlsv3.CommonTlsContext_CombinedCertificateValidationContext{
					DefaultValidationContext: &envoytlsv3.CertificateValidationContext{
						MatchTypedSubjectAltNames: sanMatchers,
					},
					ValidationContextSdsSecretConfig: &envoytlsv3.SdsSecretConfig{
						Name: eiutils.SystemCaSecretName,
					},
				},
			}
			tlsContext.ValidationContextType = combined
			return nil
		default:
			// Falling through would leave the context without validation, so Envoy
			// would accept any certificate the backend presents.
			return fmt.Errorf("unsupported wellKnownCACertificates value %q: only %q is supported", *wellKnown, gwv1.WellKnownCACertificatesSystem)
		}
	}

	if tlsData.rootCA == "" {
		// If no root CA and no SAN verification, no validation context needed
		if len(sanMatchers) == 0 {
			return nil
		}
		// Root CA is required if SAN verification is specified
		return errors.New("a root_ca must be provided if verify_subject_alt_name is not empty")
	}

	// If root CA is provided, build a validation context
	var rootCaData *envoycorev3.DataSource
	if tlsData.inlineDataSource {
		rootCaData = pluginutils.InlineStringDataSource(tlsData.rootCA)
	} else {
		rootCaData = pluginutils.FileDataSource(tlsData.rootCA)
	}

	validationCtx := &envoytlsv3.CommonTlsContext_ValidationContext{
		ValidationContext: &envoytlsv3.CertificateValidationContext{
			TrustedCa: rootCaData,
		},
	}
	if len(sanMatchers) > 0 {
		validationCtx.ValidationContext.MatchTypedSubjectAltNames = sanMatchers
	}
	tlsContext.ValidationContextType = validationCtx

	return nil
}

// effectiveWellKnownCACertificates returns the well-known CA set to validate the
// backend against. The CRD requires exactly one trust source, but a policy stored
// before that was enforced (such as one with insecureSkipVerify: false) can name
// none. Such a policy is validated against the system CA set rather than skipping
// validation. Callers handle insecureSkipVerify: true before reaching here.
func effectiveWellKnownCACertificates(tlsConfig *kgateway.TLS) *gwv1.WellKnownCACertificatesType {
	if tlsConfig.WellKnownCACertificates != nil {
		return tlsConfig.WellKnownCACertificates
	}
	if tlsConfig.SecretRef == nil && tlsConfig.Files == nil {
		return new(gwv1.WellKnownCACertificatesSystem)
	}
	return nil
}

// pinsSANToSNI reports whether the backend certificate is pinned to sni: the
// backend is validated against the system CA set, sni is set, and no
// verifySubjectAltNames are given.
func pinsSANToSNI(tlsConfig *kgateway.TLS) bool {
	wellKnown := effectiveWellKnownCACertificates(tlsConfig)
	return wellKnown != nil && *wellKnown == gwv1.WellKnownCACertificatesSystem &&
		len(tlsConfig.VerifySubjectAltNames) == 0 && tlsConfig.Sni != nil
}

// withoutSNISANPin returns a copy of tlsContext without the SAN matcher that
// buildValidationContext derives from sni, or nil if it derived none.
// Dynamic forward proxy clusters send each request's host as the SNI and check
// the certificate against it, and Envoy also enforces the static SAN matchers,
// so a matcher pinned to the policy's sni would reject certificates that are
// valid for the request's host.
func withoutSNISANPin(tlsConfig *kgateway.TLS, tlsContext *envoytlsv3.UpstreamTlsContext) *envoytlsv3.UpstreamTlsContext {
	if tlsContext == nil || !pinsSANToSNI(tlsConfig) {
		return nil
	}
	if tlsContext.GetCommonTlsContext().GetCombinedValidationContext().GetDefaultValidationContext() == nil {
		return nil
	}
	unpinned := proto.Clone(tlsContext).(*envoytlsv3.UpstreamTlsContext)
	unpinned.GetCommonTlsContext().GetCombinedValidationContext().GetDefaultValidationContext().MatchTypedSubjectAltNames = nil
	return unpinned
}

func translateTLSConfig(
	secretGetter SecretGetter,
	tlsConfig *kgateway.TLS,
	namespace string,
) (*envoytlsv3.UpstreamTlsContext, error) {
	tlsContext := &envoytlsv3.CommonTlsContext{
		TlsParams: &envoytlsv3.TlsParameters{}, // default params
	}

	tlsParams, err := parseTLSParameters(tlsConfig.Parameters)
	if err != nil {
		return nil, err
	}
	tlsContext.TlsParams = tlsParams

	if tlsConfig.AlpnProtocols != nil {
		tlsContext.AlpnProtocols = tlsConfig.AlpnProtocols
	}

	if tlsConfig.InsecureSkipVerify != nil && *tlsConfig.InsecureSkipVerify {
		tlsContext.ValidationContextType = &envoytlsv3.CommonTlsContext_ValidationContext{}
	} else {
		if err := buildTLSContext(tlsConfig, secretGetter, namespace, tlsContext); err != nil {
			return nil, err
		}
	}

	return &envoytlsv3.UpstreamTlsContext{
		CommonTlsContext:   tlsContext,
		Sni:                ptr.Deref(tlsConfig.Sni, ""),
		AllowRenegotiation: ptr.Deref(tlsConfig.AllowRenegotiation, false),
	}, nil
}

func parseTLSParameters(tlsParameters *kgateway.TLSParameters) (*envoytlsv3.TlsParameters, error) {
	if tlsParameters == nil {
		return nil, nil
	}

	maxVersion := ptr.Deref(tlsParameters.MaxVersion, kgateway.TLSVersionAUTO)
	minVersion := ptr.Deref(tlsParameters.MinVersion, kgateway.TLSVersionAUTO)

	tlsMaxVersion, err := parseTLSVersion(&maxVersion)
	if err != nil {
		return nil, err
	}
	tlsMinVersion, err := parseTLSVersion(&minVersion)
	if err != nil {
		return nil, err
	}

	return &envoytlsv3.TlsParameters{
		CipherSuites:              tlsParameters.CipherSuites,
		EcdhCurves:                tlsParameters.EcdhCurves,
		SignatureAlgorithms:       tlsParameters.SignatureAlgorithms,
		TlsMinimumProtocolVersion: tlsMinVersion,
		TlsMaximumProtocolVersion: tlsMaxVersion,
	}, nil
}

func parseTLSVersion(tlsVersion *kgateway.TLSVersion) (envoytlsv3.TlsParameters_TlsProtocol, error) {
	switch *tlsVersion {
	case kgateway.TLSVersion1_0:
		return envoytlsv3.TlsParameters_TLSv1_0, nil
	case kgateway.TLSVersion1_1:
		return envoytlsv3.TlsParameters_TLSv1_1, nil
	case kgateway.TLSVersion1_2:
		return envoytlsv3.TlsParameters_TLSv1_2, nil
	case kgateway.TLSVersion1_3:
		return envoytlsv3.TlsParameters_TLSv1_3, nil
	case kgateway.TLSVersionAUTO:
		return envoytlsv3.TlsParameters_TLS_AUTO, nil
	default:
		return 0, fmt.Errorf("invalid TLS version: %s", *tlsVersion)
	}
}
