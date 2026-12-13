// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
)

// Inventory is a point-in-time, already-authorized snapshot supplied by the
// caller. Nil maps mean unreadable; an allocated, empty map means known empty.
// The caller is responsible for selecting and validating the inventory scope.
type Inventory struct {
	Local      *Group
	Nodes      map[string]Node      // by case-sensitive server name
	Placements map[string]Placement // by normalized domain
	Remotes    map[string]*Group    // offline node inventories, not network addresses
}

// Group contains complete lists of the resources visible on one server.
// Teams, Projects and Applications are required for application comparisons.
type Group struct {
	Teams        map[string]bool     // slug -> present
	Projects     map[string][]string // team/project -> environments
	Applications map[string]App      // primary domain -> state
	Jobs         map[string]Job      // name -> state
}

// EmptyInventory is a deliberate greenfield comparison against an empty
// standalone server, not a default for inaccessible or incomplete inventory.
func EmptyInventory() Inventory {
	return Inventory{Local: &Group{
		Teams: map[string]bool{}, Projects: map[string][]string{},
		Applications: map[string]App{}, Jobs: map[string]Job{},
	}}
}

// App records only the application fields compared by the preview.
// A nil Backups means no schedule; omitted aliases and databases mean none.
// Do not substitute this for an inventory that did not capture these fields.
type App struct {
	Source, Type, Branch       string
	Port                       *int
	Team, Project, Environment string
	Limits                     Limits
	Health                     Health
	Aliases                    []string
	Databases                  []Database
	Backups                    *Backups
}
type Limits struct{ MemoryMB, CPUPercent, TasksMax *int }
type Health struct {
	Path, Expect string
	Timeout      *int
}
type Database struct{ Engine, Name string }
type Backups struct {
	Schedule                      string
	RetentionCount, RetentionDays *int
	IncludeDatabases              bool
}
type Node struct {
	Team   string
	Labels map[string]string
}
type Placement struct {
	Nodes             []string
	Labels            map[string]string
	Serial            string // empty, decimal integer or percentage
	MaxFailures       *int
	Canary            string
	RollbackOnFailure bool
}
type Job struct {
	Command                                 [32]byte `json:"-"`
	Calendar, User, Directory, App, Service string
	Timeout                                 *int
	Enabled                                 bool
}

// CommandFingerprint compares shlex-style words, without evaluating a shell.
// The hash is temporary comparison data, not something to publish or persist.
// Unbalanced quotes and dangling escapes compare as one literal string.
func CommandFingerprint(line string) [32]byte {
	parts := []string{}
	var word strings.Builder
	var quote rune
	active, escaped := false, false
	for _, r := range line {
		switch {
		case escaped:
			if quote == '"' && r != '"' && r != '\\' {
				word.WriteRune('\\')
			}
			word.WriteRune(r)
			escaped = false
			active = true
		case r == '\\' && quote != '\'':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case r == '\'' || r == '"':
			active = true
			quote = r
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if active {
				parts = append(parts, word.String())
				word.Reset()
				active = false
			}
		default:
			active = true
			word.WriteRune(r)
		}
	}
	if quote != 0 || escaped {
		parts = []string{line}
	} else if active {
		parts = append(parts, word.String())
	}
	encoded, _ := json.Marshal(parts)
	return sha256.Sum256(encoded)
}
