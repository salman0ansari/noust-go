// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package accessgo

import (
	"regexp"
	"slices"
)

// Permission is an exact 4.3 wire identifier. "public" is not a permission.
type Permission string

const (
	Self             Permission = "self"
	AppsRead         Permission = "apps.read"
	AppsOperate      Permission = "apps.operate"
	AppsDeploy       Permission = "apps.deploy"
	AppsManage       Permission = "apps.manage"
	AppsTerminal     Permission = "apps.terminal"
	SecretsReveal    Permission = "secrets.reveal"
	RootEquivalent   Permission = "root_equivalent"
	ServerRead       Permission = "server.read"
	ServerManage     Permission = "server.manage"
	ServerHostAccess Permission = "server.host_access"
	ServerTerminal   Permission = "server.terminal"
	DockerRead       Permission = "docker.read"
	DockerManage     Permission = "docker.manage"
	DatabasesRead    Permission = "databases.read"
	DatabasesWrite   Permission = "databases.write"
	DatabasesManage  Permission = "databases.manage"
	BackupsRead      Permission = "backups.read"
	BackupsRun       Permission = "backups.run"
	BackupsManage    Permission = "backups.manage"
	BackupsCollect   Permission = "backups.collect"
	FleetRead        Permission = "fleet.read"
	FleetManage      Permission = "fleet.manage"
	SettingsRead     Permission = "settings.read"
	SettingsManage   Permission = "settings.manage"
	SecurityManage   Permission = "security.manage"
	AccountsRead     Permission = "accounts.read"
	AccountsManage   Permission = "accounts.manage"
	AuditRead        Permission = "audit.read"
	AuditManage      Permission = "audit.manage"
	ComplianceRead   Permission = "compliance.read"
	TeamsRead        Permission = "teams.read"
	TeamsManage      Permission = "teams.manage"
	AssistantUse     Permission = "assistant.use"
)

// Masks never cross a storage or network boundary. Unknown names map to zero.
type mask uint64

var bits = func() map[Permission]mask {
	names := [...]Permission{
		Self, AppsRead, AppsOperate, AppsDeploy, AppsManage, AppsTerminal,
		SecretsReveal, RootEquivalent, ServerRead, ServerManage, ServerHostAccess,
		ServerTerminal, DockerRead, DockerManage, DatabasesRead, DatabasesWrite,
		DatabasesManage, BackupsRead, BackupsRun, BackupsManage, BackupsCollect,
		FleetRead, FleetManage, SettingsRead, SettingsManage, SecurityManage,
		AccountsRead, AccountsManage, AuditRead, AuditManage, ComplianceRead,
		TeamsRead, TeamsManage, AssistantUse,
	}
	out := make(map[Permission]mask, len(names))
	for i, name := range names {
		out[name] = 1 << i
	}
	return out
}()

// Permissions returns a new, sorted list of supported names.
func Permissions() []Permission {
	out := make([]Permission, 0, len(bits))
	for name := range bits {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func set(names ...Permission) mask {
	var out mask
	for _, name := range names {
		out |= bits[name]
	}
	return out
}

// The team roles are fixed. Editing a server role of the same name does
// not edit a membership. A future new permission must be reviewed here.
var (
	allPermissions = set(Permissions()...)
	viewer         = set(Self, AppsRead, ServerRead, DockerRead, DatabasesRead,
		BackupsRead, FleetRead, SettingsRead, TeamsRead)
	operator = viewer | set(AppsOperate, AppsDeploy, BackupsRun, AssistantUse)
	auditor  = viewer | set(AccountsRead, AuditRead, ComplianceRead)
	security = auditor | set(SecurityManage, AccountsManage, AuditManage)
	admin    = operator | security | set(AppsManage, AppsTerminal, ServerTerminal,
		SecretsReveal, RootEquivalent, ServerManage, DockerManage, ServerHostAccess,
		DatabasesWrite, DatabasesManage, BackupsManage, BackupsCollect, FleetManage,
		SettingsManage, TeamsManage)
	tenant = set(Self, AppsRead, AppsOperate, AppsDeploy, AppsManage,
		AppsTerminal, SecretsReveal, DatabasesRead, DatabasesWrite, DatabasesManage,
		BackupsRead, BackupsRun, BackupsManage, TeamsRead)
	team = map[string]mask{
		"viewer": viewer & tenant, "operator": operator & tenant,
		"admin": admin & tenant, "owner": (admin & tenant) | bits[TeamsManage],
	}
	seeded = map[string]mask{
		"viewer": viewer, "operator": operator, "security": security,
		"auditor": auditor, "admin": admin,
	}
	customName = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,38}[a-z0-9]$")
)

// Role is a trusted current catalog row, not a caller-supplied role claim.
// Stored is used only for edited seeds and custom roles.
type Role struct {
	Name   string
	Kind   string // "seeded", "protected" or "custom"
	Edited bool
	Stored []Permission
}

func (r Role) resolve() (mask, bool) {
	shipped, builtin := seeded[r.Name]
	switch r.Kind {
	case "protected":
		if r.Name != "owner" || r.Edited {
			return 0, false
		}
		return allPermissions, true
	case "seeded":
		if !builtin {
			return 0, false
		}
		if !r.Edited {
			return shipped, true
		}
	case "custom":
		if builtin || r.Name == "owner" || !customName.MatchString(r.Name) {
			return 0, false
		}
	default:
		return 0, false
	}
	// RoleManager stores a sorted set containing self and at least one
	// other permission. Reject inconsistent definitions, never repair one.
	var held mask
	for _, p := range r.Stored {
		if bits[p] == 0 || held&bits[p] != 0 {
			return 0, false
		}
		held |= bits[p]
	}
	return held, held&bits[Self] != 0 && held != bits[Self]
}
