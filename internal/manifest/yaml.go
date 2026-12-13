// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
	"go.yaml.in/yaml/v4/plugin/aliasdata"
	"go.yaml.in/yaml/v4/plugin/loaderlimits"
)

const (
	maxYAMLScalar     = 64 << 10
	maxYAMLSeparators = 64 << 10
)

// ParseYAML reads one YAML manifest. The format must be selected explicitly:
// a malformed JSON document must not be retried as a more permissive language.
func ParseYAML(data []byte) (*Document, error) {
	if len(data) > MaxBytes {
		return nil, invalid("manifest", "larger than 1024 KiB")
	}
	if !utf8.Valid(data) {
		return nil, invalid("manifest", "invalid Unicode")
	}
	input := bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if err := checkYAMLInput(input); err != nil {
		return nil, err
	}

	// Reject aliases during composition, not just after unmarshalling. No
	// file, environment, merge-key, or user-controlled plugins are enabled.
	aliases, err := aliasdata.New(aliasdata.WithDisable(true))
	if err != nil {
		return nil, invalid("manifest", "cannot configure YAML parser")
	}
	limits := loaderlimits.New(loaderlimits.DepthValue(maxDepth), loaderlimits.AliasValue(0))
	loader, err := yaml.NewLoader(bytes.NewReader(input), yaml.WithPlugin(aliases, limits))
	if err != nil {
		return nil, invalid("manifest", "cannot configure YAML parser")
	}
	// A Node destination avoids construction of arbitrary tag values and
	// automatic key coercion, even for a forbidden second document. Never
	// propagate parser errors: they may quote an entire line of input.
	var root, extra yaml.Node
	if loader.Load(&root) != nil || root.Kind != yaml.DocumentNode || len(root.Content) != 1 ||
		loader.Load(&extra) != io.EOF {
		return nil, invalid("manifest", "expected a single valid YAML document")
	}
	raw, err := yamlValue(root.Content[0], 0)
	if err != nil {
		return nil, err
	}
	return validate(raw)
}

// Bound the cost of dense inputs before building the node tree. Count all
// commas and physical line endings, even in comments and quoted values. A
// directive cannot set a large tag prefix before the tag checks below.
func checkYAMLInput(data []byte) error {
	separators := 0
	start := true
	var previous rune
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		data = data[size:]
		if start && r == '%' {
			return invalid("manifest", "YAML directives are not supported")
		}
		switch r {
		case 0, '\ufeff', '\u0085', '\u2028', '\u2029':
			return invalid("manifest", "unsupported YAML character")
		case '\r', ',':
			separators++
		case '\n':
			if previous != '\r' {
				separators++
			}
		}
		if separators > maxYAMLSeparators {
			return invalid("manifest", "too many YAML separators")
		}
		previous, start = r, r == '\r' || r == '\n'
	}
	return nil
}

func yamlValue(n *yaml.Node, depth int) (any, error) {
	if depth > maxDepth {
		return nil, invalid("manifest", "nested too deeply")
	}
	if n.Anchor != "" || n.Alias != nil || n.Style&yaml.TaggedStyle != 0 || n.Tag == "!" {
		return nil, invalid("manifest", "YAML anchors, aliases and explicit tags are not supported")
	}
	switch n.Kind {
	case yaml.MappingNode:
		if n.Tag != "!!map" || len(n.Content)%2 != 0 {
			return nil, invalid("manifest", "invalid YAML mapping")
		}
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Kind != yaml.ScalarNode {
				return nil, invalid("manifest", "expected YAML string keys")
			}
			k, err := yamlValue(key, depth+1)
			if err != nil {
				return nil, err
			}
			name, ok := k.(string)
			if !ok || name == "<<" {
				return nil, invalid("manifest", "expected YAML string keys without merges")
			}
			if _, seen := m[name]; seen {
				return nil, invalid("manifest", "duplicate field")
			}
			value, err := yamlValue(n.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			m[name] = value
		}
		return m, nil
	case yaml.SequenceNode:
		if n.Tag != "!!seq" {
			return nil, invalid("manifest", "invalid YAML sequence")
		}
		list := make([]any, len(n.Content))
		for i, item := range n.Content {
			value, err := yamlValue(item, depth+1)
			if err != nil {
				return nil, err
			}
			list[i] = value
		}
		return list, nil
	case yaml.ScalarNode:
		return yamlScalar(n)
	default:
		return nil, invalid("manifest", "unsupported YAML node")
	}
}

// Numeric spellings with different meanings across YAML 1.1, YAML 1.2
// and JSON must be quoted as strings or rewritten as decimal numbers.
var (
	yamlDecimal  = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	yamlFraction = regexp.MustCompile(`^-?(0|[1-9][0-9]*)\.[0-9]+([eE][+-][0-9]+)?$`)
	yamlBase60   = regexp.MustCompile(`^[-+]?[0-9][0-9_]*(:[0-5]?[0-9])+(\.[0-9_]*)?$`)
)

func yamlScalar(n *yaml.Node) (any, error) {
	v := n.Value
	if len(v) > maxYAMLScalar {
		return nil, invalid("manifest", "YAML scalar exceeds 64 KiB")
	}
	switch n.Tag {
	case "!!str":
		// The reference parser's SafeLoader recognizes these unquoted
		// YAML 1.1 words. Quoted "on" and "no" remain literal strings.
		if n.Style == 0 {
			switch v {
			case "yes", "Yes", "YES", "on", "On", "ON":
				return true, nil
			case "no", "No", "NO", "off", "Off", "OFF":
				return false, nil
			}
			if yamlBase60.MatchString(v) {
				return nil, invalid("manifest", "quote ambiguous YAML scalars")
			}
		}
		return v, nil
	case "!!null":
		return nil, nil
	case "!!bool":
		return v == "true" || v == "True" || v == "TRUE", nil
	case "!!int", "!!float":
		if yamlDecimal.MatchString(v) {
			return json.Number(v), nil
		}
		if yamlFraction.MatchString(v) {
			if _, err := strconv.ParseFloat(v, 64); err == nil {
				return json.Number(v), nil
			}
		}
	}
	return nil, invalid("manifest", "unsupported YAML scalar; use a quoted string or decimal number")
}
