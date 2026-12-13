// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package manifest validates the JSON and YAML forms of Noust v1 manifests and computes
// a non-executable preview against explicit, already-authorized inventory.
// It never opens a file, resolves a variable, runs a command or contacts a host.
package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxBytes     = 1 << 20
	MaxEntries   = 200
	MaxVariables = 200
	MaxLabels    = 16
	maxDepth     = 16 // the v1 grammar needs fewer than ten levels
)

// FieldError contains a field path and a reason, never a rejected value.
type FieldError struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// Field is useful to a trusted editor, but may contain a user-supplied
// variable or unknown key. Normal displayed diagnostics expose only the
// enclosing, known field; never send raw Field to an untrusted sink.
func (e *FieldError) safeField() string {
	field := e.Field
	if e.Reason == "is not a key of the manifest" {
		if i := strings.LastIndexByte(field, '.'); i >= 0 {
			field = field[:i]
		} else {
			field = "manifest"
		}
	}
	if i := strings.Index(field, ".env."); i >= 0 {
		field = field[:i+len(".env")]
	}
	return field
}
func (e *FieldError) Error() string { return e.safeField() + ": " + e.Reason }
func (e FieldError) MarshalJSON() ([]byte, error) {
	type display FieldError
	return json.Marshal(display{Field: e.safeField(), Reason: e.Reason})
}

func invalid(field, reason string) *FieldError {
	if field == "" {
		field = "manifest"
	}
	return &FieldError{field, reason}
}

