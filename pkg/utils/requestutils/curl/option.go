package curl

import (
	"context"
	"encoding/base64"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// TLS version constants for use with WithTLSVersion and WithTLSMaxVersion
const (
	TLSVersion10 = "1.0"
	TLSVersion11 = "1.1"
	TLSVersion12 = "1.2"
	TLSVersion13 = "1.3"
)

// Common cipher suite constants (OpenSSL names) for use with WithCiphers
const (
	CipherECDHERSAAES128GCMSHA256 = "ECDHE-RSA-AES128-GCM-SHA256"
	CipherECDHERSAAES256GCMSHA384 = "ECDHE-RSA-AES256-GCM-SHA384"
)

// Curve constants for use with WithCurves
const (
	CurveX25519     = "X25519"
	CurvePrime256v1 = "prime256v1"
)

// Signature algorithms constants for use with WithSignatureAlgorithms
const (
	SignatureAlgorithmRSAPSSRSAESHA256     = "rsa_pss_rsae_sha256"
	SignatureAlgorithmECDSASECP256R1SHA256 = "ecdsa_secp256r1_sha256"
)

// Option represents an option for a curl request.
type Option func(config *requestConfig)

// Extend returns a new Option slice containing base followed by extra.
//
// Use this instead of append(base, extra...) whenever base is a shared or reused
// slice: append may write into base's spare capacity, so two callers extending
// the same base can silently clobber each other's options.
func Extend(base []Option, extra ...Option) []Option {
	return slices.Concat(base, extra)
}

// WithContext returns the Option to set a context on the curl request. The context
// is used by ExecuteRequest to build the http.Request and aborts the in-flight
// call when ctx cancels.
func WithContext(ctx context.Context) Option {
	return func(config *requestConfig) {
		config.ctx = ctx
	}
}

// WithDialContext returns the Option to open connections with dial instead of the default dialer,
// e.g. to send through a port-forward. Only ExecuteRequest honors it; the curl binary ignores it.
func WithDialContext(dial func(ctx context.Context, network, addr string) (net.Conn, error)) Option {
	return func(config *requestConfig) {
		config.dialContext = dial
	}
}

// VerboseOutput returns the Option to emit a verbose output for the  curl request
// https://curl.se/docs/manpage.html#-v
func VerboseOutput() Option {
	return func(config *requestConfig) {
		config.verbose = true
	}
}

// IgnoreServerCert returns the Option to ignore the server certificate in the curl request
// https://curl.se/docs/manpage.html#-k
func IgnoreServerCert() Option {
	return func(config *requestConfig) {
		config.ignoreServerCert = true
	}
}

// Silent returns the Option to enable silent mode for the curl request
// https://curl.se/docs/manpage.html#-s
func Silent() Option {
	return func(config *requestConfig) {
		config.silent = true
	}
}

// WithHeadersOnly returns the Option to only return headers with the curl response
// https://curl.se/docs/manpage.html#-I
func WithHeadersOnly() Option {
	return func(config *requestConfig) {
		config.headersOnly = true
	}
}

// WithConnectionTimeout returns the Option to set a connection timeout on the curl request
// https://curl.se/docs/manpage.html#--connect-timeout
// https://curl.se/docs/manpage.html#-m
func WithConnectionTimeout(seconds int) Option {
	return func(config *requestConfig) {
		config.connectionTimeout = seconds
	}
}

// WithMethod returns the Option to set the method for the curl request
// https://curl.se/docs/manpage.html#-X
func WithMethod(method string) Option {
	return func(config *requestConfig) {
		config.method = method
	}
}

// WithPort returns the Option to set the port for the curl request
func WithPort(port int) Option {
	return func(config *requestConfig) {
		config.port = port
	}
}

// WithHost returns the Option to set the host for the curl request
func WithHost(host string) Option {
	return func(config *requestConfig) {
		config.host = host
	}
}

// WithHostPort returns the Option to set the host and port for the curl request.
// The provided string is assumed to have the format [HOST]:[PORT], where an IPv6
// host is bracketed as in a URL ("[::1]:8080"). The brackets are stripped, so the
// stored host is always the bare address.
func WithHostPort(hostPort string) Option {
	return func(config *requestConfig) {
		host := "unset"
		port := 0
		if h, p, err := net.SplitHostPort(hostPort); err == nil {
			host = h
			port, _ = strconv.Atoi(p)
		}

		WithHost(host)(config)
		WithPort(port)(config)
	}
}

// WithSni returns the Option to configure a custom address to connect to
// https://curl.se/docs/manpage.html#--resolve
func WithSni(sni string) Option {
	return func(config *requestConfig) {
		config.sni = sni
	}
}

// WithCaFile returns the Option to configure the certificate file used to verify the peer
// https://curl.se/docs/manpage.html#--cacert
func WithCaFile(caFile string) Option {
	return func(config *requestConfig) {
		config.caFile = caFile
	}
}

// WithPath returns the Option to configure the path of the curl request
// The provided path is expected to not contain a leading `/`,
// so if it is provided, it will be trimmed
func WithPath(path string) Option {
	return func(config *requestConfig) {
		config.path = strings.TrimPrefix(path, "/")
	}
}

// WithQueryParameters returns the Option to configure the query parameters of the curl request
func WithQueryParameters(parameters map[string]string) Option {
	return func(config *requestConfig) {
		config.queryParameters = parameters
	}
}

// WithRetries returns the Option to configure the retries for the curl request
// https://curl.se/docs/manpage.html#--retry
// https://curl.se/docs/manpage.html#--retry-delay
// https://curl.se/docs/manpage.html#--retry-max-time
func WithRetries(retry, retryDelay, retryMaxTime int) Option {
	return func(config *requestConfig) {
		config.retry = retry
		config.retryDelay = retryDelay
		config.retryMaxTime = retryMaxTime
	}
}

// WithRetryConnectionRefused returns the Option to configure the retry behavior
// for the curl request, when the connection is refused
// https://curl.se/docs/manpage.html#--retry-connrefused
func WithRetryConnectionRefused(retryConnectionRefused bool) Option {
	return func(config *requestConfig) {
		config.retryConnectionRefused = retryConnectionRefused
	}
}

// WithoutRetries returns the Option to disable retries for the curl request
func WithoutRetries() Option {
	return func(config *requestConfig) {
		WithRetries(0, -1, 0)(config)
		WithRetryConnectionRefused(false)
	}
}

// WithPostBody returns the Option to configure a curl request to execute a post request with the provided json body
func WithPostBody(body string) Option {
	return func(config *requestConfig) {
		WithMethod(http.MethodPost)(config)
		WithBody(body)(config)
		WithContentType("application/json")(config)
	}
}

// WithFormBody returns the Option to send body with a form Content-Type, the way `curl -d` does.
// ExecuteRequest sends no Content-Type for a plain WithBody, which some servers treat as binary.
func WithFormBody(body string) Option {
	return func(config *requestConfig) {
		WithBody(body)(config)
		WithContentType("application/x-www-form-urlencoded")(config)
	}
}

// WithBody returns the Option to configure the body for a curl request
// https://curl.se/docs/manpage.html#-d
func WithBody(body string) Option {
	return func(config *requestConfig) {
		config.body = body
	}
}

// WithContentType returns the Option to configure the Content-Type header for the curl request
func WithContentType(contentType string) Option {
	return func(config *requestConfig) {
		WithHeader("Content-Type", contentType)(config)
	}
}

// WithHostHeader returns the Option to configure the Host header for the curl request
func WithHostHeader(host string) Option {
	return func(config *requestConfig) {
		WithHeader("Host", host)(config)
	}
}

func WithIgnoreBody() Option {
	return func(config *requestConfig) {
		config.ignoreBody = true
	}
}

// WithHeader returns the Option to configure a basic auth header for the curl request
func WithBasicAuth(username string, password string) Option {
	auth := username + ":" + password
	basicAuth := base64.StdEncoding.EncodeToString([]byte(auth))
	return func(config *requestConfig) {
		WithHeader("Authorization", "Basic "+basicAuth)(config)
	}
}

// WithHeader returns the Option to configure a header for the curl request
// https://curl.se/docs/manpage.html#-H
func WithHeader(key, value string) Option {
	return func(config *requestConfig) {
		config.headers[key] = []string{value}
	}
}

// WithHeaders returns the Option to configure a list of headers for the curl request
func WithHeaders(headers map[string]string) Option {
	return func(config *requestConfig) {
		if config.headers == nil {
			config.headers = make(map[string][]string)
		}
		for h, v := range headers {
			config.headers[h] = []string{v}
		}
	}
}

// WithMultiHeaders returns the Option to configure multi headers with the same key but
// different values for the curl request
func WithMultiHeader(key string, values []string) Option {
	return func(config *requestConfig) {
		config.headers[key] = values
	}
}

// WithScheme returns the Option to configure the scheme for the curl request
func WithScheme(scheme string) Option {
	return func(config *requestConfig) {
		config.scheme = scheme
	}
}

// WithArgs allows developers to append arbitrary args to the curl request
// This should mainly be used for debugging purposes. If there is an argument that the current Option
// set doesn't yet support, it should be added explicitly, to make it easier for developers to utilize
func WithArgs(args []string) Option {
	return func(config *requestConfig) {
		config.additionalArgs = args
	}
}

func WithCookie(cookie string) Option {
	return func(config *requestConfig) {
		config.cookie = cookie
	}
}

func WithCookieJar(cookieJar string) Option {
	return func(config *requestConfig) {
		config.cookieJar = cookieJar
	}
}

// WithRequestTarget returns the Option to send target, exactly as written, as the
// request target. The request target is the path and query in the request line. This
// lets a test send what a client normally does not, such as a URL fragment.
// https://curl.se/docs/manpage.html#--request-target
func WithRequestTarget(target string) Option {
	return func(config *requestConfig) {
		config.requestTarget = target
	}
}

func WithProxyProto() Option {
	return func(config *requestConfig) {
		config.proxyProto = true
	}
}

// WithHTTP11 returns the Option to force HTTP/1.1 protocol
// https://curl.se/docs/manpage.html#--http11
func WithHTTP11() Option {
	return func(config *requestConfig) {
		config.http11 = true
	}
}

// WithHTTP2 returns the Option to force HTTP/2 protocol
// https://curl.se/docs/manpage.html#--http2
func WithHTTP2() Option {
	return func(config *requestConfig) {
		config.http2 = true
	}
}

// WithCiphers returns the Option to configure cipher suites to use in TLS negotiation
// https://curl.se/docs/manpage.html#--ciphers
func WithCiphers(cipherList string) Option {
	return func(config *requestConfig) {
		config.ciphers = cipherList
	}
}

// WithCurves returns the Option to configure elliptic curves to use in TLS key exchange
// https://curl.se/docs/manpage.html#--curves
func WithCurves(curveList string) Option {
	return func(config *requestConfig) {
		config.curves = curveList
	}
}

// WithSignatureAlgorithms returns the Option to configure signature algorithms to use in TLS certificate validation
// https://curl.se/docs/manpage.html#--sigalgs
func WithSignatureAlgorithms(algorithmList string) Option {
	return func(config *requestConfig) {
		config.signatureAlgorithms = algorithmList
	}
}

// WithTLSVersion returns the Option to configure the minimum TLS version to use
// https://curl.se/docs/manpage.html#--tlsv10
// https://curl.se/docs/manpage.html#--tlsv11
// https://curl.se/docs/manpage.html#--tlsv12
// https://curl.se/docs/manpage.html#--tlsv13
func WithTLSVersion(version string) Option {
	return func(config *requestConfig) {
		config.tlsVersion = version
	}
}

// WithTLSMaxVersion returns the Option to configure the maximum TLS version to use
// https://curl.se/docs/manpage.html#--tls-max
func WithTLSMaxVersion(version string) Option {
	return func(config *requestConfig) {
		config.tlsMaxVersion = version
	}
}

// WithClientCert returns the Option to configure client certificate and key for mTLS
// https://curl.se/docs/manpage.html#--cert
// https://curl.se/docs/manpage.html#--key
func WithClientCert(certFile, keyFile string) Option {
	return func(config *requestConfig) {
		config.clientCert = certFile
		config.clientKey = keyFile
	}
}
