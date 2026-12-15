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

const trialUsage = "  noust-go snapshot trial --team default --project PROJECT --environment ENV --domain NAME.test\n"
const trialHelp = trialUsage + `
Register one static app in a fresh synthetic database in memory.
Use team default, a NEW project (not default), and either production or
a new environment. Use canonical lowercase slugs and a bare .test name.
The result contains temporary IDs only. Nothing persists or deploys.
`

// Require each literal selector once and in canonical form. No inherited
// owner, implicit environment or existing workspace may be selected.
func parseTrial(args []string) (appshape.Creation, bool) {
	var req appshape.Creation
	if len(args) != 8 {
		return req, false
	}
	for i := 0; i < len(args); i += 2 {
		v := args[i+1]
		switch {
		case args[i] == "--team" && req.Team == "":
			req.Team = v
		case args[i] == "--project" && req.Project == "":
			req.Project = v
		case args[i] == "--environment" && req.Environment == "":
			req.Environment = v
		case args[i] == "--domain" && req.Domain == "":
			req.Domain = v
		default:
			return appshape.Creation{}, false
		}
	}
	return req, req.Valid()
}

type trialReport struct {
	Operation    string `json:"operation"`
	Synthetic    bool   `json:"synthetic"`
	InMemoryOnly bool   `json:"in_memory_only"`
	Persisted    bool   `json:"persisted"`
	freshschema.Trial
}

func registrationTrial(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		if n, err := io.WriteString(out, trialHelp); err != nil || n != len(trialHelp) {
			return 1
		}
		return 0
	}
	req, ok := parseTrial(args)
	if !ok {
		fmt.Fprintln(stderr, "Use 'noust-go snapshot trial --help' for the required owner and .test selectors.")
		return 2
	}
	// A missing team or duplicate project is a store-level refusal. Do not
	// echo any input or database error, even when the output is unavailable.
	trial, err := freshschema.CheckedTrial(ctx, req)
	if err != nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Trial refused. Use team default and a new project on a supported build. Nothing persisted.")
		return 1
	}
	b, err := json.Marshal(trialReport{
		Operation: "trial", Synthetic: true, InMemoryOnly: true, Persisted: false, Trial: trial,
	})
	if err == nil && ctx.Err() == nil {
		b = append(b, '\n')
		if n, e := out.Write(b); e == nil && n == len(b) {
			return 0
		}
	}
	fmt.Fprintln(stderr, "Trial report unavailable. Nothing persisted.")
	return 1
}
