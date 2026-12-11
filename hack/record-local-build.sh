#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright The HeimdallOS Authors.
#
# Records hack/demo-local-build.sh with asciinema into <out-dir>/local-build.cast.
#
# Usage: hack/record-local-build.sh <out-dir>

set -euo pipefail

OUT="$(realpath "${1:?usage: $0 <out-dir>}")"
WORK="$(mktemp -d)"
# The imager runs as root, so the files it writes need sudo to remove.
trap 'sudo rm -rf "${WORK}"' EXIT

mkdir -p "${OUT}"
asciinema rec --overwrite --cols 120 --rows 32 \
  --command "$(realpath hack/demo-local-build.sh) ${WORK}" \
  "${OUT}/local-build.cast"
