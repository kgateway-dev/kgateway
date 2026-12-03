# Client Certificates for mTLS Testing

This directory contains client certificates used for mutual TLS (mTLS) testing with the `verify-certificate-hash` annotation and `FrontendTLSConfig`.

## Directory Structure

Certificates are organized into subdirectories:

- **`certs/ca1/`** - CA certificate 1 and its related client certificates:
  - `ca-cert-configmap.yaml` - CA certificate 1 (ConfigMap)
  - `client-cert-secret.yaml` - Client certificate for FrontendTLSConfig tests (signed by CA 1)
  - `client-certs-8443-9443-secret.yaml` - Client certificates for ports 8443 and 9443 (signed by CA 1)

- **`certs/ca2/`** - CA certificate 2 and its related client certificates:
  - `ca-cert-2-configmap.yaml` - CA certificate 2 (ConfigMap)
  - `client-cert-2-secret.yaml` - Client certificate for multiple CA tests (signed by CA 2)

- **`certs/ca-alt-names/`** - CA certificate and client certificates for verify-subject-alt-names tests:
  - `ca-alt-names-configmap.yaml` - CA certificate for SAN validation (ConfigMap)
  - `client-matching-san-secret.yaml` - Client certificate with matching SAN (Secret)
  - `client-non-matching-san-secret.yaml` - Client certificate with non-matching SAN (Secret)

- **`certs/ca-sigalgs/`** - CA certificate and client certificates for signature-algorithms tests:
  - `ca-sigalgs-configmap.yaml` - CA certificate (ConfigMap)
  - `client-matching-signature-secret.yaml` - Client certificate with matching RSA signature (Secret)
  - `client-non-matching-signature-secret.yaml` - Client certificate with non-matching ECDSA signature (Secret)

**Note**: Tests only use the Kubernetes secrets (YAML manifests) which contain base64-encoded certificates. Raw certificate files (`.crt`, `.key`, `.pem`) are not present in this repository - they are artifacts from certificate generation that can be regenerated using the commands in the Certificate Generation section below.

**Note**: During certificate generation, intermediate files like `.csr` (Certificate Signing Request) and `.srl` (serial number) files may be created. These are temporary artifacts and are not committed to the repository - only the final certificates in the YAML manifests are required.

**Note**: The server TLS certificates (`tls-rsa-secret.yaml`, `tls-ecdsa-p256-secret.yaml`) are located at the testdata root level alongside other Kubernetes manifests like `gw.yaml`, `curl-pod-with-certs.yaml`, and `curl-namespace.yaml` (which creates the `curl` namespace the curl pod and its mounted client-cert Secrets live in).

These certificates are signed by the CA certificates in `certs/ca1/ca-cert-configmap.yaml` and `certs/ca2/ca-cert-2-configmap.yaml`, allowing them to work with both validation mechanisms:
- `verify-certificate-hash`: Validates the specific certificate hash (certificate pinning)
- `FrontendTLSConfig`: Validates the certificate chain against the CA

## Certificate Generation

The CA certificates and the client certificates they sign use a 100-year validity (`-days 36500`) so the
fixtures do not expire under CI. Re-signing the port 8443 or 9443 client certificate changes its SHA256
fingerprint, so update the `verify-certificate-hash` values in `gw.yaml` and the hashes listed below.

### Step 1: Generate CA Certificate and Key
```bash
openssl genrsa -out ca-key.pem 2048
openssl req -new -x509 -days 36500 -key ca-key.pem -out ca-cert.pem \
  -subj "/CN=Test CA/O=Test Org"
```

### Step 2: Generate Client Certificate for Port 8443
```bash
openssl genrsa -out client-8443.key 2048
openssl req -new -key client-8443.key -out client-8443.csr \
  -subj "/C=US/ST=California/L=San Francisco/O=Client Inc./CN=client.example.com"
openssl x509 -req -days 36500 -in client-8443.csr -CA ca-cert.pem -CAkey ca-key.pem \
  -CAcreateserial -out client-8443.crt
```

### Step 3: Generate Client Certificate for Port 9443
```bash
openssl genrsa -out client-9443.key 2048
openssl req -new -key client-9443.key -out client-9443.csr \
  -subj "/C=US/ST=California/L=San Francisco/O=Client Inc./CN=client-alt.example.com"
openssl x509 -req -days 36500 -in client-9443.csr -CA ca-cert.pem -CAkey ca-key.pem \
  -CAcreateserial -out client-9443.crt
```