// Use tokens, not struct decoding: case-insensitive matches and duplicate
// members would otherwise silently replace an earlier operator decision.
func readValue(d *json.Decoder, depth int) (any, error) {
	bad := invalid("manifest", "expected a single valid JSON document")
	if depth > maxDepth {
		return nil, invalid("manifest", "nested too deeply")
	}
	token, err := d.Token()
	if err != nil {
		return nil, bad
	}
	switch token {
	case json.Delim('{'):
		m := make(map[string]any)
		for d.More() {
			key, err := d.Token()
			k, ok := key.(string)
			if err != nil || !ok {
				return nil, bad
			}
			if _, ok := m[k]; ok {
				return nil, invalid("manifest", "duplicate field")
			}
			v, err := readValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			m[k] = v
		}
		if end, err := d.Token(); err != nil || end != json.Delim('}') {
			return nil, bad
		}
		return m, nil
	case json.Delim('['):
		list := []any{}
		for d.More() {
			v, err := readValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		if end, err := d.Token(); err != nil || end != json.Delim(']') {
			return nil, bad
		}
		return list, nil
	}
	return token, nil
}

// encoding/json replaces broken UTF-16 escape pairs with U+FFFD; refuse
// instead of silently renaming a source or changing a comparison.
func validUnicode(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		i++
		if i >= len(data) || data[i] != 'u' {
			continue
		}
		if i+4 >= len(data) {
			return false
		}
		code, err := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if code < 0xd800 || code > 0xdfff {
			continue
		}
		if code >= 0xdc00 || i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
			return false
		}
		low, err := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

// ParseJSON parses exactly one v1 JSON document. YAML syntax is not accepted.
func ParseJSON(data []byte) (*Document, error) {
	if len(data) > MaxBytes {
		return nil, invalid("manifest", "larger than 1024 KiB")
	}
	if !validUnicode(data) {
		return nil, invalid("manifest", "invalid Unicode")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	raw, err := readValue(d, 0)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, invalid("manifest", "trailing JSON data")
	}
	return validate(raw)
}

func validate(raw any) (*Document, error) {
	c := checker{}
	doc := c.document(raw)
	if c.err != nil {
		return nil, c.err
	}
	doc.valid = true
	doc.projectsOnly = projectDeclarations(raw, doc.projects)
	doc.staticOnly = staticDeclarations(raw, doc.apps)
	return doc, nil
}

// Keep the first failure. Read the remaining fields using safe zero values;
// no partially initialized document is ever returned to a caller.
type checker struct{ err *FieldError }
type object struct {
	*checker
	path string
	raw  map[string]any
}

func (c *checker) fail(path, reason string) {
	if c.err == nil {
		c.err = invalid(path, reason)
	}
}

func child(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}
func index(path string, i int) string { return fmt.Sprintf("%s[%d]", path, i) }

var (
	plainField        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	slugPattern       = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,38}[a-z0-9])?$`)
	hostPattern       = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	nodePattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	jobPattern        = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	calendarPattern   = regexp.MustCompile(`^[A-Za-z0-9 :*,/.\-]{1,100}$`)
	envPattern        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	labelKeyPattern   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._-]{0,61}[a-z0-9])?$`)
	labelValuePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{0,63}$`)
	percentPattern    = regexp.MustCompile(`^(?:[1-9][0-9]?|100)%$`)
)

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (c *checker) mapping(raw any, path, allowed string, required ...string) object {
	m, ok := raw.(map[string]any)
	if !ok {
		c.fail(path, "must be a mapping")
	}
	allowedKeys := strings.Fields(allowed)
	for _, key := range keys(m) {
		if !slices.Contains(allowedKeys, key) {
			field := path
			if plainField.MatchString(key) {
				field = child(path, key)
			}
			c.fail(field, "is not a key of the manifest")
			break
		}
	}
	for _, key := range required {
		if m[key] == nil || m[key] == "" {
			c.fail(child(path, key), "is required")
		}
	}
	return object{c, path, m}
}
func (o object) at(key string) string { return child(o.path, key) }
func (o object) list(key string, maximum int) []any {
	raw := o.raw[key]
	if raw == nil {
		return nil
	}
	items, ok := raw.([]any)
	if !ok {
		o.fail(o.at(key), "must be a list")
		return nil
	}
	if maximum != 0 && len(items) > maximum {
		o.fail(o.at(key), fmt.Sprintf("has more than %d entries", maximum))
		return nil
	}
	return items
}
func (c *checker) textAt(v any, path string, max int) string {
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > max {
		c.fail(path, fmt.Sprintf("must be a text of 1 to %d characters", max))
		return ""
	}
	if strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }) >= 0 {
		c.fail(path, "must not contain control characters")
		return ""
	}
	return strings.TrimSpace(s)
}
func (o object) text(key string, max int) string {
	if o.raw[key] == nil {
		return ""
	}
	return o.textAt(o.raw[key], o.at(key), max)
}
func (o object) boolean(key string, fallback bool) bool {
	raw, set := o.raw[key]
	if !set {
		return fallback
	}
	b, ok := raw.(bool)
	if !ok {
		o.fail(o.at(key), "must be true or false")
	}
	return b
}
func (o object) integer(key string, low, high int) *int {
	if o.raw[key] == nil {
		return nil
	}
	val, ok := o.raw[key].(json.Number)
	n, err := strconv.Atoi(val.String())
	if !ok || err != nil || n < low || n > high {
		o.fail(o.at(key), fmt.Sprintf("must be a whole number from %d to %d", low, high))
		return nil
	}
	return &n
}
func (c *checker) slugAt(v any, path string) string {
	s := strings.ToLower(c.textAt(v, path, 40))
	if !slugPattern.MatchString(s) {
		c.fail(path, "invalid slug")
	}
	return s
}
func (o object) slug(key string) string {
	if o.raw[key] == nil {
		return ""
	}
	return o.slugAt(o.raw[key], o.at(key))
}
func (c *checker) host(v any, path string) string {
	s := strings.ToLower(c.textAt(v, path, 253))
	for _, part := range strings.Split(s, ".") {
		if !hostPattern.MatchString(part) {
			c.fail(path, "invalid domain")
			break
		}
	}
	return s
}
func (c *checker) node(v any, path string) string {
	s := c.textAt(v, path, 64)
	if !nodePattern.MatchString(s) {
		c.fail(path, "invalid server name")
	}
	return s
}
func (o object) server(key string) string {
	if o.raw[key] == nil {
		return ""
	}
	return o.node(o.raw[key], o.at(key))
}
func (o object) calendar() string {
	if _, ok := o.raw["schedule"]; !ok {
		return "daily"
	}
	s := o.textAt(o.raw["schedule"], o.at("schedule"), 100)
	if !calendarPattern.MatchString(s) {
		o.fail(o.at("schedule"), "invalid schedule")
	}
	return s
}
func (o object) unique(key, exclude string, read func(any, string) string) []string {
	if o.raw[key] == nil {
		return nil
	}
	result := []string{}
	seen := map[string]bool{exclude: true}
	for i, value := range o.list(key, 0) {
		if o.err != nil {
			break
		}
		normalized := read(value, index(o.at(key), i))
		if !seen[normalized] {
			result = append(result, normalized)
			seen[normalized] = true
		}
	}
	return result
}
