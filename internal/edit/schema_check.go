// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/salman0ansari/noust-go/internal/freshschema"
)

const schemaCheckUsage = "  noust-go snapshot schema-check\n"
const schemaCheckHelp = schemaCheckUsage + `
Check a fresh SQLite schema against the embedded Noust 4.3.0 reference.
Takes no input, path or connection. Does not inspect an existing snapshot.
The database is created in memory and discarded. A successful JSON result
covers structure and seed checks only, not installation or API behavior.
For a pinned offline copy, use snapshot rehearse instead.
`

type freshReport struct {
	Operation      string `json:"operation"`
	StructuralOnly bool   `json:"structural_only"`
	Reference      string `json:"reference_commit"`
	freshschema.Report
}

func schemaCheck(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		if n, err := io.WriteString(out, schemaCheckHelp); err != nil || n != len(schemaCheckHelp) {
			return 1
		}
		return 0
	}
	if len(args) != 0 {
		fmt.Fprintln(stderr, "Use 'noust-go snapshot schema-check' without arguments. It does not accept a database.")
		return 2
	}
	// Unlike rehearsal, this route cannot receive a snapshot or open an
	// edit workspace. No table data or underlying driver error crosses it.
	report, err := freshschema.Check(ctx)
	if err != nil || ctx.Err() != nil || !report.InMemoryOnly || report.Installed || report.Accounts != 0 || report.Grants != 0 {
		fmt.Fprintln(stderr, "Could not verify the fresh in-memory schema. No installation was performed.")
		return 1
	}
	body, err := json.Marshal(freshReport{
		Operation: "schema-check", StructuralOnly: true,
		Reference: "7dc982b8e1c8e5a472e2a0d538187e491637cc4e", Report: report,
	})
	if err == nil && ctx.Err() == nil {
		body = append(body, '\n')
		if n, e := out.Write(body); e == nil && n == len(body) {
			return 0
		}
	}
	fmt.Fprintln(stderr, "Fresh schema report unavailable.")
	return 1
}
