// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package varplan projects application variable bindings over synthetic
// declarations only. It never accepts values or parses expression text.
package varplan

import "errors"

const (
	MaxVariables = 500
	MaxNameBytes = 128
	MaxDepth     = 6
)

var (
	ErrInvalid   = errors.New("invalid variable metadata")
	ErrScope     = errors.New("variable scope is not available to this application")
	ErrDuplicate = errors.New("duplicate variable metadata")
	ErrLimit     = errors.New("variable metadata exceeds preview limits")
	ErrMissing   = errors.New("variable source not declared")
	ErrCycle     = errors.New("cyclic variable reference")
	ErrDepth     = errors.New("variable reference chain too deep")
	ErrAudience  = errors.New("invalid audience request")
	ErrNoBuild   = errors.New("build-only variable without a build")
)

type Scope string

const (
	Server      Scope = "server"
	Team        Scope = "team"
	Project     Scope = "project"
	Environment Scope = "environment"
	App         Scope = "app" // Deployment field, not another application variable.
)

type Audience string

const (
	Both    Audience = "both"
	Build   Audience = "build"
	Runtime Audience = "runtime"
)

type Kind string

const (
	Literal   Kind = "literal"
	Reference Kind = "reference"
	Retain    Kind = "retain"
)

// Subject is an independently established synthetic app and its memberships.
// A missing membership has ID zero. Only server declarations have owner zero.
type Subject struct {
	Domain        string `json:"domain"`
	AppID         int64  `json:"app_id"`
	TeamID        int64  `json:"team_id"`
	ProjectID     int64  `json:"project_id"`
	EnvironmentID int64  `json:"environment_id"`
}

// Fields indicates which optional app fields are known, never their contents.
// DOMAIN, URL and HOST are always known for an application.
type Fields struct {
	Branch    bool `json:"branch"`
	Commit    bool `json:"commit"`
	Release   bool `json:"release"`
	Port      bool `json:"port"`
	PreviewOf bool `json:"preview_of"`
	PRNumber  bool `json:"pr_number"`
}

// Source is opaque literal metadata, a single exact scoped reference, or
// an explicit instruction to carry forward an unchanged prior binding.
// Only Reference uses Scope and Name; Retain is valid only in Desired.
type Source struct {
	Kind  Kind   `json:"kind"`
	Scope Scope  `json:"scope,omitempty"`
	Name  string `json:"name,omitempty"`
}

type Shared struct {
	Scope    Scope    `json:"scope"`
	Owner    int64    `json:"owner"`
	Name     string   `json:"name"`
	Audience Audience `json:"audience"`
	Source   Source   `json:"source"`
}

// Stored represents the metadata beside an app's declared file names.
// BuildPresent indicates whether the build-only row has its own material.
type Stored struct {
	AppID        int64    `json:"app_id"`
	Name         string   `json:"name"`
	Audience     Audience `json:"audience"`
	BuildPresent bool     `json:"build_present"`
	Source       Source   `json:"source"`
}

type Declaration struct {
	Name   string `json:"name"`
	Source Source `json:"source"`
}

type Override struct {
	Name     string   `json:"name"`
	Audience Audience `json:"audience"` // Empty is equivalent to no override.
}

// Fixture is an authorized metadata projection. Empty sets are explicit;
// nil is incomplete except for Overrides, which are optional.
type Fixture struct {
	Subject   Subject       `json:"subject"`
	Complete  bool          `json:"complete"`
	Builds    bool          `json:"builds"`
	Fields    Fields        `json:"fields"`
	FileNames []string      `json:"file_names"`
	Stored    []Stored      `json:"stored"`
	Shared    []Shared      `json:"shared"`
	Desired   []Declaration `json:"desired"`
	Overrides []Override    `json:"overrides,omitempty"`
}

type Origin struct {
	Scope Scope  `json:"scope"`
	Owner int64  `json:"owner"`
	Name  string `json:"name"`
}

type Binding struct {
	Name     string   `json:"name"`
	Audience Audience `json:"audience"`
	Source   Source   `json:"source"`
	Retained bool     `json:"retained"`
	Trace    []Origin `json:"trace"` // In reference order; retained sources are not traversed.
}

// Plan names the resulting audience sets and app metadata rows. Neither
// membership nor presence here is authorization to read the underlying data.
type Plan struct {
	MetadataOnly  bool      `json:"metadata_only"`
	Bindings      []Binding `json:"bindings"`
	Runtime       []string  `json:"runtime"`
	BuildOnly     []string  `json:"build_only"`
	HideFromBuild []string  `json:"hide_from_build"`
	Rows          []string  `json:"rows"`
	Removed       []string  `json:"removed"`
}
