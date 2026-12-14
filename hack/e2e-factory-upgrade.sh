#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright The HeimdallOS Authors.
#
# Moves a Talos Linux node to HeimdallOS through the Image Factory layer,
# changing only the host of its installer image. It posts a schematic to
# Sidero's Image Factory and to image-builder and compares the IDs, shows
# the recipe of the schematic, downloads an ISO and an iPXE script by
# Image Factory paths, boots the Talos Linux ISO of the schematic in QEMU,
# installs it with Sidero's installer, and then runs
#   talosctl upgrade --image <image-builder>/installer/<schematic-id>:<version>
# with Sidero's talosctl (--drain=false, because the node runs no
# Kubernetes). The test passes when the node reports the
# HeimdallOS version and still runs the extension of the schematic.
#
# The commands a user would type are printed with a "$" prompt, so that a
# recording of this script (asciinema rec) serves as the documentation.
#
# Usage: hack/e2e-factory-upgrade.sh <work-dir>
# Run from the repository root after building ./image-builder.
# Environment: VERSION (HeimdallOS version to upgrade to), REGISTRY (the
# plain HTTP registry for installer images, host:port), TALOS_VERSION (the
# Talos Linux version to start from), SIGNING (as in hack/e2e.sh).

set -euo pipefail

WORK="$(realpath "${1:?usage: $0 <work-dir>}")"
VERSION="${VERSION:?set VERSION, for example v1.15.0-dev.8}"
REGISTRY="${REGISTRY:?set REGISTRY, for example 127.0.0.1:5015}"
TALOS_VERSION="${TALOS_VERSION:-v1.14.8}"
SIGNING="${SIGNING:-none}"
BOOT_TIMEOUT="${BOOT_TIMEOUT:-900}"
FACTORY="https://factory.talos.dev"
PORT=18100
SERVICE="http://127.0.0.1:${PORT}"
# QEMU's user network reaches the runner's loopback interface at 10.0.2.2,
# so the node pulls installers from image-builder there.
NODE_SERVICE="10.0.2.2:${PORT}"

DIR="${WORK}/factory-upgrade"
mkdir -p "${DIR}/bin" "${DIR}/store" "${DIR}/work"
cp image-builder "${DIR}/bin/"
export PATH="${DIR}/bin:${PATH}" TALOSCONFIG="${DIR}/talosconfig"
cd "${DIR}"

PIDS=()
trap 'kill "${PIDS[@]}" 2>/dev/null || true' EXIT

step() { printf '\n# %s\n' "$*"; }
# show prints a command with a prompt and runs it. The prompt goes to
# standard error, so that the output of the command can be captured.
show() { printf '$ %s\n' "$*" >&2; "$@"; }

# wait_for <seconds> <description> <command...> retries a command until it
# succeeds.
wait_for() {
  local timeout="$1" what="$2"
  shift 2
  local deadline=$((SECONDS + timeout))
  until "$@" > wait.log 2>&1; do
    if (( SECONDS > deadline )); then
      tail -60 console.log || true
      echo "${what} did not happen within ${timeout} seconds; the last attempt said:" >&2
      cat wait.log >&2
      return 1
    fi
    sleep 5
  done
}

image-builder serve \
  --builder=docker \
  --listen="127.0.0.1:${PORT}" \
  --internal-listen="127.0.0.1:$((PORT + 1))" \
  --store-dir="${DIR}/store" \
  --work-dir="${DIR}/work" \
  --installer-repository="${REGISTRY}/factory-upgrade/installer" \
  --insecure-registry \
  --max-concurrent-builds=3 \
  --signing="${SIGNING}" \
  > image-builder.log 2>&1 &
PIDS+=($!)
wait_for 30 "image-builder start" curl -fsS "${SERVICE}/healthz"

cat > schematic.yaml <<'EOF'
customization:
  extraKernelArgs:
    - console=ttyS0
  systemExtensions:
    officialExtensions:
      - siderolabs/iscsi-tools
EOF

step "The schematic of the node: one extension and a serial console"
show cat schematic.yaml

step "Sidero's Image Factory and image-builder return the same schematic ID"
sidero="$(show curl -fsS -X POST --data-binary @schematic.yaml "${FACTORY}/schematics")"
echo "${sidero}"
ours="$(show curl -fsS -X POST --data-binary @schematic.yaml "${SERVICE}/schematics")"
echo "${ours}"
id="$(jq -r .id <<< "${ours}")"
[[ "${id}" == "$(jq -r .id <<< "${sidero}")" ]]

