#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright The HeimdallOS Authors.
#
# Moves a Talos Linux node to HeimdallOS through the Image Factory layer,
# changing only the host of its installer image. It boots the ISO of a
# schematic from Sidero's Image Factory in QEMU, installs Talos Linux with
# Sidero's installer for the same schematic, and then runs
#   talosctl upgrade --image <image-builder>/installer/<schematic-id>:<version>
# with Sidero's talosctl. The upgrade passes when the node reports the
# HeimdallOS version and still runs the extension of the schematic.
#
# Usage: hack/e2e-factory-upgrade.sh <work-dir>
# Environment: VERSION (HeimdallOS version to upgrade to), REGISTRY (the
# plain HTTP registry for installer images, host:port), TALOS_VERSION (the
# Talos Linux version to start from), SIGNING (as in hack/e2e.sh).

set -euo pipefail

WORK="${1:?usage: $0 <work-dir>}"
VERSION="${VERSION:?set VERSION, for example v1.15.0-dev.8}"
REGISTRY="${REGISTRY:?set REGISTRY, for example 127.0.0.1:5015}"
TALOS_VERSION="${TALOS_VERSION:-v1.14.8}"
SIGNING="${SIGNING:-none}"
FACTORY="https://factory.talos.dev"
BOOT_TIMEOUT="${BOOT_TIMEOUT:-900}"
# QEMU's user network reaches the runner's loopback interface at 10.0.2.2,
# so the node pulls installers from the service on the runner there.
PORT=18100
NODE_SERVICE="10.0.2.2:${PORT}"

DIR="${WORK}/factory-upgrade"
mkdir -p "${DIR}/store" "${DIR}/work"
PIDS=()
trap 'kill "${PIDS[@]}" 2>/dev/null || true' EXIT

step() { echo "::group::$*"; }
done_step() { echo "::endgroup::"; }

# wait_for <seconds> <description> <command...> retries a command until it
# succeeds.
wait_for() {
  local timeout="$1" what="$2"
  shift 2
  local deadline=$((SECONDS + timeout))
  until "$@" > /dev/null 2>&1; do
    if (( SECONDS > deadline )); then
      tail -60 "${DIR}/console.log" || true
      echo "${what} did not happen within ${timeout} seconds" >&2
      return 1
    fi
    sleep 5
  done
}

cat > "${DIR}/schematic.yaml" <<'EOF'
customization:
  extraKernelArgs:
    - console=ttyS0
  systemExtensions:
    officialExtensions:
      - siderolabs/iscsi-tools
EOF

step "start image-builder"
./image-builder serve \
  --builder=docker \
  --listen="127.0.0.1:${PORT}" \
  --internal-listen="127.0.0.1:$((PORT + 1))" \
  --store-dir="${DIR}/store" \
  --work-dir="${DIR}/work" \
  --installer-repository="${REGISTRY}/factory-upgrade/installer" \
  --insecure-registry \
  --signing="${SIGNING}" \
  > "${DIR}/image-builder.log" 2>&1 &
PIDS+=($!)
wait_for 30 "image-builder start" curl -fsS "http://127.0.0.1:${PORT}/healthz"
done_step

step "post the schematic to Sidero's Image Factory and to image-builder"
sidero_id="$(curl -fsS -X POST --data-binary @"${DIR}/schematic.yaml" "${FACTORY}/schematics" | jq -r .id)"
ours="$(curl -fsS -X POST --data-binary @"${DIR}/schematic.yaml" "http://127.0.0.1:${PORT}/schematics")"
echo "${ours}" | jq .
id="$(echo "${ours}" | jq -r .id)"
echo "Image Factory: ${sidero_id}"
echo "image-builder: ${id}"
[[ "${id}" == "${sidero_id}" ]]
./image-builder factory migrate "${id}" --version "${VERSION}" --image-builder "${NODE_SERVICE}"
done_step

step "build the installer through the layer before the node asks for it"
crane manifest --insecure "127.0.0.1:${PORT}/installer/${id}:${VERSION}" | jq .
done_step

step "download Sidero's talosctl ${TALOS_VERSION} and the Talos Linux ISO of the schematic"
base="https://github.com/siderolabs/talos/releases/download/${TALOS_VERSION}"
curl -fsSL -o "${DIR}/talosctl" "${base}/talosctl-linux-amd64"
curl -fsSL -o "${DIR}/sha256sum.txt" "${base}/sha256sum.txt"
(cd "${DIR}" && grep ' talosctl-linux-amd64$' sha256sum.txt | sed 's/talosctl-linux-amd64/talosctl/' | sha256sum -c -)
chmod +x "${DIR}/talosctl"
talosctl() { "${DIR}/talosctl" --talosconfig "${DIR}/talosconfig" "$@"; }
curl -fsSL -o "${DIR}/talos.iso" "${FACTORY}/image/${id}/${TALOS_VERSION}/metal-amd64.iso"
done_step

step "generate a worker configuration that pulls from image-builder over HTTP"
cat > "${DIR}/patch.yaml" <<EOF
machine:
  certSANs: [127.0.0.1]
  install:
    disk: /dev/vda
    image: factory.talos.dev/installer/${id}:${TALOS_VERSION}
  registries:
    mirrors:
      ${NODE_SERVICE}:
        endpoints: [http://${NODE_SERVICE}]
EOF
"${DIR}/talosctl" gen config factory-upgrade https://10.0.2.15:6443 \
  --output-types worker,talosconfig --output "${DIR}" --config-patch @"${DIR}/patch.yaml" --force
"${DIR}/talosctl" --talosconfig "${DIR}/talosconfig" config endpoint 127.0.0.1
"${DIR}/talosctl" --talosconfig "${DIR}/talosconfig" config node 127.0.0.1
done_step

step "boot Talos Linux ${TALOS_VERSION} and install it"
qemu-img create -f qcow2 "${DIR}/disk.qcow2" 10G
# The disk comes first in the boot order: while it is empty, SeaBIOS falls
# through to the ISO, and after the installation the node boots from disk.
qemu-system-x86_64 \
  -enable-kvm -cpu host -m 3072 -smp 2 \
  -drive "file=${DIR}/disk.qcow2,if=virtio,format=qcow2" \
  -cdrom "${DIR}/talos.iso" -boot order=cd \
  -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:50000-:50000" -device virtio-net-pci,netdev=net0 \
  -display none -serial "file:${DIR}/console.log" &
PIDS+=($!)
wait_for 300 "maintenance mode" talosctl apply-config --insecure --nodes 127.0.0.1 --endpoints 127.0.0.1 --file "${DIR}/worker.yaml"
wait_for "${BOOT_TIMEOUT}" "the installed node to answer" talosctl version
talosctl version
talosctl get extensions
done_step

step "upgrade the node to HeimdallOS ${VERSION} by schematic ID"
talosctl upgrade --image "${NODE_SERVICE}/installer/${id}:${VERSION}" --wait --timeout 15m
done_step

step "check the version and the extension on the node"
wait_for "${BOOT_TIMEOUT}" "the upgraded node to answer" talosctl version
talosctl version | tee "${DIR}/version.txt"
grep -A3 '^Server:' "${DIR}/version.txt" | grep -q "Tag:.*${VERSION}"
talosctl get extensions | tee "${DIR}/extensions.txt"
grep -q iscsi-tools "${DIR}/extensions.txt"
done_step

echo "a Talos Linux ${TALOS_VERSION} node moved to HeimdallOS ${VERSION} with installer ${NODE_SERVICE}/installer/${id}:${VERSION}"
