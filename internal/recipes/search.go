// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package recipes

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Filter selects a subset of the shipped catalogue. Zero values omit the
// respective filters. Tested selects presence/absence of a past run.
type Filter struct {
	Query       string `json:"query"`
	Category    string `json:"category"`
	Tag         string `json:"tag"`
	Kind        string `json:"kind"`
	Unavailable bool   `json:"unavailable"`
	Reason      string `json:"reason"`
	Tested      *bool  `json:"tested"`
}

var ErrFilter = errors.New("invalid shipped recipe filter")

// Use the upstream closed lists, not the values that happen to occur today.
var categories = []string{
	"ai", "analytics", "automation", "backend", "business", "cms", "communication",
	"data", "development", "files", "media", "monitoring", "productivity", "search",
	"security", "smart-home", "utilities", "other",
}

var reasons = []string{
	"licence", "not_for_production", "no_image", "not_an_application", "host_ports",
	"archived", "platform_stack", "root_equivalent", "no_sign_in",
}

// Python lower() expands capital I with dot. Go's simple lowercase would
// instead turn it into ASCII i and match unrelated words and tags.
func lower(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "\u0130", "i\u0307"))
}

func space(r rune) bool {
	// Python str.split() also treats these four separators as whitespace.
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func validText(s string, limit int) bool {
	if len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && !space(r) {
			return false
		}
	}
	return true
}

// Search matches all the requested terms and filters in Python catalogue
// order: available first, then title ignoring case within each group.
func Search(ctx context.Context, f Filter) ([]Recipe, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validText(f.Query, 512) || !validText(f.Tag, 128) ||
		(f.Category != "" && !slices.Contains(categories, f.Category)) ||
		(f.Kind != "" && f.Kind != "native" && f.Kind != "compose") ||
		(f.Reason != "" && !slices.Contains(reasons, f.Reason)) {
		return nil, ErrFilter
	}
	words := strings.FieldsFunc(lower(f.Query), space)
	if len(words) > 32 {
		return nil, ErrFilter
	}
	f.Tag = lower(f.Tag)
	index, err := shipped()
	if err != nil {
		return nil, err
	}
	return matches(ctx, index, f, words)
}

func matches(ctx context.Context, index []entry, f Filter, words []string) ([]Recipe, error) {
	found := []Recipe{}
next:
	for _, e := range index {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r := e.recipe
		if (f.Category != "" && r.Category != f.Category) ||
			(f.Kind != "" && r.Kind != f.Kind) ||
			(f.Unavailable && r.Available) ||
			(f.Reason != "" && (r.Available || r.UnavailableCode == nil || *r.UnavailableCode != f.Reason)) ||
			(f.Tested != nil && (r.Tested != nil) != *f.Tested) ||
			(f.Tag != "" && !slices.Contains(r.Tags, f.Tag)) {
			continue
		}
		for _, word := range words {
			if !strings.Contains(e.text, word) {
				continue next
			}
		}
		found = append(found, r.clone())
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return found, nil
}
