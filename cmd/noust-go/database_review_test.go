// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/salman0ansari/noust-go/internal/accessgo"
	db "github.com/salman0ansari/noust-go/internal/dbplan"
	"github.com/salman0ansari/noust-go/internal/manifest"
)

// No imported manifest, account, database, dump or web request can supply the
// lab's ground truth. The compiled policy is a placement check, not a login.
func databaseFixturePolicy(t *testing.T, scope accessgo.Scope, role string) accessgo.Policy {
	t.Helper()
	hierarchy := accessgo.Hierarchy{Teams: []int64{1, 2}, ProjectTeam: map[int64]int64{11: 1, 21: 2},
		EnvironmentProject: map[int64]int64{111: 11, 112: 11, 211: 21}}
	roles := []accessgo.Role{
		{Name: "viewer", Kind: "seeded"},
		{Name: "db-reviewer", Kind: "custom", Stored: []accessgo.Permission{
			accessgo.DatabasesManage, accessgo.DatabasesRead, accessgo.DatabasesWrite, accessgo.Self,
		}},
	}
	account := accessgo.Account{ID: 61, Status: "active", Roles: []string{"viewer"},
		Bindings: []accessgo.Binding{{AccountID: 61, Scope: scope, Role: role}}}
	policy, err := accessgo.Compile(account, roles, hierarchy)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestDatabaseReview(t *testing.T) {
	const (
		domain   = "worker.example.test"
		database = "worker_example_test_db"
		username = "worker_example_test_user"
	)
	// This mapping and the administrator prerequisite come from independent
	// test facts, never from an action summary or caller permission flags.
	owner := db.Owner{ProjectID: 11, EnvironmentID: 111, AppID: 1002}
	scope := accessgo.Scope{Kind: accessgo.Environment, ID: owner.EnvironmentID}
	reviewer := databaseFixturePolicy(t, scope, "db-reviewer")
	viewer := databaseFixturePolicy(t, scope, "viewer")
	peer := databaseFixturePolicy(t, accessgo.Scope{Kind: accessgo.Environment, ID: 112}, "db-reviewer")
	other := databaseFixturePolicy(t, accessgo.Scope{Kind: accessgo.Environment, ID: 211}, "db-reviewer")
	request := db.Request{Owner: owner, Domain: domain, Version: "17"}
	allowed := func(p accessgo.Policy, q db.Request) bool {
		return q.Owner == owner && q.Domain == domain && p.Can(scope, accessgo.DatabasesRead) &&
			p.Can(scope, accessgo.DatabasesWrite) && p.Can(scope, accessgo.DatabasesManage)
	}
	wrongApp := request
	wrongApp.Owner.AppID++
	if !allowed(reviewer, request) || reviewer.CanInstance(accessgo.DatabasesManage) ||
		allowed(viewer, request) || allowed(peer, request) || allowed(other, request) || allowed(reviewer, wrongApp) {
		t.Fatal("unexpected database review scope")
	}

	yamlDoc, err := manifest.ParseYAML([]byte(`version: 1
applications:
  - domain: worker.example.test
    type: python
    team: one
    project: first
    environment: a
    databases:
      - engine: postgresql
`))
	if err != nil {
		t.Fatal(err)
	}
	jsonDoc, err := manifest.ParseJSON([]byte(`{"version":1,"applications":[{"domain":"worker.example.test","type":"python","team":"one","project":"first","environment":"a","databases":[{"engine":"postgresql"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	app := manifest.App{Type: "python", Team: "one", Project: "first", Environment: "a", Databases: []manifest.Database{}}
	inv := manifest.Inventory{Local: &manifest.Group{Teams: map[string]bool{"one": true},
		Projects: map[string][]string{"one/first": {"a", "b"}}, Applications: map[string]manifest.App{domain: app}}}
	compare := func() manifest.Plan {
		t.Helper()
		a, errA := yamlDoc.Preview(inv)
		b, errB := jsonDoc.Preview(inv)
		if errA != nil || errB != nil || !reflect.DeepEqual(a, b) || len(a.Warnings) != 0 || len(a.Unmanaged) != 0 {
			t.Fatal("manifest formats disagree on a trusted existing application")
		}
		return a
	}
	intent := compare()
	if len(intent.Actions) != 1 || intent.Actions[0].Kind != "app.database" || intent.Actions[0].Target != request.Domain ||
		intent.Actions[0].Unverified || intent.Actions[0].Server != "" {
		t.Fatal("expected one local database intent")
	}
	// The fixture has an existing non-static app and a running engine.
	// A manifest intent must never install an engine or choose an owner.
	fresh := db.Inventory{Owner: owner, Domain: domain, Administrator: true, Complete: true,
		Engine: db.PostgreSQL, Installed: true, Running: true, Version: "17.2",
		Roles: []db.Role{}, Records: []db.Record{}, Databases: []db.Database{}}
	provision, err := db.PreviewProvision(request, fresh)
	if err != nil || !provision.PreviewOnly || provision.Domain != domain || provision.Owner != owner ||
		provision.Database != database || provision.Username != username ||
		!slices.Equal(provision.EnvVars, []string{"DATABASE_URL"}) ||
		!slices.Equal(provision.Writes, []db.Mutation{db.StageRoleMaterial, db.RecordRoleOwner, db.TrackDatabase, db.CreateRole, db.CreateOwnedDatabase, db.GrantAccess}) {
		t.Fatal("unexpected changes for a verified empty inventory")
	}
	notAdmin := fresh
	notAdmin.Administrator = false
	if _, err := db.PreviewProvision(request, notAdmin); err != db.ErrOwnership {
		t.Fatal("a scoped policy substituted for administrator evidence")
	}
	// Supply a second known recording. No database or role was created.
	linked := fresh
	linked.Roles = []db.Role{{Name: username, Exists: true, Scope: owner, OwnerDomain: domain, OwnerRecorded: true, MaterialRecorded: true}}
	linked.Records = []db.Record{{Name: database, Username: username, Owner: owner}}
	linked.Databases = []db.Database{{Name: database, OwnerRole: username}}
	retry, err := db.PreviewProvision(request, linked)
	if err != nil || !slices.Equal(retry.Writes, []db.Mutation{db.GrantAccess}) {
		t.Fatal("retry planned a duplicate resource")
	}
	app.Databases = []manifest.Database{{Engine: linked.Engine, Name: linked.Records[0].Name}}
	inv.Local.Applications[domain] = app
	if reconciled := compare(); !reconciled.Empty || len(reconciled.Actions) != 0 {
		t.Fatal("already linked database still requested")
	}

	// This is detached evidence, not a supplied dump or a test of PostgreSQL.
	const firstCopy = database + "_restored_20240229"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("synthetic evidence")))
	evidence := db.Dump{ID: 78, Owner: owner, Domain: domain, Database: database, Engine: db.PostgreSQL, Version: "17.2",
		Stamp: "20240229_235959", Verified: true, RestoreTested: true, SHA256: digest, ObservedSHA256: digest,
		Bytes: 4096, ObservedBytes: 4096, ExpandedBytes: 8192, ScratchFreeBytes: db.ScratchHeadroom + 8192,
		NamesComplete: true, Occupied: []string{firstCopy}}
	if !allowed(reviewer, request) {
		t.Fatal("fixture decision changed")
	}
	// The upstream scratch guard rejects equality as well as a shortfall.
	if _, err := db.PreviewRestoreCopy(request, linked, evidence); err != db.ErrCapacity {
		t.Fatal("accepted a copy with no margin above required headroom")
	}
	evidence.ScratchFreeBytes++
	review, err := db.PreviewRestoreCopy(request, linked, evidence)
	if err != nil || !review.PreviewOnly || review.Copy == nil || review.Database != database ||
		review.Copy.Name != firstCopy+"_2" || !review.Copy.Isolated || !review.Copy.Detached ||
		review.Copy.ProjectID != owner.ProjectID || review.Copy.EnvironmentID != owner.EnvironmentID ||
		!slices.Equal(review.Writes, []db.Mutation{db.CreateCopy, db.LoadIsolated, db.TrackDetachedCopy}) {
		t.Fatal("expected a fresh, detached same-scope copy")
	}
	evidence.Occupied = append(evidence.Occupied, review.Copy.Name)
	replanned, err := db.PreviewRestoreCopy(request, linked, evidence)
	if err != nil || replanned.Copy == nil || replanned.Copy.Name != firstCopy+"_3" {
		t.Fatal("a review reserved a name or ignored a new collision")
	}
	mismatched := evidence
	mismatched.Owner.EnvironmentID = 112
	if _, err := db.PreviewRestoreCopy(request, linked, mismatched); err != db.ErrOwnership {
		t.Fatal("accepted a different environment")
	}
	mismatched = evidence
	mismatched.ObservedSHA256 = ""
	if _, err := db.PreviewRestoreCopy(request, linked, mismatched); err != db.ErrDump {
		t.Fatal("accepted unverified evidence")
	}
}
