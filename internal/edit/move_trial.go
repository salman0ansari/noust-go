// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/salman0ansari/noust-go/internal/appshape"
	"github.com/salman0ansari/noust-go/internal/freshschema"
)

const moveTrialUsage = "  noust-go snapshot move-trial shop.example.test --team default --project PROJECT --env production\n"

const moveTrialHelp = moveTrialUsage + `
Move a synthetic app out of default/shop/staging and then move it back.
Choose project shop to change its environment or default to switch projects.
Each call starts from a new database in memory. The report counts the app,
its direct preview and their linked metadata in each direction.
Nothing persists. No existing snapshot, account or service is used.
`

// Match the explicit form of the upstream app move selectors, without
// defaults, normalization or a fallback to the current shell's settings.
func parseMoveTrial(args []string) (appshape.Creation, bool) {
	if len(args) != 7 {
		return appshape.Creation{}, false
	}
	target := appshape.Creation{Domain: args[0]}
	for i := 1; i < len(args); i += 2 {
		v := args[i+1]
		switch {
		case args[i] == "--team" && target.Team == "":
			target.Team = v
		case args[i] == "--project" && target.Project == "":
			target.Project = v
		case args[i] == "--env" && target.Environment == "":
			target.Environment = v
		default:
			return appshape.Creation{}, false
		}
	}
	return target, target.Valid()
}

type moveTrialReport struct {
	Operation    string `json:"operation"`
	Synthetic    bool   `json:"synthetic"`
	InMemoryOnly bool   `json:"in_memory_only"`
	Persisted    bool   `json:"persisted"`
	freshschema.MoveTrial
}

func moveTrial(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		if n, err := io.WriteString(out, moveTrialHelp); err != nil || n != len(moveTrialHelp) {
			return 1
		}
		return 0
	}
	target, ok := parseMoveTrial(args)
	if !ok {
		fmt.Fprintln(stderr, "Use 'noust-go snapshot move-trial --help' for the required synthetic app and destination.")
		return 2
	}
	trial, err := freshschema.CheckedMoveTrial(ctx, target)
	if err != nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Move trial refused or unavailable. Check the synthetic destination. Nothing persisted.")
		return 1
	}
	data, err := json.Marshal(moveTrialReport{
		Operation: "move-trial", Synthetic: true, InMemoryOnly: true, Persisted: false, MoveTrial: trial,
	})
	if err == nil && ctx.Err() == nil {
		data = append(data, '\n')
		if n, err := out.Write(data); err == nil && n == len(data) {
			return 0
		}
	}
	fmt.Fprintln(stderr, "Move trial report unavailable. Nothing persisted.")
	return 1
}
