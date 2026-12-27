# Caddy Dockerfile — conditional DNS-01 plugin build
#
# When CADDY_DNS_PROVIDER is set (e.g. 'namecheap', 'cloudflare', 'route53'),
# this build recompiles Caddy with the corresponding caddy-dns plugin via xcaddy.
# When CADDY_DNS_PROVIDER is empty, the unmodified stock Caddy binary is taken
# from the official caddy:alpine runtime stage: caddy:builder is a toolchain
# image with no Caddy binary to copy.
#
# Usage:
#   docker compose build --build-arg CADDY_DNS_PROVIDER=namecheap
#   # Or set CADDY_DNS_PROVIDER in .env and run:
#   docker compose build caddy

ARG CADDY_DNS_PROVIDER

# Official stock Caddy runtime providing the unmodified /usr/bin/caddy binary.
FROM caddy:alpine AS caddy-stock

FROM caddy:builder AS builder

ARG CADDY_DNS_PROVIDER

WORKDIR /build

# Stock fallback first: caddy:builder ships no Caddy binary, so the official
# caddy:alpine runtime stage is the only valid stock source. A configured
# provider overwrites /tmp/caddy with the xcaddy-compiled binary below.
COPY --from=caddy-stock /usr/bin/caddy /tmp/caddy

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    if [ -n "${CADDY_DNS_PROVIDER}" ]; then \
      echo "→ Building Caddy with caddy-dns/${CADDY_DNS_PROVIDER} plugin"; \
      xcaddy build \
        --with github.com/caddy-dns/${CADDY_DNS_PROVIDER} \
        --output /tmp/caddy; \
    else \
      echo "→ No DNS provider set — using stock Caddy binary from caddy:alpine"; \
    fi

FROM caddy:alpine

COPY --from=builder /tmp/caddy /usr/bin/caddy

# Verify the binary works
RUN caddy version

ARG PORTCULLIS_BUILD_VERSION=dev
ARG PORTCULLIS_BUILD_REVISION=unknown
LABEL org.opencontainers.image.version="$PORTCULLIS_BUILD_VERSION" \
      org.opencontainers.image.revision="$PORTCULLIS_BUILD_REVISION"
