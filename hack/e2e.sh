#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright The HeimdallOS Authors.
#
# End-to-end test of image-builder with the real imager of a HeimdallOS
# version. It starts two service instances with the docker builder, posts a
# recipe with one extension and the Image Factory schematic that means the
# same, builds the ISO through the Image Factory path on one instance and
# through the recipe path on the other and compares the hashes (the builds
# must be reproducible and the paths equivalent), verifies the signature,
# pulls the installer through the OCI endpoint, and boots the ISO in QEMU
# until the console shows that the extension was enabled.
#
# Usage: hack/e2e.sh <work-dir>
# Environment: VERSION (HeimdallOS version), SIGNING (keyless or none),
# REGISTRY (a plain HTTP registry for installer images, host:port).

set -euo pipefail

WORK="${1:?usage: $0 <work-dir>}"
VERSION="${VERSION:?set VERSION, for example v1.15.0-dev.8}"
SIGNING="${SIGNING:-none}"
REGISTRY="${REGISTRY:?set REGISTRY, for example 127.0.0.1:5015}"
BOOT_TIMEOUT="${BOOT_TIMEOUT:-600}"

mkdir -p "${WORK}"
PIDS=()
trap 'kill "${PIDS[@]}" 2>/dev/null || true' EXIT

step() { echo "::group::$*"; }
done_step() { echo "::endgroup::"; }

# start_service <name> <port> starts an instance with its own store and its
# own installer repository, so the second instance builds everything again.
start_service() {
  local name="$1" port="$2"
  mkdir -p "${WORK}/${name}/store" "${WORK}/${name}/work"
  ./image-builder serve \
    --builder=docker \
    --listen="127.0.0.1:${port}" \
    --internal-listen="127.0.0.1:$((port + 1))" \
    --store-dir="${WORK}/${name}/store" \
    --work-dir="${WORK}/${name}/work" \
    --installer-repository="${REGISTRY}/${name}/installer" \
    --insecure-registry \
    --signing="${SIGNING}" \
    > "${WORK}/${name}.log" 2>&1 &
  PIDS+=($!)

  for _ in $(seq 1 30); do
    curl -fsS "http://127.0.0.1:${port}/healthz" && return 0
    sleep 1
  done

  cat "${WORK}/${name}.log"
  echo "service ${name} did not become healthy" >&2
  return 1
}

cat > "${WORK}/recipe.yaml" <<'EOF'
# One extension, and a serial console so the test can read the boot log.
extensions:
  - iscsi-tools
kernelArgs:
  - console=ttyS0
EOF

step "start two service instances"
start_service first 18080
start_service second 18090
done_step

step "post the recipe and compare the ID with the local computation"
id="$(curl -fsS -X POST --data-binary @"${WORK}/recipe.yaml" http://127.0.0.1:18080/recipes | jq -r .id)"
local_id="$(./image-builder recipe id "${WORK}/recipe.yaml")"
echo "service: ${id}"
echo "local:   ${local_id}"
[[ "${id}" == "${local_id}" ]]
curl -fsS -X POST --data-binary @"${WORK}/recipe.yaml" http://127.0.0.1:18090/recipes > /dev/null
done_step

cat > "${WORK}/schematic.yaml" <<'EOF'
customization:
  extraKernelArgs:
    - console=ttyS0
  systemExtensions:
    officialExtensions:
      - siderolabs/iscsi-tools
EOF
# The ID that factory.talos.dev returned for this schematic on 2026-12-14.
FACTORY_ID=63f3cb71c3db133397dd558a2618e69a59bee9d311046f406386aeeed33e6f32

step "post the Image Factory schematic and check both IDs"
schematic="$(curl -fsS -X POST --data-binary @"${WORK}/schematic.yaml" http://127.0.0.1:18080/schematics)"
echo "${schematic}" | jq .
schematic_id="$(echo "${schematic}" | jq -r .id)"
[[ "${schematic_id}" == "${FACTORY_ID}" ]]
[[ "$(./image-builder factory id "${WORK}/schematic.yaml")" == "${FACTORY_ID}" ]]
[[ "$(echo "${schematic}" | jq -r .recipeID)" == "${id}" ]]
curl -fsS "http://127.0.0.1:18080/schematics/${schematic_id}/recipe" | jq .
done_step

