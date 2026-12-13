# syntax=docker/dockerfile:1.7
# SPDX-License-Identifier: Apache-2.0
# Copyright The HeimdallOS Authors.
#
# The kubelet image that HeimdallOS nodes run by default. It holds the kubelet
# binary published by the Kubernetes project and the tools the kubelet calls
# for volume mounts and networking. The layout follows the siderolabs/kubelet
# image (Apache-2.0), so a machine configuration can switch between the two
# images without other changes.
#
# Two variants are built: "slim" (tag vX.Y.Z) with the tools most clusters
# need, and "fat" (tag vX.Y.Z-fat) that adds clients for Ceph, CIFS, GlusterFS
# and other storage.

ARG BASE_IMAGE=registry.k8s.io/build-image/debian-base:bookworm-v1.0.9
ARG ALPINE_IMAGE=alpine:3.22
ARG SLIM_PACKAGES="ca-certificates libcap2 iptables nftables nfs-common util-linux"
ARG FAT_PACKAGES="bash ceph-common cifs-utils e2fsprogs ethtool glusterfs-client iproute2 jq procps socat ucf udev xfsprogs"

FROM ${ALPINE_IMAGE} AS fetch

RUN apk add --no-cache cosign

ARG TARGETARCH
ARG KUBELET_VER
ARG KUBELET_URL=https://dl.k8s.io/release/${KUBELET_VER}/bin/linux/${TARGETARCH}/kubelet

ADD ${KUBELET_URL} /kubelet
ADD ${KUBELET_URL}.sha256 /kubelet.sha256
ADD ${KUBELET_URL}.sig /kubelet.sig
ADD ${KUBELET_URL}.cert /kubelet.cert

# The checksum catches a truncated download; the signature proves that the
# Kubernetes release process built the binary. The identity is the one the
# Kubernetes project documents for its signed release artifacts.
RUN echo "$(cat /kubelet.sha256)  /kubelet" | sha256sum -c - && \
    cosign verify-blob /kubelet \
      --signature /kubelet.sig \
      --certificate /kubelet.cert \
      --certificate-identity krel-staging@k8s-releng-prod.iam.gserviceaccount.com \
      --certificate-oidc-issuer https://accounts.google.com && \
    chmod 0755 /kubelet

FROM ${BASE_IMAGE} AS base-image

FROM scratch AS base
COPY --from=base-image / /

FROM base AS slim
ARG SLIM_PACKAGES
RUN clean-install --allow-change-held-packages ${SLIM_PACKAGES}
COPY --from=fetch /kubelet /usr/local/bin/kubelet
LABEL org.opencontainers.image.source="https://github.com/HeimdallOS/heimdall" \
      org.opencontainers.image.description="kubelet for HeimdallOS nodes" \
      org.opencontainers.image.licenses="Apache-2.0"
ENTRYPOINT ["/usr/local/bin/kubelet"]

FROM base AS fat
ARG SLIM_PACKAGES
ARG FAT_PACKAGES
RUN clean-install --allow-change-held-packages ${SLIM_PACKAGES} ${FAT_PACKAGES}
COPY --from=fetch /kubelet /usr/local/bin/kubelet
# iscsid runs on the host as a system extension; the kubelet reaches it
# through this wrapper.
COPY iscsiadm /usr/local/sbin/iscsiadm
LABEL org.opencontainers.image.source="https://github.com/HeimdallOS/heimdall" \
      org.opencontainers.image.description="kubelet for HeimdallOS nodes, with storage clients" \
      org.opencontainers.image.licenses="Apache-2.0"
ENTRYPOINT ["/usr/local/bin/kubelet"]