step "The recipe that the schematic translates to"
show curl -fsS "${SERVICE}/schematics/${id}/recipe"
show image-builder factory migrate "${id}" --version "${VERSION}" --image-builder "${NODE_SERVICE}"

step "Image Factory paths build HeimdallOS images"
show curl -fsS --retry 2 --retry-all-errors -o metal-amd64.iso "${SERVICE}/image/${id}/${VERSION}/metal-amd64.iso"
show ls -l metal-amd64.iso
recipe_id="$(jq -r .recipeID <<< "${ours}")"
show curl -fsS -o by-recipe.iso "${SERVICE}/image/${recipe_id}/${VERSION}/iso"
show sha256sum metal-amd64.iso by-recipe.iso
[[ "$(sha256sum < metal-amd64.iso)" == "$(sha256sum < by-recipe.iso)" ]]
show curl -fsS "${SERVICE}/pxe/${id}/${VERSION}/metal-amd64"
show curl -sS "${SERVICE}/image/${id}/${VERSION}/aws-amd64.iso"
echo

# A Talos Linux node, installed from Sidero's Image Factory with the same
# schematic, with Sidero's talosctl.
base="https://github.com/siderolabs/talos/releases/download/${TALOS_VERSION}"
curl -fsSL -o bin/talosctl "${base}/talosctl-linux-amd64"
curl -fsSL -o sha256sum.txt "${base}/sha256sum.txt"
[[ "$(sha256sum < bin/talosctl | cut -d' ' -f1)" == "$(awk '$2 == "talosctl-linux-amd64" {print $1}' sha256sum.txt)" ]]
chmod +x bin/talosctl
curl -fsSL -o talos.iso "${FACTORY}/image/${id}/${TALOS_VERSION}/metal-amd64.iso"

cat > patch.yaml <<EOF
machine:
  certSANs: [127.0.0.1]
  registries:
    mirrors:
      ${NODE_SERVICE}:
        endpoints: [http://${NODE_SERVICE}]
EOF
# A single control plane node that is never bootstrapped is enough: it
# issues its own API certificate, which a worker would need a control plane
# for, and without Kubernetes there is nothing to drain.
# Talos Linux 1.14 writes the install settings as a separate document, so
# they are passed as flags rather than in the patch.
talosctl gen config factory-upgrade https://10.0.2.15:6443 \
  --install-disk /dev/vda --install-image "factory.talos.dev/installer/${id}:${TALOS_VERSION}" \
  --output-types controlplane,talosconfig --output . --config-patch @patch.yaml --force > gen-config.log 2>&1
talosctl config endpoint 127.0.0.1
talosctl config node 127.0.0.1

qemu-img create -f qcow2 disk.qcow2 10G > /dev/null
# The disk comes first in the boot order: while it is empty, SeaBIOS falls
# through to the ISO, and after the installation the node boots from disk.
qemu-system-x86_64 \
  -enable-kvm -cpu host -m 3072 -smp 2 \
  -drive "file=disk.qcow2,if=virtio,format=qcow2" \
  -cdrom talos.iso -boot order=cd \
  -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:50000-:50000" -device virtio-net-pci,netdev=net0 \
  -display none -serial file:console.log &
PIDS+=($!)
wait_for 300 "maintenance mode" talosctl apply-config --insecure --nodes 127.0.0.1 --file controlplane.yaml
wait_for "${BOOT_TIMEOUT}" "the installed node to answer" talosctl version

step "A Talos Linux ${TALOS_VERSION} node, installed from factory.talos.dev with this schematic"
show talosctl version
show talosctl get extensions

step "Upgrade the node to HeimdallOS: only the host of the installer changes"
show talosctl upgrade --image "${NODE_SERVICE}/installer/${id}:${VERSION}" --drain=false --timeout 15m

step "The node runs HeimdallOS ${VERSION} with the same extension"
wait_for "${BOOT_TIMEOUT}" "the upgraded node to answer" talosctl version
show talosctl version | tee version.txt
grep -q "Tag:.*${VERSION}" <(sed -n '/^Server:/,$p' version.txt)
show talosctl get extensions | tee extensions.txt
grep -q iscsi-tools extensions.txt

echo
echo "A Talos Linux ${TALOS_VERSION} node moved to HeimdallOS ${VERSION} with ${NODE_SERVICE}/installer/${id}:${VERSION}."
