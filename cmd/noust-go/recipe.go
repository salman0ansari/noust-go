// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/salman0ansari/noust-go/internal/recipes"
)

const recipeUsage = `  noust-go recipe list --origin shipped [--query WORDS] [--category NAME] [--tag TAG]
                       [--kind native|compose] [--tested|--untested] [--unavailable] [--reason CODE] [--json]
`

const recipeHelp = recipeUsage + `
Search only the embedded Noust 4.3.0 catalogue. No local overrides, snapshot,
host checks, network, install or update. Availability is catalogue metadata.
--tested means a past harness run was recorded, not a test on this machine.
All filters must match. Every word of -q/--query must occur somewhere in the
name, title, slogan, description, category or tags. Limit: 512 UTF-8 bytes,
32 words. --tag matches a whole tag (128 bytes max). --reason implies
--unavailable. See docs/go-shipped-recipes.md for categories and reason codes.
`

type recipeOptions struct {
	filter recipes.Filter
	json   bool
}

func parseRecipeList(args []string, globalJSON bool) (recipeOptions, bool) {
	o := recipeOptions{json: globalJSON}
	if len(args) == 0 || args[0] != "list" {
		return o, false
	}
	seen := map[string]bool{"--json": globalJSON}
	for i := 1; i < len(args); i++ {
		key, value, inline := strings.Cut(args[i], "=")
		if key == "-q" {
			key = "--query"
		}
		if seen[key] {
			return o, false
		}
		seen[key] = true
		switch key {
		case "--json", "--unavailable", "--tested", "--untested":
			if inline {
				return o, false
			}
			switch key {
			case "--json":
				o.json = true
			case "--unavailable":
				o.filter.Unavailable = true
			default:
				if o.filter.Tested != nil {
					return o, false
				}
				tested := key == "--tested"
				o.filter.Tested = &tested
			}
		case "--origin", "--category", "--kind", "--reason", "--tag", "--query":
			if !inline {
				i++
				if i >= len(args) || strings.HasPrefix(args[i], "-") {
					return o, false
				}
				value = args[i]
			}
			if value == "" && key != "--tag" && key != "--query" {
				return o, false
			}
			switch key {
			case "--origin":
				if value != "shipped" {
					return o, false
				}
			case "--category":
				o.filter.Category = value
			case "--kind":
				o.filter.Kind = value
			case "--reason":
				o.filter.Reason = value
			case "--tag":
				o.filter.Tag = value
			case "--query":
				o.filter.Query = value
			}
		default:
			return o, false
		}
	}
	return o, seen["--origin"]
}

func runRecipe(ctx context.Context, args []string, globalJSON bool, out, stderr io.Writer) int {
	help := len(args) == 1 || len(args) == 2 && args[0] == "list"
	if help && (args[len(args)-1] == "--help" || args[len(args)-1] == "-h") {
		return writeRecipes(out, stderr, []byte(recipeHelp))
	}
	o, ok := parseRecipeList(args, globalJSON)
	if !ok {
		fmt.Fprintln(stderr, "Use 'noust-go recipe list --help' for the shipped-only command.")
		return 2
	}
	items, err := recipes.Search(ctx, o.filter)
	if errors.Is(err, recipes.ErrFilter) {
		fmt.Fprintln(stderr, "Invalid recipe filter. See 'noust-go recipe list --help'.")
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "Could not read the shipped recipe catalogue.")
		return 1
	}

	var data []byte
	if o.json {
		// This is a smaller read model than the Python recipe summary, not
		// a claim that the machine has no overlay or installation problems.
		data, err = json.Marshal(struct {
			Scope        string           `json:"scope"`
			SourceCommit string           `json:"source_commit"`
			Availability string           `json:"availability"`
			Tested       string           `json:"tested"`
			Items        []recipes.Recipe `json:"items"`
			Total        int              `json:"total"`
			Problems     []string         `json:"problems"`
		}{"shipped_metadata", recipes.SourceCommit, "catalogue_only", "recorded_harness_run", items, len(items), []string{}})
		data = append(data, '\n')
	} else {
		data = recipeListText(items)
	}
	if err != nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Could not prepare recipe output.")
		return 1
	}
	return writeRecipes(out, stderr, data)
}

func recipeListText(items []recipes.Recipe) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "Shipped recipes: %d. Availability is catalogue metadata only.\n", len(items))
	fmt.Fprintln(&b, "Testing reflects past harness records, not checks on this machine.")
	if len(items) == 0 {
		fmt.Fprintln(&b, "No recipe matches.")
	}
	for _, r := range items {
		fmt.Fprintf(&b, "\n%s  %s", r.Name, r.Title)
		if r.Version != nil {
			fmt.Fprintf(&b, " %s", *r.Version)
		}
		fmt.Fprintf(&b, " [%s, %s]", r.Kind, r.Category)
		if !r.Available {
			fmt.Fprintf(&b, " [unavailable: %s]", *r.UnavailableCode)
		}
		if r.RootEquivalent != nil {
			fmt.Fprintf(&b, " [root-equivalent: %s]", *r.RootEquivalent)
		}
		if r.Tested == nil {
			fmt.Fprint(&b, " [no run recorded]")
		} else {
			fmt.Fprintf(&b, " [tested %s on %s]", r.Tested.Version, r.Tested.Date)
		}
		fmt.Fprintf(&b, "\n  %s\n", r.Slogan)
	}
	return b.Bytes()
}

func writeRecipes(out, stderr io.Writer, data []byte) int {
	if n, err := out.Write(data); err != nil || n != len(data) {
		fmt.Fprintln(stderr, "Could not write recipe output.")
		return 1
	}
	return 0
}
