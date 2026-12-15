// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package teamrolefixture rehearses narrowly scoped role changes in a closed
// synthetic roster. It does not authenticate accounts or write live grants.
package teamrolefixture

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode"

	"github.com/salman0ansari/noust-go/internal/accessgo"
)

const (
	Schema     = "noust-team-role-fixture/v1"
	maxChanges = 48

	Upsert = "upsert"
	Set    = "set"
	Remove = "remove"
)

var (
	ErrInput    = errors.New("expected an exact synthetic team role request")
	ErrFixture  = errors.New("private team role fixture unavailable, busy or inconsistent")
	ErrRevision = errors.New("expected the independently retained current roster revision")
	ErrReview   = errors.New("expected a freshly approved review of the exact roster change")
	ErrDenied   = errors.New("this synthetic membership change is refused")
	hex256      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func ValidDigest(pin string) bool { return hex256.MatchString(pin) }

func commitDigest(label string, value any) string {
	b, _ := json.Marshal(value)
	sum := sha256.Sum256(append([]byte(label+"\x00"), b...))
	return hex.EncodeToString(sum[:])
}

type Change struct {
	Actor     int64  `json:"actor_id"`
	Team      int64  `json:"team_id"`
	Account   int64  `json:"account_id"`
	Operation string `json:"operation"`
	Role      string `json:"role"`
}

func roleOK(s string) bool {
	switch s {
	case "viewer", "operator", "admin", "owner":
		return true
	}
	return false
}

func (c Change) normalized() (Change, error) {
	if c.Actor < 1 || c.Actor > 1_000_000 || c.Team < 1 || c.Team > 1_000_000 ||
		c.Account < 1 || c.Account > 1_000_000 || len(c.Role) > 32 {
		return Change{}, ErrInput
	}
	trimmed := strings.TrimFunc(c.Role, func(r rune) bool {
		return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f
	})
	for _, r := range trimmed {
		if r > 127 {
			return Change{}, ErrInput // the four normalized names are ASCII
		}
	}
	c.Role = strings.ToLower(trimmed)
	switch c.Operation {
	case Upsert, Set:
		if !roleOK(c.Role) {
			return Change{}, ErrInput
		}
	case Remove:
		if c.Role != "" {
			return Change{}, ErrInput
		}
	default:
		return Change{}, ErrInput
	}
	return c, nil
}

type seat struct{ team, account int64 }

type roster struct {
	members map[seat]string
	active  map[int64]int64
}

type actorSpec struct {
	status string
	roles  []string
	edge   int64 // optional environment-only operator assignment
}

func account(id int64) (actorSpec, bool) {
	switch id {
	case 1, 2, 3:
		return actorSpec{"active", []string{"viewer"}, 0}, true
	case 4:
		return actorSpec{"active", []string{"admin"}, 0}, true
	case 5:
		return actorSpec{"active", []string{"auditor"}, 0}, true
	case 6:
		return actorSpec{"disabled", []string{"viewer"}, 0}, true
	case 7:
		return actorSpec{"active", []string{"viewer", "security"}, 0}, true
	case 8:
		return actorSpec{"active", []string{"viewer"}, 111}, true
	case 9:
		return actorSpec{"active", []string{"viewer"}, 0}, true
	default:
		return actorSpec{}, false
	}
}

func seededRoster() roster {
	return roster{
		members: map[seat]string{
			{1, 1}: "owner", {2, 1}: "viewer",
			{1, 2}: "viewer", {2, 3}: "owner",
			{1, 6}: "owner", // a disabled row cannot keep a team governable
		},
		active: map[int64]int64{1: 2, 2: 1, 3: 2},
	}
}

func environment(team int64) (int64, bool) {
	switch team {
	case 1:
		return 111, true
	case 2:
		return 211, true
	}
	return 0, false
}

func instanceOnly(a actorSpec) bool {
	for _, role := range a.roles {
		if role == "security" || role == "auditor" {
			return true
		}
	}
	return false
}

func checkedPolicy(r roster, id int64) (accessgo.Policy, error) {
	spec, ok := account(id)
	if !ok {
		return accessgo.Policy{}, ErrDenied
	}
	if spec.status != "active" {
		return accessgo.Policy{}, ErrDenied
	}
	a := accessgo.Account{ID: id, Status: spec.status, Roles: spec.roles, Memberships: map[int64]string{}}
	for s, role := range r.members {
		known, present := account(s.account)
		if _, team := environment(s.team); !team || !present || !roleOK(role) || instanceOnly(known) {
			return accessgo.Policy{}, ErrFixture
		}
		if s.account == id {
			a.Memberships[s.team] = role
		}
	}
	if spec.edge != 0 {
		a.Bindings = []accessgo.Binding{{AccountID: id,
			Scope: accessgo.Scope{Kind: accessgo.Environment, ID: spec.edge}, Role: "operator"}}
	}
	return accessgo.Compile(a, []accessgo.Role{
		{Name: "viewer", Kind: "seeded"}, {Name: "admin", Kind: "seeded"},
		{Name: "auditor", Kind: "seeded"}, {Name: "security", Kind: "seeded"},
	}, accessgo.Hierarchy{
		Teams: []int64{1, 2}, ProjectTeam: map[int64]int64{11: 1, 21: 2},
		EnvironmentProject: map[int64]int64{111: 11, 211: 21},
	})
}

// AccessObservation records fixed project/application-placement permissions
// for a synthetic account at its known fixture environment, not claims
// decoded from credentials or a production access check.
type AccessObservation struct {
	TeamRole     string `json:"team_role"`
	ActiveTeam   int64  `json:"active_team_id"`
	TeamRead     bool   `json:"team_read"`
	TeamManage   bool   `json:"team_manage"`
	AppRead      bool   `json:"app_read"`
	AppDeploy    bool   `json:"app_deploy"`
	MachineAdmin bool   `json:"instance_machine_manage"`
	FleetAdmin   bool   `json:"instance_fleet_manage"`
}

func observed(r roster, id, team int64) (AccessObservation, error) {
	env, ok := environment(team)
	if !ok {
		return AccessObservation{}, ErrInput
	}
	if _, exists := account(id); !exists {
		return AccessObservation{}, ErrInput
	}
	spot := accessgo.Scope{Kind: accessgo.Team, ID: team}
	app := accessgo.Scope{Kind: accessgo.Environment, ID: env}
	o := AccessObservation{TeamRole: r.members[seat{team, id}], ActiveTeam: r.active[id]}
	p, err := checkedPolicy(r, id)
	if errors.Is(err, ErrDenied) {
		return o, nil // unusable fixture account has no effective grants
	}
	if err != nil {
		return AccessObservation{}, err
	}
	o.TeamRead, o.TeamManage = p.Can(spot, accessgo.TeamsRead), p.Can(spot, accessgo.TeamsManage)
	o.AppRead, o.AppDeploy = p.Can(app, accessgo.AppsRead), p.Can(app, accessgo.AppsDeploy)
	o.MachineAdmin = p.CanInstance(accessgo.ServerManage)
	o.FleetAdmin = p.CanInstance(accessgo.FleetManage)
	return o, nil
}

func (r roster) copy() roster {
	c := roster{members: make(map[seat]string, len(r.members)), active: make(map[int64]int64, len(r.active))}
	for k, v := range r.members {
		c.members[k] = v
	}
	for k, v := range r.active {
		c.active[k] = v
	}
	return c
}

func (r roster) hasOtherUsableOwner(team, except int64) bool {
	for s, role := range r.members {
		if s.team == team && s.account != except && role == "owner" {
			a, exists := account(s.account)
			if exists && a.status == "active" && !instanceOnly(a) {
				return true
			}
		}
	}
	return false
}

type outcome struct {
	why    string
	after  roster
	change bool
	allow  bool
}

func evaluate(r roster, c Change) (outcome, error) {
	p, err := checkedPolicy(r, c.Actor)
	if err != nil && !errors.Is(err, ErrDenied) {
		return outcome{}, err
	}
	if !p.Can(accessgo.Scope{Kind: accessgo.Team, ID: c.Team}, accessgo.TeamsManage) {
		return outcome{why: "not_authorized_at_team"}, nil
	}
	who, exists := account(c.Account)
	if !exists {
		return outcome{why: "member_not_available"}, nil
	}
	rec := seat{c.Team, c.Account}
	old := r.members[rec]
	if (c.Operation == Set || c.Operation == Remove) && old == "" {
		return outcome{why: "member_not_available"}, nil
	}
	if c.Operation != Remove {
		if instanceOnly(who) {
			return outcome{why: "instance_only_account"}, nil
		}
		if who.status != "active" {
			return outcome{why: "target_not_active"}, nil
		}
		if old == c.Role {
			return outcome{why: "unchanged", allow: true, after: r}, nil
		}
	}
	if old == "owner" && c.Role != "owner" && !r.hasOtherUsableOwner(c.Team, c.Account) {
		return outcome{why: "last_usable_team_owner"}, nil
	}
	after := r.copy()
	if c.Operation == Remove {
		delete(after.members, rec)
		if after.active[c.Account] == c.Team {
			delete(after.active, c.Account)
		}
	} else {
		after.members[rec] = c.Role
	}
	return outcome{why: "admitted", allow: true, change: true, after: after}, nil
}

// Revision describes a synthetic roster image. Keep its digest independently
// of the store. It is a freshness checkpoint, not a credential.
type Revision struct {
	Schema     string `json:"schema"`
	Generation int    `json:"generation"`
	SHA256     string `json:"revision_sha256"`
}

type Decision struct {
	Schema  string             `json:"schema"`
	From    Revision           `json:"current_revision"`
	Request Change             `json:"request"`
	Allowed bool               `json:"allowed"`
	Changed bool               `json:"would_change"`
	Reason  string             `json:"reason"`
	Before  *AccessObservation `json:"before,omitempty"`
	After   *AccessObservation `json:"after,omitempty"`
	Next    *Revision          `json:"expected_next_revision,omitempty"`
	SHA256  string             `json:"review_sha256"`
}

func decision(r roster, rev Revision, request Change) (Decision, error) {
	c, err := request.normalized()
	if err != nil {
		return Decision{}, err
	}
	o, err := evaluate(r, c)
	if err != nil {
		return Decision{}, err
	}
	p := Decision{Schema: Schema, From: rev, Request: c, Allowed: o.allow, Changed: o.change, Reason: o.why}
	if o.allow {
		a, err := observed(r, c.Account, c.Team)
		if err != nil {
			return Decision{}, err
		}
		b, err := observed(o.after, c.Account, c.Team)
		if err != nil {
			return Decision{}, err
		}
		if a.MachineAdmin != b.MachineAdmin || a.FleetAdmin != b.FleetAdmin {
			return Decision{}, ErrFixture
		}
		p.Before, p.After = &a, &b
	}
	return p, nil
}
