// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	db "github.com/salman0ansari/noust-go/internal/dbplan"
)

const databaseLimit = reviewLimit

const databaseUsage = `  noust-go database plan-local - --sha256 DIGEST       (synthetic PostgreSQL review)
`
const databaseHelp = databaseUsage + `
Supply one complete noust-db-lab-v1 synthetic .test fixture on stdin
(64 KiB max) and the expected lowercase SHA-256 of its exact bytes.
Operations: provision or restore-copy. JSON output is a review, not a
command, evidence of identity or permission to act. No SQL, dump, account
credentials, file path or network connection. Never pass production data.
`

// Do not serialize the raw fixture or library plan: account identifiers,
// dump evidence, occupancy and scope assertions do not belong on stdout.
type databaseReport struct {
	PreviewOnly    bool          `json:"preview_only"`
	Synthetic      bool          `json:"synthetic"`
	Operation      string        `json:"operation"`
	FixtureSHA256  string        `json:"fixture_sha256"`
	Engine         string        `json:"engine"`
	RunningVersion string        `json:"running_version"`
	Database       string        `json:"database"`
	DatabaseExists bool          `json:"database_exists"`
	RoleExists     bool          `json:"role_exists"`
	WouldWrite     []db.Mutation `json:"would_write"`
	Copy           *databaseCopy `json:"copy,omitempty"`
}

type databaseCopy struct {
	Name     string `json:"name"`
	Isolated bool   `json:"isolated"`
	Detached bool   `json:"detached"`
}

func runDatabase(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	raw, code := readReview(ctx, args, in, out, stderr, "database", databaseHelp)
	if raw == nil {
		return code
	}
	defer clear(raw)
	f, ok := parseDatabaseFixture(raw)
	if !ok || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Expected one complete synthetic noust-db-lab-v1 JSON fixture.")
		return 1
	}
	var plan db.Plan
	var err error
	if f.Operation == "provision" {
		plan, err = db.PreviewProvision(f.Request, f.Inventory.facts())
	} else {
		plan, err = db.PreviewRestoreCopy(f.Request, f.Inventory.facts(), *f.Dump)
	}
	if err != nil {
		// dbplan returns fixed, value-free reason codes.
		fmt.Fprintln(stderr, "Database review refused:", err)
		return 1
	}
	report := databaseReport{
		PreviewOnly: plan.PreviewOnly, Synthetic: true, Operation: f.Operation, FixtureSHA256: args[3],
		Engine: plan.Engine, RunningVersion: plan.RunningVersion, Database: plan.Database,
		DatabaseExists: plan.DatabaseExists, RoleExists: plan.RoleExists, WouldWrite: plan.Writes,
	}
	if c := plan.Copy; c != nil {
		report.Copy = &databaseCopy{Name: c.Name, Isolated: c.Isolated, Detached: c.Detached}
	}
	data, err := json.Marshal(report)
	if err != nil || ctx.Err() != nil || !plan.PreviewOnly {
		fmt.Fprintln(stderr, "Could not prepare the database review.")
		return 1
	}
	data = append(data, '\n')
	if n, err := out.Write(data); err != nil || n != len(data) {
		fmt.Fprintln(stderr, "Could not write the database review.")
		return 1
	}
	return 0
}
