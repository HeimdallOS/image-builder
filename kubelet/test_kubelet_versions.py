# SPDX-License-Identifier: Apache-2.0
# Copyright The HeimdallOS Authors.

import unittest

from kubelet_versions import missing_versions, parse_constants, wanted_versions


class WantedVersionsTest(unittest.TestCase):
    TAGS = [
        "v1.32.9", "v1.33.0", "v1.33.1", "v1.34.0-rc.0", "v1.34.0",
        "v1.35.0-alpha.1", "v1.35.0-rc.1", "v2.0.0",
    ]

    def test_keeps_released_patches_of_supported_minors(self):
        self.assertEqual(
            wanted_versions(self.TAGS, "v1.35.0-rc.1", 3),
            ["v1.33.0", "v1.33.1", "v1.34.0", "v1.35.0-rc.1"],
        )

    def test_adds_the_default_version_even_when_upstream_lacks_the_tag(self):
        self.assertIn("v1.36.0", wanted_versions(self.TAGS, "v1.36.0", 1))

    def test_rejects_a_default_that_is_not_a_tag(self):
        with self.assertRaises(ValueError):
            wanted_versions(self.TAGS, "latest", 3)


class MissingVersionsTest(unittest.TestCase):
    def test_a_version_needs_both_variants(self):
        present = {"v1.33.0", "v1.33.0-fat", "v1.33.1"}
        self.assertEqual(missing_versions(["v1.33.0", "v1.33.1"], present, 10), ["v1.33.1"])

    def test_limit_keeps_the_newest(self):
        self.assertEqual(missing_versions(["v1.33.0", "v1.33.1", "v1.34.0"], set(), 2), ["v1.34.0", "v1.33.1"])


class ParseConstantsTest(unittest.TestCase):
    def test_reads_both_values(self):
        text = 'DefaultKubernetesVersion = "1.38.0-rc.1"\n\tSupportedKubernetesVersions = 6\n'
        self.assertEqual(parse_constants(text), ("v1.38.0-rc.1", 6))


if __name__ == "__main__":
    unittest.main()
