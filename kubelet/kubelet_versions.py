#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
# Copyright The HeimdallOS Authors.
"""Lists the kubelet versions that ghcr.io/heimdallos/kubelet still lacks.

HeimdallOS supports the Kubernetes minor of its default version and the
minors before it, as many as SupportedKubernetesVersions in
pkg/machinery/constants/constants.go says. The image has to exist for every
released patch of those minors, because `talosctl upgrade-k8s` may move a
cluster to any of them, and for the default version itself, which may be a
release candidate.

The script prints a JSON list of versions to standard output, newest first
(so a capped run builds the default version before older patches), at most
--limit of them. A version counts as present only when both its
variants (vX.Y.Z and vX.Y.Z-fat) are in the registry.
"""

from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
import urllib.error
import urllib.request

UPSTREAM = "https://github.com/kubernetes/kubernetes"
TAG_RE = re.compile(r"^v(\d+)\.(\d+)\.(\d+)(-(alpha|beta|rc)\.\d+)?$")


def parse_constants(text: str) -> tuple[str, int]:
    """Returns the default Kubernetes version and the number of supported minors."""
    default = re.search(r'DefaultKubernetesVersion = "([^"]+)"', text)
    supported = re.search(r"SupportedKubernetesVersions = (\d+)", text)

    if default is None or supported is None:
        raise ValueError("constants.go lacks DefaultKubernetesVersion or SupportedKubernetesVersions")

    return "v" + default.group(1), int(supported.group(1))


def wanted_versions(tags: list[str], default: str, supported: int) -> list[str]:
    """Selects the released patches of the supported minors, plus the default version."""
    match = TAG_RE.match(default)
    if match is None:
        raise ValueError(f"default Kubernetes version {default!r} is not a release tag")

    major, newest_minor = int(match.group(1)), int(match.group(2))
    oldest_minor = newest_minor - supported + 1

    wanted = {default}

    for tag in tags:
        m = TAG_RE.match(tag)
        if m is None or m.group(4) is not None or int(m.group(1)) != major:
            continue
        if oldest_minor <= int(m.group(2)) <= newest_minor:
            wanted.add(tag)

    return sorted(wanted, key=version_key)


def version_key(tag: str) -> tuple:
    m = TAG_RE.match(tag)
    assert m is not None
    # A release sorts after its pre-releases.
    pre = (0, m.group(4)) if m.group(4) else (1, "")
    return int(m.group(1)), int(m.group(2)), int(m.group(3)), pre


def missing_versions(wanted: list[str], present: set[str], limit: int) -> list[str]:
    """Returns the wanted versions without both variants in the registry, newest first."""
    missing = [v for v in reversed(wanted) if v not in present or f"{v}-fat" not in present]
    return missing[:limit]


def upstream_tags() -> list[str]:
    out = subprocess.run(
        ["git", "ls-remote", "--tags", "--refs", UPSTREAM, "refs/tags/v1.*"],
        check=True, capture_output=True, text=True, timeout=120,
    ).stdout

    return [line.split("refs/tags/", 1)[1] for line in out.splitlines() if "refs/tags/" in line]


def registry_tags(repository: str) -> set[str]:
    """Reads the tags of a public ghcr.io repository; an absent repository has none."""
    request = urllib.request.Request(f"https://ghcr.io/token?scope=repository:{repository}:pull")

    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            token = json.load(resp)["token"]

        request = urllib.request.Request(
            f"https://ghcr.io/v2/{repository}/tags/list?n=10000",
            headers={"Authorization": f"Bearer {token}"},
        )

        with urllib.request.urlopen(request, timeout=60) as resp:
            return set(json.load(resp).get("tags") or [])
    except urllib.error.HTTPError as err:
        # ghcr.io refuses anonymous access to a repository that does not exist yet.
        if err.code in (401, 403, 404):
            return set()
        raise


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--constants", default="pkg/machinery/constants/constants.go")
    parser.add_argument("--repository", default="heimdallos/kubelet")
    parser.add_argument("--limit", type=int, default=20)
    parser.add_argument("--all", action="store_true", help="list every wanted version, built or not")
    args = parser.parse_args()

    with open(args.constants, encoding="utf-8") as f:
        default, supported = parse_constants(f.read())

    wanted = wanted_versions(upstream_tags(), default, supported)
    present = set() if args.all else registry_tags(args.repository)
    missing = missing_versions(wanted, present, args.limit)

    print(f"{len(wanted)} versions wanted, {len(missing)} selected for this run", file=sys.stderr)
    print(json.dumps(missing))

    return 0


if __name__ == "__main__":
    sys.exit(main())
