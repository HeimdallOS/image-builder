#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright The HeimdallOS Authors.
#
# The terminal session of the documentation page "Build custom images from
# a recipe": it writes a recipe, prints its ID and builds an ISO locally
# with the imager of one HeimdallOS version. hack/record-local-build.sh
# records it with asciinema.
#
# Usage: hack/demo-local-build.sh <work-dir>
# Environment: VERSION (the HeimdallOS version of the imager).

set -euo pipefail

VERSION="${VERSION:?set VERSION, for example v1.15.0-dev.9}"
cd "${1:?usage: $0 <work-dir>}"

# run prints a command as a user would type it, then runs it.
run() {
  printf '$ %s\n' "$*"
  eval "$@"
  echo
}

run "cat > recipe.yaml <<'YAML'
extensions:
  - iscsi-tools
kernelArgs:
  - console=ttyS0
YAML"
run cat recipe.yaml
run docker run --rm -v \"\$PWD:/out\" ghcr.io/heimdallos/imager:${VERSION} recipe id /out/recipe.yaml
run docker run --rm -v \"\$PWD:/out\" ghcr.io/heimdallos/imager:${VERSION} --recipe /out/recipe.yaml iso
run ls -lh
run sha256sum ./*.iso
