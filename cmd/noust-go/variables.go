// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"unicode/utf8"

	v "github.com/salman0ansari/noust-go/internal/varplan"
)

const variablesUsage = `  noust-go variables plan-local - --sha256 DIGEST      (synthetic variable placement)
`
const variablesHelp = variablesUsage + `
Supply one complete noust-vars-lab-v1 JSON fixture on stdin (64 KiB max)
and the lowercase SHA-256 of its exact bytes. Declare only synthetic names,
sources and audiences for one .test application. Desired is the complete
replacement set. No variable values, templates, provider paths or secrets.
Outputs a review only. No environment, file or provider lookups or changes.
`

type variableFixture struct {
	Format    string            `json:"format"`
	Synthetic bool              `json:"synthetic"`
	Subject   v.Subject         `json:"subject"`
	Inventory variableInventory `json:"inventory"`
}

// Require every evidence field, including explicit empty sets. The planner
// library allows omitted overrides; this CLI asks callers to state [].
type variableInventory struct {
	Subject   v.Subject       `json:"subject"`
	Complete  bool            `json:"complete"`
	Builds    bool            `json:"builds"`
	Fields    v.Fields        `json:"fields"`
	FileNames []string        `json:"file_names"`
	Stored    []v.Stored      `json:"stored"`
	Shared    []v.Shared      `json:"shared"`
	Desired   []v.Declaration `json:"desired"`
	Overrides []v.Override    `json:"overrides"`
}

func (i variableInventory) facts() v.Fixture {
	return v.Fixture{
		Subject: i.Subject, Complete: i.Complete, Builds: i.Builds, Fields: i.Fields,
		FileNames: i.FileNames, Stored: i.Stored, Shared: i.Shared, Desired: i.Desired, Overrides: i.Overrides,
	}
}

// Report application names and scope categories, not source names, host
// metadata, IDs or full traces. Retaining a source is not a new resolution.
type variableBinding struct {
	Name     string     `json:"name"`
	Audience v.Audience `json:"audience"`
	Source   v.Kind     `json:"source"`
	Retained bool       `json:"retained"`
	Via      []v.Scope  `json:"via"`
}

type variableReport struct {
	PreviewOnly   bool              `json:"preview_only"`
	Synthetic     bool              `json:"synthetic"`
	MetadataOnly  bool              `json:"metadata_only"`
	Added         []string          `json:"added"`
	Removed       []string          `json:"removed"`
	Runtime       []string          `json:"runtime"`
	BuildOnly     []string          `json:"build_only"`
	HideFromBuild []string          `json:"hide_from_build"`
	Rows          []string          `json:"rows"`
	Bindings      []variableBinding `json:"bindings"`
}

func reviewVariables(subject v.Subject, inventory v.Fixture) (variableReport, error) {
	p, err := v.Preview(subject, inventory)
	if err != nil {
		return variableReport{}, err
	}
	// Asking the same pure planner about an empty desired set yields the
	// sorted prior names. Don't duplicate its file/build-row precedence.
	inventory.Desired = []v.Declaration{}
	inventory.Overrides = nil
	before, err := v.Preview(subject, inventory)
	if err != nil {
		return variableReport{}, err
	}
	report := variableReport{
		PreviewOnly: true, Synthetic: true, MetadataOnly: p.MetadataOnly,
		Added: []string{}, Removed: p.Removed, Runtime: p.Runtime, BuildOnly: p.BuildOnly,
		HideFromBuild: p.HideFromBuild, Rows: p.Rows, Bindings: make([]variableBinding, 0, len(p.Bindings)),
	}
	for _, b := range p.Bindings {
		if _, found := slices.BinarySearch(before.Removed, b.Name); !found {
			report.Added = append(report.Added, b.Name)
		}
		r := variableBinding{Name: b.Name, Audience: b.Audience, Source: b.Source.Kind, Retained: b.Retained, Via: []v.Scope{}}
		for _, origin := range b.Trace {
			r.Via = append(r.Via, origin.Scope)
		}
		report.Bindings = append(report.Bindings, r)
	}
	return report, nil
}

func runVariables(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	raw, code := readReview(ctx, args, in, out, stderr, "variables", variablesHelp)
	if raw == nil {
		return code
	}
	defer clear(raw)
	var f variableFixture
	if !utf8.Valid(raw) || json.Unmarshal(raw, &f) != nil || f.Format != "noust-vars-lab-v1" ||
		!f.Synthetic || !matchesReview(raw, f) || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Expected one complete synthetic noust-vars-lab-v1 JSON fixture.")
		return 1
	}
	report, err := reviewVariables(f.Subject, f.Inventory.facts())
	if err != nil {
		// varplan returns only fixed labels, never caller-supplied names.
		fmt.Fprintln(stderr, "Variable review refused:", err)
		return 1
	}
	data, err := json.Marshal(report)
	if err != nil || ctx.Err() != nil || !report.MetadataOnly {
		fmt.Fprintln(stderr, "Could not prepare the variable review.")
		return 1
	}
	data = append(data, '\n')
	if n, err := out.Write(data); err != nil || n != len(data) {
		fmt.Fprintln(stderr, "Could not write the variable review.")
		return 1
	}
	return 0
}
