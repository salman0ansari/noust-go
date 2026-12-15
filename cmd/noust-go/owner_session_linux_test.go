// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo && (amd64 || arm64)

package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/accessgo"
	"github.com/salman0ansari/noust-go/internal/accesssnapshot"
	"github.com/salman0ansari/noust-go/internal/ownerschema"
	ss "github.com/salman0ansari/noust-go/internal/scopesession"
	"github.com/salman0ansari/noust-go/internal/staticschema"
)

// Compare only the public seeded metadata. Never copy a subject, grant,
// credential or session from one store into the other.
type seedRole struct {
	name, kind, permissions string
	edited                  int
}

func catalogue(t *testing.T, ctx context.Context, dsn string, mode int) []seedRole {
	t.Helper()
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if mode != 0 {
		if dsn != ":memory:" {
			t.Fatal("not disposable")
		}
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON; PRAGMA temp_store=MEMORY"); err != nil {
			t.Fatal(err)
		}
		var scope ownerschema.Result
		var wantTables int
		switch mode {
		case ownerschema.ApplicationID:
			wantTables = 11
			scope, err = ownerschema.Bootstrap(ctx, conn)
		case staticschema.ApplicationID:
			wantTables = 16
			var result staticschema.Result
			result, err = staticschema.Bootstrap(ctx, conn)
			scope = ownerschema.Result(result)
		default:
			t.Fatal("unsupported fixture")
		}
		if err != nil || !scope.Partial || scope.SourceVersion != 18 {
			t.Fatal("expected partial source projection")
		}
		var tables, grants, marker, hierarchy int
		if conn.QueryRowContext(ctx, "PRAGMA application_id").Scan(&marker) != nil || marker != mode ||
			conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&tables) != nil || tables != wantTables ||
			conn.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM schema_version)
                +(SELECT count(*) FROM accounts)+(SELECT count(*) FROM account_roles)
                +(SELECT count(*) FROM access_bindings)+(SELECT count(*) FROM team_members)
                +(SELECT count(*) FROM account_active_team)`).Scan(&grants) != nil || grants != 0 ||
			conn.QueryRowContext(ctx, `SELECT count(*) FROM teams t
                JOIN projects p ON p.team_id=t.id JOIN environments e ON e.project_id=p.id
                WHERE t.id=? AND p.id=? AND e.id=? AND t.slug='default' AND p.slug='default' AND e.slug='production'`,
				scope.TeamID, scope.ProjectID, scope.EnvironmentID).Scan(&hierarchy) != nil || hierarchy != 1 {
			t.Fatal("wrong partial schema, assignment, ledger or owner chain")
		}
	} else {
		var readOnly int
		if conn.QueryRowContext(ctx, "PRAGMA query_only").Scan(&readOnly) != nil || readOnly != 1 {
			t.Fatal("policy fixture not read-only")
		}
	}
	rows, err := conn.QueryContext(ctx, "SELECT name,kind,permissions,edited FROM roles WHERE kind IN ('seeded','protected') ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []seedRole
	for rows.Next() {
		var role seedRole
		if rows.Scan(&role.name, &role.kind, &role.permissions, &role.edited) != nil || role.edited != 0 {
			t.Fatal("unexpected role metadata")
		}
		out = append(out, role)
	}
	if rows.Err() != nil || len(out) != 6 {
		t.Fatal("incomplete seed catalogue")
	}
	return out
}

func TestOwnerSessionLab(t *testing.T) {
	ctx := context.Background()
	q := recoveryPolicyFixture(t, t.TempDir())
	path := filepath.Join(q.Root, accesssnapshot.Filename)
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1&_query_only=1"}
	policyRoles := catalogue(t, ctx, uri.String(), 0)
	for _, marker := range []int{ownerschema.ApplicationID, staticschema.ApplicationID} {
		if !slices.Equal(catalogue(t, ctx, ":memory:", marker), policyRoles) {
			t.Fatal("catalogue drift")
		}
	}

	// The in-memory projections are now gone. Only the separately pinned,
	// explicitly synthetic policy graph can grant anything in this test.
	b := ss.Binding{Request: q, Permission: accessgo.AppsDeploy}
	limits := ss.Limits{Window: time.Hour, Idle: 30 * time.Minute, Absolute: 2 * time.Hour, Capacity: 2}
	dir := filepath.Join(t.TempDir(), "metadata")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	denied := b
	for _, id := range []int64{101, 103} {
		denied.Request.AccountID = id
		if d, err := ss.CreateDurable(ctx, dir, denied, limits); d != nil || err != ss.ErrDenied {
			t.Fatal("unauthorized metadata store")
		}
	}
	if e, err := os.ReadDir(dir); err != nil || len(e) != 0 || !recoveryAllowed(ctx, q) {
		t.Fatal("unexpected fixture policy or writes on denial")
	}
	d, err := ss.CreateDurable(ctx, dir, b, limits)
	if err != nil {
		t.Fatal("operator metadata unavailable")
	}
	first, err := d.Issue(ctx)
	if err != nil {
		t.Fatal("first family unavailable")
	}
	stale := d.Revision()
	second, err := d.Issue(ctx)
	if err != nil || d.Use(ctx, first, denied) != ss.ErrDenied {
		t.Fatal("binding check")
	}
	for _, x := range []any{d, b, first, second} {
		if p, err := json.Marshal(x); err != nil || string(p) != "null" {
			t.Fatal("session representation leaked")
		}
	}
	reopen := func() {
		t.Helper()
		// Even a denial or a successful open can advance the revision.
		// The caller retains its pin and opaque handles in memory only.
		pin := d.Revision()
		if d.Close() != nil || d.Use(ctx, second, b) != ss.ErrDenied {
			t.Fatal("closed handle accepted")
		}
		if bad, e := ss.OpenDurable(ctx, dir, b, limits, stale); e != ss.ErrDenied || bad != nil {
			t.Fatal("stale checkpoint accepted")
		}
		d, err = ss.OpenDurable(ctx, dir, b, limits, pin)
		if err != nil {
			t.Fatal("latest checkpoint refused")
		}
	}
	reopen()
	if d.Use(ctx, first, b) != nil || d.Use(ctx, second, b) != nil || d.Revoke(first) != nil {
		t.Fatal("restore or selective revocation failed")
	}
	reopen()
	if d.Use(ctx, first, b) != ss.ErrDenied || d.Use(ctx, second, b) != nil || d.RevokeAll() != nil {
		t.Fatal("selective revocation did not survive reopen")
	}
	reopen()
	if d.Use(ctx, first, b) != ss.ErrDenied || d.Use(ctx, second, b) != ss.ErrDenied || d.Close() != nil {
		t.Fatal("revocation for this store did not survive reopen")
	}
	data, err := os.ReadFile(path)
	if err != nil || sha256.Sum256(data) != q.SHA256 {
		t.Fatal("policy fixture changed")
	}
}
