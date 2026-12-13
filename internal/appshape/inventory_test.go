// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build cgo

package appshape_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/salman0ansari/noust-go/internal/appshape"
	"github.com/salman0ansari/noust-go/internal/state"
)

// Only this synthetic test setup can write. It takes no database, path,
// source or SQL from a caller. The actual appshape package is pure Go.
func viewerFixture(t *testing.T, ref reference) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_foreign_keys=on"}
	db, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, file := range []string{"../projectshape/testdata/owners.sql", "../projectshape/testdata/seed.sql", "testdata/view.sql"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(string(data)); err != nil {
			t.Fatal(err)
		}
	}
	const lookup = `SELECT t.slug,p.slug,e.slug,t.id,p.id,e.id,p.team_id,e.project_id
		FROM teams t JOIN projects p ON p.team_id=t.id JOIN environments e ON e.project_id=p.id
		WHERE t.slug=? AND p.slug=? AND e.slug=?`
	const insertApp = `INSERT INTO apps(domain,app_type,app_path,source,layout,keep_releases,status,
		project_id,environment_id,is_static,ssl_enabled,zero_downtime,backup_before_update,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	const insertPrimary = `INSERT INTO domains(app_id,domain,kind,enabled,certificate,created_at)
		VALUES(?,?,?,?,?,?)`
	for _, tc := range ref.Created {
		c, err := appshape.Parse(tc.Args)
		if err != nil {
			t.Fatal(err)
		}
		var o appshape.Owner
		err = tx.QueryRow(lookup, c.Team, c.Project, c.Environment).Scan(&o.Team, &o.Project, &o.Environment,
			&o.TeamID, &o.ProjectID, &o.EnvironmentID, &o.ProjectTeamID, &o.EnvironmentProjectID)
		if err != nil || o != tc.Owner {
			t.Fatal("fixture owner differs from Python", err)
		}
		r, err := c.Bind(o)
		if err != nil || r != tc.Record {
			t.Fatal("fixture record differs from Python", err)
		}
		res, err := tx.Exec(insertApp, r.Domain, r.AppType, r.AppPath, r.Source, r.Layout, r.KeepReleases, r.Status,
			r.ProjectID, r.EnvironmentID, r.IsStatic, r.SSLEnabled, r.ZeroDowntime, r.BackupBeforeUpdate, tc.CreatedAt, tc.CreatedAt)
		if err != nil {
			t.Fatal(err)
		}
		id, err := res.LastInsertId()
		if err != nil || id != tc.AppID {
			t.Fatal("application ID differs from Python", err)
		}
		p := r.Primary
		res, err = tx.Exec(insertPrimary, id, p.Domain, p.Kind, p.Enabled, p.Certificate, tc.PrimaryCreatedAt)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := res.LastInsertId(); err != nil || n != tc.PrimaryID {
			t.Fatal("primary ID differs from Python", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClosedStaticInventory(t *testing.T) {
	ctx := context.Background()
	ref := oracle(t)
	path := viewerFixture(t, ref)
	digest := func() [32]byte {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(data)
	}
	before := digest()
	s, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	list, err := s.ListApps(ctx, state.AppFilter{})
	if err != nil || list.Total != len(ref.Order) || len(list.Apps) != len(ref.Order) {
		t.Fatal("unexpected inventory", err)
	}
	for i, domain := range ref.Order {
		if list.Apps[i].Domain != domain {
			t.Fatal("listing order differs from Python")
		}
	}
	for _, tc := range ref.Created {
		r, o := tc.Record, tc.Owner
		// The API status is derived; active and enabled are not inferred
		// from the recorded domain's enabled flag. All live fields stay zero.
		want := state.AppInfo{
			Name: r.Domain, Domain: r.Domain, AppType: r.AppType, Path: r.AppPath,
			IsStatic: r.IsStatic, StoredStatus: r.Status, Status: "static", SSLEnabled: r.SSLEnabled,
			Layout: r.Layout, KeepReleases: r.KeepReleases, BackupBeforeUpdate: r.BackupBeforeUpdate,
			Team: &o.Team, Project: &o.Project, Environment: &o.Environment, Tags: []string{}, BuildCommand: []string{},
		}
		got, err := s.GetApp(ctx, r.Domain)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("unexpected app fields", err)
		}
		filter := state.AppFilter{Team: o.Team, Project: o.Project, Environment: o.Environment}
		page, err := s.ListApps(ctx, filter)
		if err != nil || page.Total != 1 || !reflect.DeepEqual(page.Apps, []state.AppInfo{want}) {
			t.Fatal("app escaped owner filter", err)
		}
		names, err := s.ListDomains(ctx, r.Domain)
		primary := state.DomainRecord{Domain: r.Primary.Domain, Kind: r.Primary.Kind, Enabled: r.Primary.Enabled}
		if err != nil || names.App != r.Domain || !names.Snapshot || names.SynthesizedPrimary ||
			!reflect.DeepEqual(names.Items, []state.DomainRecord{primary}) {
			t.Fatal("stored primary not found", err)
		}
	}
	if s.Close() != nil || before != digest() {
		t.Fatal("snapshot changed during the read")
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1 {
		t.Fatal("unexpected sidecar")
	}
}
