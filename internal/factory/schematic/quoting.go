// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package schematic

import (
	"slices"

	"go.yaml.in/yaml/v4"
)

// yaml11Booleans are the strings that YAML 1.1 reads as booleans but YAML
// 1.2 does not.
var yaml11Booleans = []string{
	"y", "Y", "yes", "Yes", "YES", "on", "On", "ON",
	"n", "N", "no", "No", "NO", "off", "Off", "OFF",
}

// quoteYAML11Booleans puts single quotes around every string that YAML 1.1
// would read as a boolean.
//
// The YAML library quotes such strings so that older parsers keep them
// strings. The release that the public Image Factory runs (v1.8.0, with
// go.yaml.in/yaml/v4 v4.0.0-rc.6) uses single quotes, and v4.0.0, which
// image-builder uses, double quotes. The quotes are part of the hashed
// bytes, so without this a schematic such as extraKernelArgs: ["yes"]
// would get an ID that differs from the one factory.talos.dev returns.
func quoteYAML11Booleans(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!str" && slices.Contains(yaml11Booleans, n.Value) {
		n.Style = yaml.SingleQuotedStyle
	}

	for _, child := range n.Content {
		quoteYAML11Booleans(child)
	}
}
