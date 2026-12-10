FROM golang:1.27.3@sha256:e519d3b0a5b285e5aa53ab9eef02bc6bbb9cb04608389b743a136a9ce75f0d1e AS base

RUN apt-get update \
    && apt-get install -y unzip

COPY --from=hashicorp/terraform:1.17@sha256:6e9c1e647c31a960dc9b59e13272f9111d90010c10b717f77ffb324767660475 /bin/terraform /usr/local/bin/terraform

# Released versions of this provider that upgrade tests pin with
# ExternalProviders, served from Terraform's implied local mirror so terraform
# init does not need registry.terraform.io. Terraform then installs this
# provider only from here, so add every version a test pins. Checksums are from
# each release's signed SHA256SUMS.
ARG TARGETARCH
RUN set -eu; \
    mirror=/usr/share/terraform/plugins/registry.terraform.io/buildkite/buildkite; \
    mkdir -p "$mirror"; \
    for entry in \
        0.27.0_linux_amd64:d095fa907857140282b41c1fa26409d203d1c03db7e6fec1534e305a20df8edd \
        0.27.0_linux_arm64:bec18c7632a8801cfd096a8b97a69b7f1174f3c3ae1c3a5ced010528a728c60c \
        1.26.0_linux_amd64:71bc97e3449abd2d48e1a254e1c757f59382aff90924283605382942aa1aca93 \
        1.26.0_linux_arm64:5bd73b9f68a7fc362a5ff8b33445ffe4815e51b8a9c7edcdfdafe01ab3d22b9e \
        1.49.0_linux_amd64:f6c34b7a27002fd2ff27cfdfc1938dea9b3b5e86bb4d787adf39ceded9ee8416 \
        1.49.0_linux_arm64:2812ae989d95f51b652e7e2f10c849d3ef9020026602ca54349b43ad867efeaf \
        1.50.0_linux_amd64:ddffa8fe93c394828040692b418c386848f20e62f6d4376acaeaa4cd797ff8b9 \
        1.50.0_linux_arm64:11800d8370e22e87b3c532ef207740f0e0afe1893b3e5643706b11ea747190e3; \
    do \
        target="${entry%%:*}"; \
        case "$target" in *"_linux_${TARGETARCH}") ;; *) continue ;; esac; \
        file="terraform-provider-buildkite_${target}.zip"; \
        curl --fail --show-error --silent --location --retry 3 \
            "https://github.com/buildkite/terraform-provider-buildkite/releases/download/v${target%%_*}/${file}" \
            --output "$mirror/$file"; \
        echo "${entry#*:}  $mirror/$file" | sha256sum --check --strict; \
    done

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
COPY --from=goreleaser/goreleaser:v2.20.3@sha256:3019e0e61c99808e42ce60c9cf77f7882685ffd2bd09d18ef6da8f9c9810e71c /usr/bin/goreleaser /usr/local/bin/goreleaser
