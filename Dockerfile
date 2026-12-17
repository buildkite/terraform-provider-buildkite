FROM golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS base

RUN apt-get update \
    && apt-get install -y unzip

COPY --from=hashicorp/terraform:1.17@sha256:6e9c1e647c31a960dc9b59e13272f9111d90010c10b717f77ffb324767660475 /bin/terraform /usr/local/bin/terraform

WORKDIR /work
ENV GOCACHE=/root/.cache/go-build

# Modules and compiled packages are cached in Compose's runtime volumes. A build
# cache mount here would not populate those volumes and would download twice.

FROM base AS test
ARG TARGETARCH
# Official v1.13.0 release archives, verified against its published checksums.
# Keep the version, archive names and checksums together when upgrading.
RUN set -eu; \
    case "$TARGETARCH" in \
        amd64) checksum=11ccddeaf708ef228889f9fe2f68291a75b27013ddfc3b18156e094f5f40e8ee ;; \
        arm64) checksum=7644a4c5cd1bb978d56245aeab25a586ac5ac62adebed20a399548867c13499d ;; \
        *) echo "Unsupported gotestsum architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl --fail --show-error --silent --location --retry 3 \
        "https://github.com/gotestyourself/gotestsum/releases/download/v1.13.0/gotestsum_1.13.0_linux_${TARGETARCH}.tar.gz" \
        --output /tmp/gotestsum.tar.gz; \
    echo "$checksum  /tmp/gotestsum.tar.gz" | sha256sum --check --strict; \
    tar -xzf /tmp/gotestsum.tar.gz -C /usr/local/bin gotestsum; \
    rm /tmp/gotestsum.tar.gz

# Preserve the default image's snapshot/release tooling for existing callers.
FROM base AS release
COPY --from=goreleaser/goreleaser:v2.20.6@sha256:c936fa7223dad39e2f0dfee643bfc14d14a55acc96ae8a7bc68f02633e24a223 /usr/bin/goreleaser /usr/local/bin/goreleaser