### Step 4: Generate Client Certificate for FrontendTLSConfig Tests (Ports 8444/8445)
```bash
openssl genrsa -out client-frontend.key 2048
openssl req -new -key client-frontend.key -out client-frontend.csr \
  -subj "/CN=client.example.com/O=Test Org"
openssl x509 -req -days 36500 -in client-frontend.csr -CA ca-cert.pem -CAkey ca-key.pem \
  -CAcreateserial -out client-frontend.crt
# Base64 encode and update certs/ca1/client-cert-secret.yaml:
base64 -i client-frontend.crt | tr -d '\n'
base64 -i client-frontend.key | tr -d '\n'
```

### Step 5: Generate Second CA Certificate for Multiple CA Tests
```bash
# Generate second CA certificate and key
openssl genrsa -out ca2-key.pem 2048
openssl req -new -x509 -days 36500 -key ca2-key.pem -out ca2-cert.pem \
  -subj "/CN=Test CA 2/O=Test Org"
# Base64 encode and update certs/ca2/ca-cert-2-configmap.yaml:
base64 -i ca2-cert.pem | tr -d '\n'
```

### Step 6: Generate Client Certificate Signed by Second CA (Port 8446)
```bash
# Generate client certificate signed by CA 2
openssl genrsa -out client2-key.pem 2048
openssl req -new -key client2-key.pem -out client2.csr \
  -subj "/CN=client2.example.com/O=Test Org"
openssl x509 -req -days 36500 -in client2.csr -CA ca2-cert.pem -CAkey ca2-key.pem \
  -CAcreateserial -out client2-cert.pem
# Base64 encode and update certs/ca2/client-cert-2-secret.yaml:
base64 -i client2-cert.pem | tr -d '\n'
base64 -i client2-key.pem | tr -d '\n'
```

### SHA256 Fingerprints
To calculate the SHA256 fingerprint (used in `verify-certificate-hash` annotation):
```bash
# For port 8443 certificate
openssl x509 -in client-8443.crt -noout -fingerprint -sha256 | cut -d= -f2 | \
  tr -d ':' | awk '{for(i=1;i<=length($0);i+=2) printf "%s:", substr($0,i,2); print ""}' | \
  sed 's/:$//' | tr '[:lower:]' '[:upper:]'

# For port 9443 certificate
openssl x509 -in client-9443.crt -noout -fingerprint -sha256 | cut -d= -f2 | \
  tr -d ':' | awk '{for(i=1;i<=length($0);i+=2) printf "%s:", substr($0,i,2); print ""}' | \
  sed 's/:$//' | tr '[:lower:]' '[:upper:]'
```

**Calculated hashes:**
- **Port 8443 cert**: `E4:A2:A4:F3:A5:3B:30:74:61:59:28:11:F1:E2:6A:3F:49:7B:8A:F7:BC:F8:0C:26:09:18:D8:8F:8B:D5:50:E8`
- **Port 9443 cert**: `F3:9B:35:25:7B:C2:94:AF:E1:00:F8:3D:5C:2E:42:98:C9:0A:80:76:A4:1C:2B:C9:DC:B8:C1:FD:AC:89:55:E2`

## Usage in Tests

### Test File Mapping
In the tests, these certificates are mounted into the curl pod from Kubernetes secrets at:
- `/etc/client-certs/client-8443.crt` / `/etc/client-certs/client-8443.key` - Certificate for port 8443 listener (from `client-certs` secret, source: `certs/ca1/client-certs-8443-9443-secret.yaml`)
- `/etc/client-certs/client-9443.crt` / `/etc/client-certs/client-9443.key` - Certificate for port 9443 listener (from `client-certs` secret, source: `certs/ca1/client-certs-8443-9443-secret.yaml`)
- `/etc/client-certs-frontend/tls.crt` / `/etc/client-certs-frontend/tls.key` - Certificate for FrontendTLSConfig tests on ports 8444/8445 (from `client-cert` secret, source: `certs/ca1/client-cert-secret.yaml`, signed by CA 1)
- `/etc/client-certs-2-frontend/tls.crt` / `/etc/client-certs-2-frontend/tls.key` - Certificate for multiple CA tests on port 8446 (from `client-cert-2` secret, source: `certs/ca2/client-cert-2-secret.yaml`, signed by CA 2)
- `/etc/client-matching-san/tls.crt` / `/etc/client-matching-san/tls.key` - Certificate with SAN `DNS:mtls.example.com` for verify-subject-alt-names test (should succeed) (from `client-matching-san` secret, source: `certs/ca-alt-names/client-matching-san-secret.yaml`)
- `/etc/client-non-matching-san/tls.crt` / `/etc/client-non-matching-san/tls.key` - Certificate with SAN `DNS:mtls-alt.example.com` for verify-subject-alt-names test (should fail) (from `client-non-matching-san` secret, source: `certs/ca-alt-names/client-non-matching-san-secret.yaml`)

