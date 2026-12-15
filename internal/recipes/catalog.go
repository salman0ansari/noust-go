// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package recipes browses a pinned, public subset of shipped recipe metadata.
// It has no path to the deployable recipe files or a machine's catalogue.
package recipes

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// SourceCommit identifies the Python release tree from which the metadata was projected.
const SourceCommit = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"

const catalogSHA256 = "6569e946b50674d505bdddcf5ac88c42a2001e2b6e84dd34bf1380db9f5e6f2e"

//go:embed data/catalog.json
var catalog string

// Recipe deliberately omits deployment inputs, instructions and system state.
// Available describes the catalogue, not whether a host could run the app.
type Recipe struct {
	Name            string   `json:"name"`
	Title           string   `json:"title"`
	Slogan          string   `json:"slogan"`
	Description     string   `json:"description"`
	Category        string   `json:"category"`
	Tags            []string `json:"tags"`
	Kind            string   `json:"kind"`
	Version         *string  `json:"version"`
	Available       bool     `json:"available"`
	UnavailableCode *string  `json:"unavailable_code"`
	RootEquivalent  *string  `json:"root_equivalent"`
	Tested          *Run     `json:"tested"`
	Origin          string   `json:"origin"`
}

// Run records a prior harness run. Current compares versions, not dates.
type Run struct {
	Version string `json:"version"`
	Date    string `json:"date"`
	Current bool   `json:"current"`
}

type entry struct {
	recipe Recipe
	text   string
}

var errCatalog = errors.New("invalid shipped recipe catalogue")

// Do not decode or index the catalogue for unrelated commands. The release
// hash pins the exact input, including order, all nullable fields and bounds.
var shipped = sync.OnceValues(func() ([]entry, error) {
	return load(catalog)
})

func load(raw string) ([]entry, error) {
	if len(raw) > 512<<10 || fmt.Sprintf("%x", sha256.Sum256([]byte(raw))) != catalogSHA256 {
		return nil, errCatalog
	}
	var rows []Recipe
	if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 440 {
		return nil, errCatalog
	}
	index := make([]entry, len(rows))
	for i, r := range rows {
		if r.Origin != "shipped" || r.Tags == nil || r.Available != (r.UnavailableCode == nil) {
			return nil, errCatalog
		}
		index[i] = entry{r, lower(strings.Join([]string{
			r.Name, r.Title, r.Slogan, r.Description, r.Category, strings.Join(r.Tags, " "),
		}, " "))}
	}
	return index, nil
}

// Each caller owns its result; no mutable references into the index escape.
func (r Recipe) clone() Recipe {
	r.Tags = slices.Clone(r.Tags)
	r.Version = copyPtr(r.Version)
	r.UnavailableCode = copyPtr(r.UnavailableCode)
	r.RootEquivalent = copyPtr(r.RootEquivalent)
	r.Tested = copyPtr(r.Tested)
	return r
}

func copyPtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
