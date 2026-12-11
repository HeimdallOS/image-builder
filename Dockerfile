# SPDX-License-Identifier: Apache-2.0
# Copyright The HeimdallOS Authors.

FROM --platform=$BUILDPLATFORM golang:1.26 AS build

WORKDIR /src

COPY go.mod go.sum ./
COPY recipe/go.mod recipe/go.sum recipe/
RUN go mod download

COPY . .

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/image-builder ./cmd/image-builder

# cosign signs the artefacts. The binary is checked against the checksum
# published with the cosign release.
FROM --platform=$BUILDPLATFORM debian:bookworm-slim AS cosign

ARG TARGETARCH
ARG COSIGN_VERSION=v3.1.6
ARG COSIGN_SHA256_AMD64=318a99ade4156a0c4113aa983b46c0a0830fa7896a096c63121ee47b610a94c6
ARG COSIGN_SHA256_ARM64=bbb2ebc765f483cf9fac42da8763dddc2b55b350ee12ea0c44a520a6d6d52334

ADD https://github.com/sigstore/cosign/releases/download/${COSIGN_VERSION}/cosign-linux-${TARGETARCH} /cosign
RUN case "${TARGETARCH}" in \
      amd64) sum="${COSIGN_SHA256_AMD64}" ;; \
      arm64) sum="${COSIGN_SHA256_ARM64}" ;; \
      *) echo "no cosign checksum for ${TARGETARCH}" >&2; exit 1 ;; \
    esac \
    && echo "${sum}  /cosign" | sha256sum -c - \
    && chmod 0755 /cosign

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/image-builder /image-builder
COPY --from=cosign /cosign /usr/local/bin/cosign

USER 65532:65532

# public API
EXPOSE 8080
# uploads from build Jobs
EXPOSE 8081

ENTRYPOINT ["/image-builder"]
