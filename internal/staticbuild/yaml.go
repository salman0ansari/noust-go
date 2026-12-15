// SPDX-License-Identifier: AGPL-3.0-or-later

package staticbuild

import (
	"bytes"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
	"go.yaml.in/yaml/v4/plugin/aliasdata"
	"go.yaml.in/yaml/v4/plugin/loaderlimits"
)

var decimal = regexp.MustCompile(`^[+-]?(?:[1-9][0-9]*|0)$`)

// Resolve respects whole-block precedence. A present empty operator document
// overrides the repository. The excluded document is never parsed.
func Resolve(repo, operator []byte) (Config, error) {
	if operator != nil {
		return parseBuild(operator, Operator)
	}
	if repo != nil {
		return parseBuild(repo, Repo)
	}
	return Config{Source: None}, nil
}

func parseBuild(raw []byte, source string) (Config, error) {
	field := "noust.yaml"
	if source == Operator {
		field = "build"
	}
	n, err := yamlRoot(raw, field)
	if err != nil {
		return Config{}, err
	}
	doc, err := mapping(n, field)
	if err != nil {
		return Config{}, err
	}
	for _, k := range orderedKeys(n) {
		if k != "build" {
			// This subset deliberately accepts build-only project
			// documents, not unapplied hooks, processes, backups or env.
			return Config{}, unknown("document", k)
		}
	}
	m, err := mapping(doc["build"], "build")
	if err != nil {
		return Config{}, err
	}
	for _, k := range orderedKeys(doc["build"]) {
		switch k {
		case "base_directory", "install", "build", "start", "publish_directory", "runtime", "cache", "timeout":
		default:
			return Config{}, unknown("build", k)
		}
	}
	c := Config{Source: source}
	if c.Base, err = dirValue(m["base_directory"], "build.base_directory"); err != nil {
		return Config{}, err
	}
	for _, k := range []struct {
		name string
		out  *[]string
	}{{"install", &c.Install}, {"build", &c.Build}, {"start", &c.Start}} {
		if *k.out, err = argv(m[k.name], "build."+k.name); err != nil {
			return Config{}, err
		}
	}
	if c.Publish, err = dirValue(m["publish_directory"], "build.publish_directory"); err != nil {
		return Config{}, err
	}
	if n := m["runtime"]; !isNull(n) {
		r, ok := text(n)
		if !ok {
			return Config{}, invalid("build.runtime")
		}
		if c.Runtime, err = runtimePin(r); err != nil {
			return Config{}, err
		}
	}
	if n := m["cache"]; !isNull(n) {
		flag, ok := boolValue(n)
		if !ok {
			return Config{}, invalid("build.cache")
		}
		c.Cache = &flag
	}
	if n := m["timeout"]; !isNull(n) {
		if n.Kind != yaml.ScalarNode || n.Tag != "!!int" || !decimal.MatchString(n.Value) {
			return Config{}, invalid("build.timeout")
		}
		what, err := strconv.Atoi(n.Value)
		if err != nil || what < 60 || what > 86400 {
			return Config{}, invalid("build.timeout")
		}
		c.Timeout = &what
	}
	if source == Repo && len(c.Declared()) == 0 {
		c.Source = None
	}
	return c, nil
}

func yamlRoot(raw []byte, field string) (*yaml.Node, error) {
	if len(raw) > MaxDocument || !utf8.Valid(raw) || bytes.ContainsRune(raw, 0) {
		return nil, invalid(field)
	}
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if bytes.HasPrefix(bytes.TrimSpace(line), []byte("%")) {
			return nil, invalid(field)
		}
	}
	aliases, err := aliasdata.New(aliasdata.WithDisable(true))
	if err != nil {
		return nil, invalid(field)
	}
	l, err := yaml.NewLoader(bytes.NewReader(raw),
		yaml.WithPlugin(aliases, loaderlimits.New(loaderlimits.DepthValue(12), loaderlimits.AliasValue(0))))
	if err != nil {
		return nil, invalid(field)
	}
	var node, extra yaml.Node
	err = l.Load(&node)
	if err == io.EOF {
		return nil, nil
	}
	if err != nil || node.Kind != yaml.DocumentNode || len(node.Content) != 1 || l.Load(&extra) != io.EOF {
		return nil, invalid(field)
	}
	left := 512
	if !plainNode(node.Content[0], &left) {
		return nil, invalid(field)
	}
	return node.Content[0], nil
}

func orderedKeys(n *yaml.Node) []string {
	if isNull(n) {
		return nil
	}
	out := make([]string, 0, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		out = append(out, n.Content[i].Value)
	}
	return out
}

func plainNode(n *yaml.Node, left *int) bool {
	*left = *left - 1
	if *left < 0 || n.Anchor != "" || n.Style&yaml.TaggedStyle != 0 || n.Kind == yaml.AliasNode || n.Alias != nil {
		return false
	}
	for _, child := range n.Content {
		if !plainNode(child, left) {
			return false
		}
	}
	return true
}

func isNull(n *yaml.Node) bool { return n == nil || n.Kind == yaml.ScalarNode && n.Tag == "!!null" }

func mapping(n *yaml.Node, field string) (map[string]*yaml.Node, error) {
	m := make(map[string]*yaml.Node)
	if isNull(n) {
		return m, nil
	}
	if n.Kind != yaml.MappingNode || n.Tag != "!!map" || len(n.Content)%2 != 0 {
		return nil, invalid(field)
	}
	for i := 0; i < len(n.Content); i += 2 {
		k, ok := text(n.Content[i])
		if !ok || k == "<<" || m[k] != nil {
			return nil, invalid(field)
		}
		m[k] = n.Content[i+1]
	}
	return m, nil
}

func boolValue(n *yaml.Node) (bool, bool) {
	if n.Kind != yaml.ScalarNode || n.Style != 0 {
		return false, false
	}
	// SafeLoader treats these case-sensitive spellings as YAML 1.1 bools.
	switch n.Value {
	case "true", "True", "TRUE", "yes", "Yes", "YES", "on", "On", "ON":
		return true, true
	case "false", "False", "FALSE", "no", "No", "NO", "off", "Off", "OFF":
		return false, true
	}
	return false, false
}

func text(n *yaml.Node) (string, bool) {
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", false
	}
	if _, ok := boolValue(n); ok {
		return "", false
	}
	return n.Value, true
}

func dirValue(n *yaml.Node, field string) (string, error) {
	if isNull(n) {
		return "", nil
	}
	v, ok := text(n)
	if !ok {
		return "", invalid(field)
	}
	return directory(v, field)
}

func argv(n *yaml.Node, field string) ([]string, error) {
	if isNull(n) {
		return nil, nil
	}
	var words []string
	if n.Kind == yaml.SequenceNode && n.Tag == "!!seq" {
		for _, v := range n.Content {
			s, ok := text(v)
			if !ok {
				return nil, invalid(field)
			}
			words = append(words, s)
		}
	} else if s, ok := text(n); ok {
		words, ok = splitPOSIX(s)
		if !ok {
			return nil, invalid(field)
		}
	}
	if len(words) == 0 || len(words) > 128 || words[0] == "" {
		return nil, invalid(field)
	}
	for _, p := range strings.Split(words[0], "/") {
		if p == ".." {
			return nil, invalid(field)
		}
	}
	for _, w := range words {
		if strings.ContainsRune(w, 0) {
			return nil, invalid(field)
		}
	}
	return words, nil
}
