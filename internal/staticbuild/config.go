// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package staticbuild prepares offline static artifacts from detached local
// trees. Configuration is data: no command, runtime or hook is executed.
package staticbuild

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

const MaxDocument = 64 << 10

const (
	Operator = "operator"
	Repo     = "repo"
	None     = "none"
)

var (
	pathPart  = regexp.MustCompile(`^[A-Za-z0-9._@+~=-]+$`)
	pinSpec   = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]+){0,2}|(?i:lts|latest))$`)
	fieldPart = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
)

// Config is the normalized, private build block. None of these arguments
// constitutes a command that this package can run.
type Config struct {
	Source  string
	Base    string
	Install []string
	Build   []string
	Start   []string
	Publish string
	Runtime string
	Cache   *bool
	Timeout *int
}

// Value describes the pinned Python BuildConfig.to_dict representation.
// This pure comparison helper can contain input argv; never log it.
type Value struct {
	Source  string  `json:"source"`
	Base    *string `json:"base_directory"`
	Install *string `json:"install"`
	Build   *string `json:"build"`
	Start   *string `json:"start"`
	Publish *string `json:"publish_directory"`
	Runtime *string `json:"runtime"`
	Cache   *bool   `json:"cache"`
	Timeout *int    `json:"timeout"`
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (c Config) Value() Value {
	return Value{
		Source: c.Source, Base: optional(c.Base),
		Install: optional(commandText(c.Install)), Build: optional(commandText(c.Build)),
		Start: optional(commandText(c.Start)), Publish: optional(c.Publish), Runtime: optional(c.Runtime),
		Cache: clone(c.Cache), Timeout: clone(c.Timeout),
	}
}

func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func (c Config) Declared() []string {
	out := make([]string, 0, 8)
	for _, v := range []struct {
		name string
		set  bool
	}{
		{"base_directory", c.Base != ""},
		{"install", c.Install != nil},
		{"build", c.Build != nil},
		{"start", c.Start != nil},
		{"publish_directory", c.Publish != ""},
		{"runtime", c.Runtime != ""},
		{"cache", c.Cache != nil},
		{"timeout", c.Timeout != nil},
	} {
		if v.set {
			out = append(out, v.name)
		}
	}
	return out
}

// ValidateStatic implements the supported key/language portion of
// refuse_unsupported for the explicitly chosen static deployer.
func (c Config) ValidateStatic() error {
	if c.Start != nil {
		return invalid("build.start")
	}
	if strings.HasPrefix(c.Runtime, "php@") {
		return invalid("build.runtime")
	}
	return nil
}

func (c Config) external() []string {
	out := []string{}
	if c.Install != nil {
		out = append(out, "install")
	}
	if c.Build != nil {
		out = append(out, "build")
	}
	if c.Runtime != "" {
		out = append(out, "runtime")
	}
	return out
}

// FieldError exposes a bounded schema field, not an input value or raw
// YAML/parser diagnostic that could include a command or credential.
type FieldError struct{ Field string }

func (e *FieldError) Error() string { return fmt.Sprintf("invalid static build field: %s", e.Field) }
func invalid(field string) error    { return &FieldError{field} }

func unknown(parent, key string) error {
	if !fieldPart.MatchString(key) {
		return invalid(parent)
	}
	if parent == "build" {
		return invalid("build." + key)
	}
	return invalid(key)
}

func space(r rune) bool {
	return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f
}

func trim(s string) string { return strings.TrimFunc(s, space) }

func directory(raw, field string) (string, error) {
	n := trim(raw)
	if n == "" || n == "." || n == "./" {
		return "", nil
	}
	if strings.HasPrefix(n, "/") || strings.HasPrefix(n, "~") || strings.ContainsRune(n, '\\') {
		return "", invalid(field)
	}
	parts := []string{}
	for _, p := range strings.Split(n, "/") {
		if p == "" || p == "." {
			continue
		}
		if p == ".." || !pathPart.MatchString(p) {
			return "", invalid(field)
		}
		parts = append(parts, p)
	}
	v := strings.Join(parts, "/")
	if v == "" || len(v) > 200 {
		return "", invalid(field)
	}
	return v, nil
}

func runtimePin(raw string) (string, error) {
	name, spec, ok := strings.Cut(trim(raw), "@")
	if !ok {
		return "", invalid("build.runtime")
	}
	name, spec = strings.ToLower(trim(name)), trim(spec)
	if name == "nodejs" {
		name = "node"
	}
	if name != "node" && name != "python" && name != "php" || !pinSpec.MatchString(spec) {
		return "", invalid("build.runtime")
	}
	return name + "@" + strings.ToLower(spec), nil
}

// splitPOSIX implements shlex's small POSIX tokenization, not a shell.
// Comment markers and operators remain data. There is no expansion.
// Double-quoted escapes affect only quotes and backslashes, as in shlex.
func splitPOSIX(text string) ([]string, bool) {
	var parts []string
	var word strings.Builder
	var quote byte
	started := false
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if quote != 0 {
			switch {
			case ch == quote:
				quote = 0
			case quote == '"' && ch == '\\':
				i++
				if i == len(text) {
					return nil, false
				}
				if text[i] != '"' && text[i] != '\\' {
					word.WriteByte('\\')
				}
				word.WriteByte(text[i])
			default:
				word.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case ' ', '\t', '\r', '\n':
			if started {
				parts = append(parts, word.String())
				word.Reset()
				started = false
			}
		case '\'', '"':
			quote, started = ch, true
		case '\\':
			i++
			if i == len(text) {
				return nil, false
			}
			word.WriteByte(text[i])
			started = true
		default:
			word.WriteByte(ch)
			started = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if started {
		parts = append(parts, word.String())
	}
	return parts, true
}

func commandText(words []string) string {
	out := make([]string, len(words))
	for i, w := range words {
		if w == "" || strings.ContainsAny(w, "'\"\\") || strings.IndexFunc(w, space) >= 0 {
			out[i] = "'" + strings.ReplaceAll(w, "'", "'\"'\"'") + "'"
		} else {
			out[i] = w
		}
	}
	return strings.Join(out, " ")
}
