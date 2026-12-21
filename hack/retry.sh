#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright The HeimdallOS Authors.
#
# Runs a command up to five times, waiting longer after each failure, and
# exits with the status of the last attempt.
#
# The release workflow signs through the public Sigstore instance, whose
# transparency log sometimes answers "500 unexpected result from transparency
# log" to a valid request; the same request succeeds a minute later.
#
# Usage: hack/retry.sh <command> [args...]

set -uo pipefail

attempts=5

for ((attempt = 1; ; attempt++)); do
  "$@" && exit 0
  status=$?

  if ((attempt == attempts)); then
    echo "retry: $1 failed ${attempts} times; giving up" >&2
    exit "${status}"
  fi

  echo "retry: $1 failed with status ${status} (attempt ${attempt} of ${attempts}); trying again in $((attempt * 15)) seconds" >&2
  sleep $((attempt * 15))
done
