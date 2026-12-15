// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package workspace previews which supported applications watch supplied paths.
// It does not build, apply, invoke Git, or perform any I/O in Impact.
package workspace

import "errors"

const (
	MaxPackages = 100
	MaxChanges  = 100
	MaxPath     = 240
	maxDepth    = 4
	maxDeps     = 256
)

// ErrChanges is independent of the local workspace and never echoes user input.
var ErrChanges = errors.New("expected 1 to 100 unique safe repository-relative changed paths")

// ErrGraph means a complete preview could not be made for the supported profile.
var ErrGraph = errors.New("workspace graph is outside the supported pnpm profile")

// Input is a complete bounded view of one local pnpm workspace. The caller
// selects and verifies package manifests and records only metadata, never
// scripts, dependency versions, configuration values or build arguments.
type Input struct {
	Tool           string
	PackageManager string
	RootFiles      []string
	Packages       []Package
}

// Package records dependency keys only. Dependencies is the union across
// runtime, development, optional and peer declarations; PrimaryDependencies is
// runtime and development; RuntimeDependencies is runtime only. All are sets
// encoded as distinct names. Marker fields are boolean presence checks.
type Package struct {
	Name, Directory     string
	Dependencies        []string
	PrimaryDependencies []string
	RuntimeDependencies []string
	HasStart, HasMain   bool
	HasNextConfig       bool
}

// Report contains no executable configuration. Its app and library rows are
// ordered by directory depth then directory, as in the Python local detector.
type Report struct {
	Tool           string   `json:"tool"`
	PackageManager string   `json:"package_manager"`
	Workspaces     []Result `json:"workspaces"`
}

type Result struct {
	Name         string   `json:"name"`
	Directory    string   `json:"directory"`
	AppType      *string  `json:"app_type"`
	Deployable   bool     `json:"deployable"`
	Reason       string   `json:"reason"`
	DependsOn    []string `json:"depends_on"`
	WatchPaths   []string `json:"watch_paths"`
	MatchedPaths []string `json:"matched_paths"`
	Affected     bool     `json:"affected"`
}
