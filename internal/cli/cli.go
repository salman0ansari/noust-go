// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package cli is the offline subset of Noust's local CLI. There is no remote,
// live service, privilege escalation or write-command fallback.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/salman0ansari/noust-go/internal/state"
)

const Usage string = `  noust-go list [--team T] [--project P] [--env E] [--tag TAG] [--json]  (ls)
  noust-go status DOMAIN [--json]                                        (info)
  noust-go domain list APP [--json]                            (snapshot names only)
  noust-go service list --snapshot --app APP [--status S] [--enabled yes|no] [--json]
  noust-go backup drills DOMAIN [--limit N] [--json]               (recorded results only)
  noust-go team list [--json]
  noust-go project list [--team T] [--json]
  noust-go environment list [--team T] [--project P] [--json]
  noust-go cron history [--limit N] [--json]                       (recorded results only)
  noust-go history [DOMAIN] [--status S] [--trigger T] [--limit N] [--before-id ID] [--json]  (Go only)
`

const details = `
Read-only snapshot. Give bare domains, not URLs. --json may precede the command.
List reports Static or Unknown, never a live probe. Status shows the stored
deploy-time value, not current health. Unavailable live fields are null.
Domain list shows up to 2048 names per app, including disabled names.
Larger inventories are refused. No live DNS, routing or certificate checks.
Service list requires a closed owner-private Linux copy. Saved status: active,
inactive or failed. No live health checks, service commands or global list.
The backup drills command requires one primary domain and a closed owner-private Linux copy.
History follows the domain, not past owners. Newest IDs first; 1-100 rows
(default 10). No drill, backup access, recovery check or scheduler lookup.
History is a Go-only deployment view. Limit: 1-200 (default 50); before-id
is exclusive. Status: queued, running, success, failed, rolled_back.
Trigger: cli, panel, webhook. No --open, remote commands or changes.
Cron history shows one-time task completions as captured, not live jobs.
Limit: 1-500 (default 100). No task names, commands, output or scheduling.
`

type command struct {
	name        string
	json, help  bool
	apps        state.AppFilter
	deployments state.DeploymentFilter
	cronLimit   int
	drills      drillQuery
	service     state.ServiceFilter
	snapshot    bool
}

var (
	slug      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)
	errUsage  = errors.New("unsupported command, option or argument; see 'noust-go --help'")
	errDomain = errors.New("invalid domain: expected a bare domain name")
	errTag    = errors.New("not a tag: use 1-32 letters, digits, '.', '_' or '-' with alphanumeric ends")
)

func (c *command) global(arg string) bool {
	switch arg {
	case "--json":
		c.json = true
	case "--no-color", "-v", "--verbose", "--dry-run":
		// Output is always plain, and every operation is read-only.
	default:
		return false
	}
	return true
}

func identify(args []string) (command, []string) {
	var c command
	for len(args) > 0 && c.global(args[0]) {
		args = args[1:]
	}
	if len(args) == 0 {
		return c, nil
	}
	switch args[0] {
	case "backup":
		if len(args) > 1 && args[1] == "drills" {
			c.name = "drills"
			return c, args[2:]
		}
	case "list", "ls":
		c.name = "list"
	case "status", "info":
		c.name = "status"
	case "team", "project", "environment", "history", "cron", "domain", "service":
		c.name = args[0]
	}
	return c, args[1:]
}

// Handles recognizes our command families, even for a malformed invocation.
func Handles(args []string) bool {
	c, _ := identify(args)
	return c.name != ""
}

// NeedsSnapshot lets the entry point serve help and reject incorrect usage
// before resolving NOUST_DATA_DIR or opening any database.
func NeedsSnapshot(args []string) bool {
	c, err := parse(args)
	return err == nil && !c.help
}

func parse(args []string) (command, error) {
	c, args := identify(args)
	switch c.name {
	case "drills":
		return c.parseDrills(args)
	case "":
		return c, errUsage
	case "team", "project", "environment", "cron", "domain", "service":
		if len(args) == 0 {
			return c, errUsage
		}
		if args[0] == "-h" || args[0] == "--help" {
			c.help = true
			return c, nil
		}
		action := "list"
		if c.name == "cron" {
			action = "history"
		}
		if args[0] != action {
			return c, errUsage
		}
		args = args[1:]
	}
	// Click permits interleaved flags and positionals. Accept both --k=v
	// and --k v but never echo unrecognized arguments (possibly credentials).
	positional := false
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if !positional && strings.HasPrefix(arg, "-") {
			switch {
			case arg == "--":
				positional = true
			case arg == "-h" || arg == "--help":
				c.help = true
				return c, nil
			case c.global(arg):
			case arg == "--snapshot" && c.name == "service":
				if c.snapshot {
					return c, errUsage
				}
				c.snapshot = true
			default:
				key, val, hasValue := strings.Cut(arg, "=")
				if !hasValue {
					if len(args) == 0 || strings.HasPrefix(args[0], "-") {
						return c, errUsage
					}
					val, args = args[0], args[1:]
				}
				if err := c.option(key, val); err != nil {
					return c, err
				}
			}
			continue
		}
		if (c.name != "status" && c.name != "history" && c.name != "domain") || c.deployments.Domain != "" {
			return c, errUsage
		}
		normalize := state.NormalizeDomain
		if c.name == "domain" {
			normalize = state.NormalizeDomainOwner
		}
		domain, err := normalize(arg)
		if err != nil {
			return c, errDomain
		}
		c.deployments.Domain = domain
	}
	if c.name == "service" && (!c.snapshot || c.service.Domain == "") {
		return c, errUsage
	}
	if (c.name == "status" || c.name == "domain") && c.deployments.Domain == "" {
		return c, errUsage
	}
	return c, nil
}

