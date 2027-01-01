ARG ENVOY_IMAGE
ARG BASE_IMAGE=cgr.dev/chainguard/glibc-dynamic:latest

# Source of the Envoy binary used by the in-process xDS validator
# (validator.NewBinary shells out to `envoy --mode validate`).
FROM $ENVOY_IMAGE AS envoy

# Local builds copy from their main context. The release supplies a named context.
FROM scratch AS rust-module
COPY librust_module.so /librust_module.so

# Minimal distroless runtime. We use the Chainguard glibc-dynamic base
# because both the envoy binary and the Rust dynamic module are dynamically linked
# against glibc (envoy needs libc, libm, libpthread, libdl, librt). The base also
# ships CA certificates for the control plane's outbound TLS. envoy statically
# links libc++ and libgcc, and the kgateway Go binary is built CGO_ENABLED=0
# (fully static), so the runtime does not need libstdc++.
FROM $BASE_IMAGE

ARG GOARCH=amd64

COPY --from=envoy /usr/local/bin/envoy /usr/local/bin/envoy

COPY kgateway-linux-$GOARCH /usr/local/bin/kgateway

ENV ENVOY_DYNAMIC_MODULES_SEARCH_PATH=/usr/local/lib
COPY --from=rust-module /librust_module.so /usr/local/lib/librust_module.so

USER 10101

ENTRYPOINT ["/usr/local/bin/kgateway"]
