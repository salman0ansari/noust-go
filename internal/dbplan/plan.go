// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package dbplan describes PostgreSQL changes over explicit synthetic facts.
// It neither discovers live state nor executes or authorizes any change.
package dbplan

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
)

const (
	PostgreSQL          = "postgresql"
	maxIdentifier       = 63
	maxID         int64 = (1 << 53) - 1 // Preserve exact identity across JSON readers.
)

var (
	ErrInvalid     = errors.New("invalid database preview request")
	ErrOwnership   = errors.New("database scope or ownership not established")
	ErrUnavailable = errors.New("local PostgreSQL is not ready")
	ErrVersion     = errors.New("incompatible or missing PostgreSQL version")
	ErrInventory   = errors.New("incomplete or inconsistent database inventory")
	ErrDump        = errors.New("insufficient verified dump evidence")
	ErrCapacity    = errors.New("dump exceeds preview limits or scratch budget")
	ErrOccupied    = errors.New("no deterministic restore name available")

	domainRE   = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+test$`)
	separators = regexp.MustCompile(`[.-]+`)
	versionRE  = regexp.MustCompile(`^[1-9][0-9]{0,2}(\.(0|[1-9][0-9]{0,2})){0,2}$`)
)

// Owner identifies one existing synthetic application.
type Owner struct {
	ProjectID     int64 `json:"project_id"`
	EnvironmentID int64 `json:"environment_id"`
	AppID         int64 `json:"app_id"`
}

func validID(id int64) bool { return id > 0 && id <= maxID }

// Request cannot specify a database name, username or server address.
type Request struct {
	Owner   Owner  `json:"owner"`
	Domain  string `json:"domain"`
	Version string `json:"version,omitempty"` // Optional component prefix.
}

// Role includes only presence and ownership evidence. OwnerRecorded distinguishes
// a missing legacy marker from a marker explicitly naming no application.
type Role struct {
	Scope            Owner  `json:"scope"` // Independent admin attestation, not inferred from the name.
	Name             string `json:"name"`
	Exists           bool   `json:"exists"`
	MaterialRecorded bool   `json:"material_recorded"`
	OwnerRecorded    bool   `json:"owner_recorded"`
	OwnerDomain      string `json:"owner_domain"`
	LinkedElsewhere  bool   `json:"linked_elsewhere"`
	Elevated         bool   `json:"elevated"`
}

// Record is the ledger row. AppID zero means detached, not unscoped.
type Record struct {
	Name     string `json:"name"`
	Username string `json:"username"`
	Owner    Owner  `json:"owner"`
}

// Database is the observed engine object, not a ledger row.
type Database struct {
	Name      string `json:"name"`
	OwnerRole string `json:"owner_role"`
}

// Inventory is a complete projection for exactly the derived database and role,
// including checks for links to other apps across the entire engine. An explicit
// empty slice means confirmed absence; duplicates are not resolved by input order.
type Inventory struct {
	Administrator bool       `json:"administrator"`
	Complete      bool       `json:"complete"`
	Owner         Owner      `json:"owner"`
	Domain        string     `json:"domain"`
	Engine        string     `json:"engine"`
	Installed     bool       `json:"installed"`
	Running       bool       `json:"running"`
	Version       string     `json:"version"`
	Roles         []Role     `json:"roles"`
	Records       []Record   `json:"records"`
	Databases     []Database `json:"databases"`
}

// Mutation is an ordered review label, never an executable instruction.
type Mutation string

const (
	StageRoleMaterial   Mutation = "stage_role_material"
	RestageRoleMaterial Mutation = "restage_role_material"
	RecordRoleOwner     Mutation = "record_role_owner"
	TrackDatabase       Mutation = "track_database"
	AttachRecord        Mutation = "attach_record"
	CreateRole          Mutation = "create_role"
	CreateOwnedDatabase Mutation = "create_owned_database"
	GrantAccess         Mutation = "grant_access"
	CreateCopy          Mutation = "create_copy"
	LoadIsolated        Mutation = "load_isolated"
	TrackDetachedCopy   Mutation = "track_detached_copy"
)

// Plan describes the source application and ordered changes. Copy is present
// only for a restore beside the source. EnvVars contains names only.
type Plan struct {
	PreviewOnly    bool        `json:"preview_only"`
	Owner          Owner       `json:"owner"`
	Domain         string      `json:"domain"`
	Engine         string      `json:"engine"`
	Version        string      `json:"version,omitempty"`
	RunningVersion string      `json:"running_version"`
	Database       string      `json:"database"`
	Username       string      `json:"username"`
	DatabaseExists bool        `json:"database_exists"`
	RoleExists     bool        `json:"role_exists"`
	EnvVars        []string    `json:"env_vars,omitempty"`
	Writes         []Mutation  `json:"writes"`
	Copy           *CopyTarget `json:"copy,omitempty"`
}

// Match domain_to_app_name and database_identifiers on canonical ASCII input.
// The hash uses the dash-form app name, not its underscore-form identifier.
func identifiers(domain string) (string, string) {
	app := separators.ReplaceAllString(domain, "-")
	stem := strings.ReplaceAll(app, "-", "_")
	if len(stem)+len("_user") <= maxIdentifier {
		return stem + "_db", stem + "_user"
	}
	digest := sha256.Sum256([]byte(app))
	tail := "_" + hex.EncodeToString(digest[:4])
	fit := func(suffix string) string {
		if len(stem)+len(suffix) <= maxIdentifier {
			return stem + suffix
		}
		return stem[:maxIdentifier-len(suffix)-len(tail)] + tail + suffix
	}
	return fit("_db"), fit("_user")
}

func compatible(asked, running string) bool {
	if len(running) > 11 || !versionRE.MatchString(running) || !strings.Contains(running, ".") {
		return false
	}
	return asked == "" || len(asked) <= 11 && versionRE.MatchString(asked) &&
		(running == asked || strings.HasPrefix(running, asked+"."))
}

type selection struct {
	plan     Plan
	role     Role
	attached bool
}

func inspect(q Request, i Inventory) (selection, error) {
	if !validID(q.Owner.ProjectID) || !validID(q.Owner.EnvironmentID) || !validID(q.Owner.AppID) ||
		len(q.Domain) > 253 || !domainRE.MatchString(q.Domain) {
		return selection{}, ErrInvalid
	}
	if !i.Administrator || i.Owner != q.Owner || i.Domain != q.Domain {
		return selection{}, ErrOwnership
	}
	if !i.Complete || i.Roles == nil || i.Databases == nil || i.Records == nil ||
		len(i.Roles) > 1 || len(i.Databases) > 1 || len(i.Records) > 1 {
		return selection{}, ErrInventory
	}
	if i.Engine != PostgreSQL || !i.Installed || !i.Running {
		return selection{}, ErrUnavailable
	}
	if !compatible(q.Version, i.Version) {
		return selection{}, ErrVersion
	}
	db, user := identifiers(q.Domain)
	if strings.HasPrefix(user, "pg_") {
		return selection{}, ErrInvalid
	}
	var role Role
	if len(i.Roles) == 1 {
		role = i.Roles[0]
		if role.Name != user || (!role.OwnerRecorded && role.OwnerDomain != "") {
			return selection{}, ErrInventory
		}
		if role.Scope != q.Owner || role.Elevated || role.LinkedElsewhere || (role.OwnerRecorded && role.OwnerDomain != q.Domain) {
			return selection{}, ErrOwnership
		}
		// A pre-creation retry may reuse staged material only with its marker.
		if !role.MaterialRecorded || (!role.Exists && !role.OwnerRecorded) {
			return selection{}, ErrInventory
		}
	}
	attached := false
	if len(i.Records) == 1 {
		row := i.Records[0]
		if row.Name != db || row.Username != user || row.Owner.ProjectID != q.Owner.ProjectID ||
			row.Owner.EnvironmentID != q.Owner.EnvironmentID || (row.Owner.AppID != 0 && row.Owner.AppID != q.Owner.AppID) {
			return selection{}, ErrOwnership
		}
		attached = row.Owner.AppID == q.Owner.AppID
		if !role.OwnerRecorded && !(attached && role.Exists) {
			return selection{}, ErrOwnership
		}
	}
	// A linked row can prove ownership for a legacy role without a marker.
	if role.Exists && !role.OwnerRecorded && !attached {
		return selection{}, ErrOwnership
	}
	if len(i.Databases) == 1 {
		live := i.Databases[0]
		if len(i.Records) == 0 || live.Name != db || live.OwnerRole != user || !role.Exists {
			return selection{}, ErrOwnership
		}
	}
	return selection{plan: Plan{
		PreviewOnly: true, Owner: q.Owner, Domain: q.Domain, Engine: PostgreSQL,
		Version: q.Version, RunningVersion: i.Version, Database: db, Username: user,
		DatabaseExists: len(i.Databases) == 1, RoleExists: role.Exists,
	}, role: role, attached: attached}, nil
}

// PreviewProvision describes the deployer's idempotent account/database path.
// No link, environment edit, restart or live grant is performed.
func PreviewProvision(q Request, i Inventory) (Plan, error) {
	s, err := inspect(q, i)
	if err != nil {
		return Plan{}, err
	}
	p := s.plan
	p.EnvVars = []string{"DATABASE_URL"}
	if !s.role.Exists {
		step := StageRoleMaterial
		if s.role.MaterialRecorded {
			step = RestageRoleMaterial
		}
		p.Writes = append(p.Writes, step)
	}
	if !s.role.OwnerRecorded {
		p.Writes = append(p.Writes, RecordRoleOwner)
	}
	if len(i.Records) == 0 {
		p.Writes = append(p.Writes, TrackDatabase)
	} else if !s.attached {
		p.Writes = append(p.Writes, AttachRecord)
	}
	if !s.role.Exists {
		p.Writes = append(p.Writes, CreateRole)
	}
	if !p.DatabaseExists {
		p.Writes = append(p.Writes, CreateOwnedDatabase)
	}
	p.Writes = append(p.Writes, GrantAccess)
	return p, nil
}
