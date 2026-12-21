<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright The HeimdallOS Authors. -->

# Kubelet image recipe

This recipe packages the signed Kubernetes kubelet binaries for amd64 and arm64.
It is being extracted from HeimdallOS/heimdall so OS rebases do not carry an image
publisher's implementation. The existing publisher remains authoritative until
its replacement has passed a live build and publication check.

The Dockerfile, `iscsiadm` shim and version selector retain their existing
behavior. The selector reads the default Kubernetes version and supported minor
count from an explicit Heimdall source revision; it does not maintain a second
version policy here.

The reusable workflow accepts `source_ref`, `heimdall_ref`, `versions` and
`publish`. The Heimdall caller pins both source revisions and retains its existing
GHCR package permissions. Pull requests and direct manual validation do not
publish. Builds cover slim and fat images for both architectures; publication
keeps the version, version-fat and version-slim tags and keyless signatures.

Run selector tests with `python3 -m unittest discover -v kubelet`. Run a local
selection with `python3 kubelet/kubelet_versions.py --constants
/path/to/heimdall/pkg/machinery/constants/constants.go --all --limit 1`.

Live-run evidence and the final caller pin must be recorded before switching the
publisher. No successful publication from this workflow is claimed yet.