step "build the ISO through the Image Factory path and the recipe path and compare the hashes"
curl -fsS -o "${WORK}/first.iso" "http://127.0.0.1:18080/image/${schematic_id}/${VERSION}/metal-amd64.iso"
curl -fsS -o "${WORK}/second.iso" "http://127.0.0.1:18090/image/${id}/${VERSION}/iso"
sha256sum "${WORK}/first.iso" "${WORK}/second.iso"
[[ "$(sha256sum < "${WORK}/first.iso")" == "$(sha256sum < "${WORK}/second.iso")" ]]
find "${WORK}/first/store" -name build.json -exec cat {} \;
done_step

if [[ "${SIGNING}" == "keyless" ]]; then
  step "verify the signature of the ISO"
  curl -fsS -o "${WORK}/first.iso.bundle" "http://127.0.0.1:18080/image/${id}/${VERSION}/iso.bundle"
  cosign verify-blob \
    --bundle "${WORK}/first.iso.bundle" \
    --certificate-identity-regexp "^https://github.com/HeimdallOS/image-builder/" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com \
    "${WORK}/first.iso"
  done_step
fi

step "pull the installer through the OCI endpoint"
installer="127.0.0.1:18080/installer/${id}:${VERSION}"
crane manifest --insecure "${installer}" | jq .
crane pull --insecure --platform linux/amd64 "${installer}" "${WORK}/installer.tar"
crane config --insecure --platform linux/amd64 "${installer}" | jq -r '.config.Labels["alpha.talos.dev/version"] // empty'

if [[ "${SIGNING}" == "keyless" ]]; then
  cosign verify \
    --allow-insecure-registry \
    --certificate-identity-regexp "^https://github.com/HeimdallOS/image-builder/" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com \
    "${installer}" > /dev/null
  echo "installer signature verified through the OCI endpoint"
fi
done_step

step "check the network boot script and its kernel"
curl -fsS -o "${WORK}/boot.ipxe" "http://127.0.0.1:18080/pxe/${id}/${VERSION}"
cat "${WORK}/boot.ipxe"
# The command line must be plain text with the kernel argument of the recipe.
grep -q "^kernel .* talos.platform=metal .*console=ttyS0" "${WORK}/boot.ipxe"
curl -fsS -o "${WORK}/kernel" "http://127.0.0.1:18080/image/${id}/${VERSION}/kernel"
# A bootable x86 kernel has the "HdrS" signature at offset 0x202.
[[ "$(dd if="${WORK}/kernel" bs=1 skip=514 count=4 2>/dev/null)" == "HdrS" ]]
echo "the kernel is an uncompressed bzImage"
done_step

step "boot the ISO in QEMU"
# SeaBIOS rather than OVMF: OVMF often hangs under nested virtualization
# on the runners.
qemu-system-x86_64 \
  -enable-kvm -cpu host -m 2048 -smp 2 \
  -cdrom "${WORK}/first.iso" -boot d \
  -display none -serial "file:${WORK}/console.log" \
  -no-reboot &
PIDS+=($!)

deadline=$((SECONDS + BOOT_TIMEOUT))
until grep -q "enabling system extension iscsi-tools" "${WORK}/console.log" 2>/dev/null; do
  if (( SECONDS > deadline )); then
    tail -100 "${WORK}/console.log" || true
    echo "the console did not show the extension within ${BOOT_TIMEOUT} seconds" >&2
    exit 1
  fi
  sleep 5
done

grep -m1 "enabling system extension iscsi-tools" "${WORK}/console.log"
grep -m1 "Kernel command line" "${WORK}/console.log" || true
done_step

echo "end-to-end test passed for recipe ${id} and HeimdallOS ${VERSION}"