### Gateway Configuration
- **Port 8443** (mtls.example.com): `verify-certificate-hash` = SHA256 of the port 8443 certificate + default FrontendTLSConfig (AllowInsecureFallback)
- **Port 9443** (mtls-alt.example.com): `verify-certificate-hash` = SHA256 of the port 9443 certificate + default FrontendTLSConfig (AllowInsecureFallback)
- **Port 8444** (example.com): FrontendTLSConfig per-port (AllowInsecureFallback) - client cert optional
- **Port 8445** (example.com): FrontendTLSConfig per-port (AllowValidOnly) - client cert required
- **Port 8446** (*.example.com): FrontendTLSConfig per-port (AllowValidOnly) with **multiple CA cert refs** (ca-cert and ca-cert-2) for wildcard domain - client cert required, accepts certs signed by either CA
- **Port 8447** (mtls.example.com): `verify-subject-alt-names: "mtls.example.com"` + FrontendTLSConfig per-port (AllowValidOnly) with `ca-alt-names-cert` CA - client cert required with SAN validation
- **Port 8448** (mtls.example.com): `signature-algorithms: "rsa_pss_rsae_sha256"` + FrontendTLSConfig per-port (AllowValidOnly) with `ca-sigalgs-cert` CA - client cert required with supported signature

### Test Validation

#### verify-certificate-hash Tests (TestVerifyCertificateHash)
The test suite uses these certificates with curl's `--cert` and `--key` flags to validate:
1. Connections succeed when the client cert hash matches the configured hash on each listener
2. Connections fail when the client cert hash doesn't match (cross-validation between ports)
3. Connections fail when no client cert is provided to an mTLS-enabled listener
4. The regular listener (port 443) works without client certificates

#### verify-subject-alt-names Tests (TestVerifySubjectAltNames)
The test suite validates that client certificates are checked for matching Subject Alternative Name extensions:
1. **Port 8447** requires `verify-subject-alt-names: "mtls.example.com"` - accepts `client-matching-san.crt` (has matching `DNS:mtls.example.com` SAN), rejects `client-non-matching-san.crt` (has non-matching `DNS:mtls-alt.example.com` SAN)
2. Ensures that certificates without the required SAN entries are properly rejected during mutual TLS handshake

#### signature-algorithms Tests (TestVerifySubjectAltNames)
The test suite validates that client certificates are only accepted if they have supported signature algorithms:
1. **Port 8448** requires `signature-algorithms: "rsa_pss_rsae_sha256"` - accepts `client-matching-signature.crt` (has matching `RSA+SHA256` signature), rejects `client-non-matching-signature.crt` (has non-matching `ECDSA+SHA256` signature)
2. Ensures that certificates without the supported signatures are properly rejected during mutual TLS handshake

#### FrontendTLSConfig Tests (TestFrontendTLSConfig)
The test suite validates FrontendTLSConfig behavior:
1. Port 8445 (AllowValidOnly): Connections fail without client cert (exit code 16 - SSL error)
2. Port 8445 (AllowValidOnly): Connections succeed with valid client cert signed by CA
3. Port 8444 (AllowInsecureFallback): Connections succeed without client cert
4. Port 8444 (AllowInsecureFallback): Connections succeed with valid client cert signed by CA

#### Multiple CA Certificates Tests (TestMultipleCACertificates)
The test suite validates that FrontendTLSConfig supports multiple CA certificate references for wildcard domains (as specified in issue #12938):
1. Port 8446 (AllowValidOnly with multiple CA refs, wildcard domain *.example.com): Connections succeed with client cert signed by first CA (ca-cert) when accessing test.example.com
2. Port 8446 (AllowValidOnly with multiple CA refs, wildcard domain *.example.com): Connections succeed with client cert signed by second CA (ca-cert-2) when accessing test.example.com
3. Port 8446 (AllowValidOnly with multiple CA refs, wildcard domain *.example.com): Connections fail without client cert (exit code 16 - SSL error)

**Note**: Both `verify-certificate-hash` and `FrontendTLSConfig` can be used together on the same listener. The `verify-certificate-hash` validates the specific certificate hash (certificate pinning), while `FrontendTLSConfig` validates the certificate chain against the CA.

**Multiple CA Support**: FrontendTLSConfig supports multiple CA certificate references in the `caCertificateRefs` array. When multiple CAs are configured, client certificates signed by any of the configured CAs will be accepted. This is useful for scenarios where you need to support clients with certificates from different certificate authorities (e.g., during CA migration or supporting multiple client organizations). This feature works with wildcard domains, allowing multiple root CA certs for the same wildcard domain pattern (e.g., `*.example.com`).
