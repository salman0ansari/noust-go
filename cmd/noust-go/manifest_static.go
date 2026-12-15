// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"

	"github.com/salman0ansari/noust-go/internal/edit"
	"github.com/salman0ansari/noust-go/internal/manifest"
)

// The ordinary plan can contain names, summaries and move suggestions.
// Keep it out of the report entirely: registration drift is not an
// instruction to deploy or relocate anything.
type staticComparison struct {
	DryRun       bool   `json:"dry_run"`
	Inventory    string `json:"inventory"`
	InventorySHA string `json:"inventory_sha256"`
	Matched      int    `json:"matched"`
	Missing      int    `json:"missing"`
	WrongOwner   int    `json:"wrong_owner"`
	Complete     bool   `json:"complete"`
}

func compareStatic(ctx context.Context, pin edit.DemoPin, doc *manifest.Document) (staticComparison, error) {
	if !doc.StaticAppsOnly() {
		return staticComparison{}, errors.New("Static comparison requires only explicit, source-free .test static applications.")
	}
	owners, err := pin.StaticOwners(ctx)
	if err != nil {
		return staticComparison{}, errors.New("Could not verify the pinned static demo. Check snapshot status and the reviewed sha256.")
	}
	apps := make([]manifest.StaticApp, len(owners.Applications))
	for i, app := range owners.Applications {
		apps[i] = manifest.StaticApp{Domain: app.Domain, Team: app.Team, Project: app.Project, Environment: app.Environment}
	}
	report, err := doc.PreviewStatic(manifest.StaticInventory{
		Teams: owners.Teams, Projects: owners.Projects, Applications: apps,
	})
	if err != nil || ctx.Err() != nil {
		return staticComparison{}, errors.New("Could not compare static registrations.")
	}

	// Missing owners can generate extra actions, and a wrong owner may
	// generate a move with no warning. Neither counts as a match.
	return staticComparison{
		DryRun: true, Inventory: "static-demo", InventorySHA: pin.SHA256,
		Matched: report.Matched, Missing: report.Missing, WrongOwner: report.WrongOwner, Complete: report.Complete,
	}, nil
}
