package backendconfigpolicy

import (
	"errors"
	"fmt"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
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
	data.inlineDataSource = true

	// ca.crt is optional, but when it is set it goes to Envoy as the trusted CA.
	// Validate it the same way BackendTLSPolicy and Gateway listeners do: Envoy
	// rejects a cluster whose trusted CA does not parse, and without this check
	// the policy would report no error.
	if len(secret.Data["ca.crt"]) > 0 {
		rootCA, err := sslutils.GetCACertFromSecret(secret)
		if err != nil {
			return err
		}
		data.rootCA = rootCA
	}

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
			// Without explicit SANs, translateTLSConfig sets auto_sni_san_validation
			// so the certificate is checked against the SNI that is sent.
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
		// Root CA is required if SAN verification is specified
		if len(sanMatchers) > 0 {
			return errors.New("a root_ca must be provided if verify_subject_alt_name is not empty")
		}
		if ptr.Deref(tlsConfig.AutoSniSanValidation, false) {
			return errors.New("a root_ca must be provided if autoSniSanValidation is set")
		}
		// If no root CA and no SAN verification, no validation context needed
		return nil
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
		CommonTlsContext:     tlsContext,
		Sni:                  ptr.Deref(tlsConfig.Sni, ""),
		AutoHostSni:          ptr.Deref(tlsConfig.AutoHostSni, false),
		AllowRenegotiation:   ptr.Deref(tlsConfig.AllowRenegotiation, false),
		AutoSniSanValidation: validatesSANAgainstSNI(tlsConfig),
	}, nil
}

// translateAutoSni returns the upstream HTTP protocol options that set the SNI
// of new connections from the request, or nil when autoSni is not set. The SAN
// check against that SNI is made by the TLS context's auto_sni_san_validation,
// which checks whatever SNI is sent, so auto_san_validation is not set here.
func translateAutoSni(tlsConfig *kgateway.TLS) *envoycorev3.UpstreamHttpProtocolOptions {
	if tlsConfig.AutoSni == nil {
		return nil
	}
	out := &envoycorev3.UpstreamHttpProtocolOptions{AutoSni: true}
	if tlsConfig.AutoSni.Header != nil {
		out.OverrideAutoSniHeader = string(*tlsConfig.AutoSni.Header)
	}
	return out
}

// validatesSANAgainstSNI reports whether the backend certificate must be valid
// for the SNI that is sent, which Envoy's auto_sni_san_validation checks. It
// uses the SNI actually sent rather than a static matcher, so it follows
// autoHostSni, autoSni and dynamic forward proxy clusters (which send each
// request's host) as well as sni. Besides when autoSniSanValidation asks for it,
// the check is made when validating against the system CA set with no explicit
// verifySubjectAltNames and an SNI configured: a public CA vouches for every
// hostname it has issued for, so the chain alone proves little.
func validatesSANAgainstSNI(tlsConfig *kgateway.TLS) bool {
	if ptr.Deref(tlsConfig.InsecureSkipVerify, false) {
		return false
	}
	if ptr.Deref(tlsConfig.AutoSniSanValidation, false) {
		return true
	}
	wellKnown := effectiveWellKnownCACertificates(tlsConfig)
	sendsSNI := tlsConfig.Sni != nil || ptr.Deref(tlsConfig.AutoHostSni, false) || tlsConfig.AutoSni != nil
	return wellKnown != nil && *wellKnown == gwv1.WellKnownCACertificatesSystem &&
		len(tlsConfig.VerifySubjectAltNames) == 0 && sendsSNI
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