func (c *command) option(key, value string) error {
	if c.name == "service" {
		return c.serviceOption(key, value)
	}
	if c.name == "cron" {
		n, err := strconv.Atoi(value)
		if key != "--limit" || c.cronLimit != 0 || err != nil || n <= 0 || n > state.MaxCronHistoryLimit {
			return errUsage
		}
		c.cronLimit = n
		return nil
	}
	if c.name == "history" {
		switch key {
		case "--status":
			switch value {
			case "queued", "running", "success", "failed", "rolled_back":
				c.deployments.Status = value
			default:
				return errUsage
			}
		case "--trigger":
			switch value {
			case "cli", "panel", "webhook":
				c.deployments.Trigger = value
			default:
				return errUsage
			}
		case "--limit":
			n, err := strconv.Atoi(value)
			if err != nil || n <= 0 || n > state.MaxPageLimit {
				return errUsage
			}
			c.deployments.Limit = n
		case "--before-id":
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || n <= 0 {
				return errUsage
			}
			c.deployments.BeforeID = &n
		default:
			return errUsage
		}
		return nil
	}
	if c.name == "list" && key == "--tag" {
		tag, err := state.NormalizeTag(value)
		if err != nil {
			return errTag
		}
		c.apps.Tag = tag
		return nil
	}
	value = strings.ToLower(strings.TrimSpace(value))
	if !slug.MatchString(value) {
		return errUsage
	}
	switch {
	case key == "--team" && (c.name == "list" || c.name == "project" || c.name == "environment"):
		c.apps.Team = value
	case key == "--project" && (c.name == "list" || c.name == "environment"):
		c.apps.Project = value
	case key == "--env" && c.name == "list":
		c.apps.Environment = value
	default:
		return errUsage
	}
	return nil
}

// Run writes one JSON document or a plain report. Only diagnostics go to
// stderr. Exit codes follow Click: usage=2, application errors=1, abort=130.
func Run(ctx context.Context, db *state.Store, args []string, out, stderr io.Writer) int {
	c, err := parse(args)
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		if errors.Is(err, errUsage) {
			return 2
		}
		return 1
	}
	if c.help {
		if _, err := io.WriteString(out, Usage+details); err != nil {
			return 1
		}
		return 0
	}
	var data any
	var table report
	switch {
	case ctx.Err() != nil:
		err = ctx.Err()
	case db == nil:
		err = state.ErrSnapshot
	case c.name == "list":
		data, table, err = listApps(ctx, db, c.apps)
	case c.name == "status":
		data, table, err = status(ctx, db, c.deployments.Domain)
	case c.name == "domain":
		data, table, err = listDomains(ctx, db, c.deployments.Domain)
	case c.name == "service":
		data, table, err = recordedServices(ctx, db, c.service)
	case c.name == "drills":
		data, table, err = recordedDrills(ctx, db, c.drills)
	case c.name == "history":
		data, table, err = history(ctx, db, c.deployments)
	case c.name == "cron":
		data, table, err = cronHistory(ctx, db, c.cronLimit)
	default:
		data, table, err = organization(ctx, db, c)
	}
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "Cancelled")
		return 130
	}
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 1
	}
	if db.StaticDemo() {
		table.rows = append([][]string{{"Static demo: metadata only, not deployed"}}, table.rows...)
		switch value := data.(type) {
		case object:
			value["demo"], value["profile"], value["deployed"] = true, "static", false
			if c.name == "status" {
				value["healthy"] = nil
			}
		case state.DomainInventory:
			data = struct {
				state.DomainInventory
				Demo     bool   `json:"demo"`
				Profile  string `json:"profile"`
				Deployed bool   `json:"deployed"`
			}{value, true, "static", false}
		}
	}
	if c.json {
		err = json.NewEncoder(out).Encode(data)
	} else {
		err = table.write(out)
	}
	if err != nil {
		fmt.Fprintln(stderr, "Could not write output.")
		return 1
	}
	return 0
}
