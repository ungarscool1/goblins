# Agent image: OpenCode and the Goblins driver that runs it. Built from the root of this
# repository, since the driver is part of it:
#   docker build -f deploy/images/agent-opencode/Dockerfile .
#
# The driver refuses any other version, so an upgrade changes internal/opencode/event.go too, and
# waits until the adversarial tests of ADR 0010 pass with it.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS driver
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
  go build -trimpath -ldflags "-s -w" -o /out/goblins-opencode ./cmd/goblins-opencode

FROM --platform=$BUILDPLATFORM debian:13-slim AS opencode
ARG TARGETARCH
ARG OPENCODE_VERSION=2.6.6
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl
RUN set -eu; \
  case "$TARGETARCH" in \
    arm64) name=arm64 sha=503b9673ef2d38ff0ac9253388b9eb51a239d7d11af2fc8388d9872e0a67bba2 ;; \
    amd64) name=x64 sha=66c939505a2f03124afbe472501be419ab12c41458563ae09932c8bc6aa5072e ;; \
    *) echo "no OpenCode release is pinned for '$TARGETARCH'" >&2; exit 1 ;; \
  esac; \
  curl -fsSL --retry 3 -o /tmp/opencode.tar.gz \
    "https://github.com/anomalyco/opencode/releases/download/v${OPENCODE_VERSION}/opencode-linux-${name}.tar.gz"; \
  echo "$sha  /tmp/opencode.tar.gz" | sha256sum -c -; \
  mkdir /out; tar -xzf /tmp/opencode.tar.gz -C /out opencode; \
  chown root:root /out/opencode; chmod 0755 /out/opencode

FROM debian:13-slim
RUN useradd --uid 10001 --create-home agent \
  && mkdir -p /opencode-data /workspace /etc/opencode && chown 10001:10001 /opencode-data /workspace
COPY --from=opencode /out/opencode /usr/local/bin/opencode
COPY --from=driver /out/goblins-opencode /usr/local/bin/goblins-opencode
# The policy that outranks all other settings. The driver holds a copy, and refuses to run if this
# file is missing or differs.
COPY --chmod=0644 internal/opencode/driver/policy.json /etc/opencode/opencode.json
USER 10001
# The driver sets these for OpenCode too. Here, they cover OpenCode started by hand.
ENV OPENCODE_DISABLE_AUTOUPDATE=1 OPENCODE_DISABLE_MODELS_FETCH=1
WORKDIR /workspace
ENTRYPOINT []
CMD ["opencode", "--version"]
