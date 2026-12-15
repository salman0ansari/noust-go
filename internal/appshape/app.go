// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package appshape describes prebuilt static application metadata for an
// isolated demo. It never opens a store, resolves names or deploys files.
package appshape

import (
	"errors"
	"regexp"
	"strings"
)

var (
	ErrInvalid    = errors.New("invalid static application metadata")
	ErrOwner      = errors.New("static application owner mismatch")
	ErrConflict   = errors.New("static application domain is already reserved")
	domainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+test$`)
	slugPattern   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,38}[a-z0-9])?$`)
)

// Creation has no implicit owner. It cannot carry a path, source, launch
// command, build recipe, listener, credentials or environment variables.
type Creation struct {
	Domain, Team, Project, Environment string
}

// Owner is one uniquely resolved chain from the caller's pinned transaction.
// Both foreign keys must come from the actual parent rows, not from args.
type Owner struct {
	Team                 string `json:"team"`
	Project              string `json:"project"`
	Environment          string `json:"environment"`
	TeamID               int64  `json:"team_id"`
	ProjectID            int64  `json:"project_id"`
	EnvironmentID        int64  `json:"environment_id"`
	ProjectTeamID        int64  `json:"project_team_id"`
	EnvironmentProjectID int64  `json:"environment_project_id"`
}

// Record contains the non-null, non-clock fields of the static projection
// used by the v18 inventory reader. Its primary and app must be inserted in
// one transaction. The editor, not this package, owns the IDs and timestamps.
type Record struct {
	Domain             string        `json:"domain"`
	ProjectID          int64         `json:"project_id"`
	EnvironmentID      int64         `json:"environment_id"`
	AppType            string        `json:"app_type"`
	AppPath            string        `json:"app_path"`
	Source             string        `json:"source"`
	Status             string        `json:"status"`
	Layout             string        `json:"layout"`
	KeepReleases       int           `json:"keep_releases"`
	IsStatic           bool          `json:"is_static"`
	SSLEnabled         bool          `json:"ssl_enabled"`
	BackupBeforeUpdate bool          `json:"backup_before_update"`
	ZeroDowntime       bool          `json:"zero_downtime"`
	Primary            PrimaryRecord `json:"primary"`
}

// PrimaryRecord is a saved name, never an instruction to provision DNS or TLS.
type PrimaryRecord struct {
	Domain      string `json:"domain"`
	Kind        string `json:"kind"`
	Enabled     bool   `json:"enabled"`
	Certificate string `json:"certificate"`
}

// Fold ASCII only. Unicode case conversion must not turn another character
// into an accepted selector. No whitespace other than outer ASCII spaces.
func normalize(value string, max int) string {
	value = strings.Trim(value, " ")
	if len(value) > max {
		return ""
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '!' || value[i] > '~' {
			return ""
		}
	}
	return strings.ToLower(value)
}

func validDomain(value string) bool {
	return len(value) <= 253 && domainPattern.MatchString(value)
}

// Valid checks canonical static owner and primary name syntax, not existence,
// uniqueness, authorization or any filesystem state.
func (c Creation) Valid() bool {
	return validDomain(c.Domain) && slugPattern.MatchString(c.Team) &&
		slugPattern.MatchString(c.Project) && slugPattern.MatchString(c.Environment)
}

// Parse accepts exactly app create DOMAIN --team TEAM --project PROJECT
// --environment ENV --type static. The named pairs may be reordered.
func Parse(args []string) (Creation, error) {
	if len(args) != 11 || args[0] != "app" || args[1] != "create" {
		return Creation{}, ErrInvalid
	}
	c := Creation{Domain: normalize(args[2], 253)}
	var static bool
	for i := 3; i < len(args); i += 2 {
		v := args[i+1]
		switch {
		case args[i] == "--type" && !static && v == "static":
			static = true
		case args[i] == "--team" && c.Team == "":
			c.Team = normalize(v, 40)
		case args[i] == "--project" && c.Project == "":
			c.Project = normalize(v, 40)
		case args[i] == "--environment" && c.Environment == "":
			c.Environment = normalize(v, 40)
		default:
			return Creation{}, ErrInvalid
		}
	}
	if !static || !c.Valid() {
		return Creation{}, ErrInvalid
	}
	return c, nil
}

// Bind checks the exact symbolic and numeric chain. The caller must first
// require a single match, independently authorize it and hold the same
// generation through commit. Missing IDs are never assigned to a default.
func (c Creation) Bind(o Owner) (Record, error) {
	if !c.Valid() {
		return Record{}, ErrInvalid
	}
	if o.TeamID <= 0 || o.ProjectID <= 0 || o.EnvironmentID <= 0 ||
		o.Team != c.Team || o.Project != c.Project || o.Environment != c.Environment ||
		o.ProjectTeamID != o.TeamID || o.EnvironmentProjectID != o.ProjectID {
		return Record{}, ErrOwner
	}
	// App defaults for an inert static fixture: no source/path, service,
	// deployment or requested TLS. The saved status is not the UI label.
	return Record{
		Domain: c.Domain, ProjectID: o.ProjectID, EnvironmentID: o.EnvironmentID,
		AppType: "static", IsStatic: true, Status: "unknown", Layout: "inplace",
		KeepReleases: 5, BackupBeforeUpdate: true,
		Primary: PrimaryRecord{Domain: c.Domain, Kind: "primary", Enabled: true, Certificate: "shared"},
	}, nil
}

// CheckAvailable checks canonical names from both apps and domains. All
// aliases and redirects reserve names, even when disabled; an app also
// reserves its name without its primary. Call inside the same transaction as
// both inserts and retain unique constraints. This does not establish that
// either input is complete or validate existing rows' ownership.
func (c Creation) CheckAvailable(apps, domains []string) error {
	if !c.Valid() {
		return ErrInvalid
	}
	for _, list := range [][]string{apps, domains} {
		for _, name := range list {
			if !validDomain(name) {
				return ErrInvalid
			}
			if name == c.Domain {
				return ErrConflict
			}
		}
	}
	return nil
}
