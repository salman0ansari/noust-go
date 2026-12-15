// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"fmt"
	"os"
	"slices"
	"syscall"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/appshape"
	"github.com/salman0ansari/noust-go/internal/projectshape"
	"github.com/salman0ansari/noust-go/internal/state"
)

const demoAppID = 0x4e444d31
const demoMark = "organization-demo-v1\n"

//go:embed demo.sql
var demoSQL string

// A demo is not an imported copy with a toggle. Its original bytes are
// regenerated from fixed SQL and the identities of all three directories.
// Only the trusted operator may control these files; this is not a
// cryptographic signature or a defense against a malicious same-UID writer.
type demoLineage struct {
	static                    bool
	identity, digest, catalog string
	image                     []byte
	history                   map[string]demoRevision
}

const demoCatalog = `SELECT json_group_array(json_array(type,name,tbl_name,sql))
	FROM (SELECT type,name,tbl_name,sql FROM main.sqlite_schema ORDER BY type,name)`

func demoFor(ctx context.Context, identity string) (*demoLineage, error) {
	return demoForProfile(ctx, identity, false)
}
func demoForProfile(ctx context.Context, identity string, static bool) (*demoLineage, error) {
	seed := demoSQL
	if static {
		seed = staticDemoSQL
	}
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return nil, errDemo
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, errDemo
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY; PRAGMA foreign_keys=ON;"+seed); err != nil {
		return nil, errDemo
	}
	if _, err = conn.ExecContext(ctx, "INSERT INTO demo_binding (id,identity) VALUES(1,?)", identity); err != nil {
		return nil, errDemo
	}
	d := &demoLineage{static: static, identity: identity, history: make(map[string]demoRevision)}
	if conn.QueryRowContext(ctx, demoCatalog).Scan(&d.catalog) != nil {
		return nil, errDemo
	}
	err = conn.Raw(func(driver any) error {
		c, ok := driver.(*sqlite3.SQLiteConn)
		if !ok {
			return errDemo
		}
		var e error
		d.image, e = c.Serialize("main")
		return e
	})
	if err != nil || len(d.image) == 0 || len(d.image) > 1<<20 {
		return nil, errDemo
	}
	d.digest = fmt.Sprintf("%x", sha256.Sum256(d.image))
	return d, nil
}

func (d *demoLineage) seed(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return errPublish
	}
	if _, err := f.Write(d.image); err != nil || f.Sync() != nil {
		f.Close()
		return errPublish
	}
	return f.Close()
}

// Reject orphaned or transplanted rows before a generated ID could attach
// them to a new owner. The exact catalogue above excludes all extra tables,
// triggers and views, including role bindings with polymorphic scope IDs.
// CHECK(0) tables must still be empty, even if a tool bypassed constraints.
const demoInventory = `SELECT
 (SELECT identity FROM demo_binding WHERE id=1)=?1
 AND (SELECT count(*) FROM demo_binding)=1
 AND (SELECT count(*) FROM schema_version)=1
 AND EXISTS(SELECT 1 FROM schema_version WHERE version=18)
 AND (?2 OR NOT EXISTS(SELECT 1 FROM apps))
 AND NOT EXISTS(SELECT 1 FROM services)
 AND NOT EXISTS(SELECT 1 FROM app_tags)
 AND NOT EXISTS(SELECT 1 FROM deployments)
 AND (SELECT count(*) FROM teams)=2
 AND EXISTS(SELECT 1 FROM teams WHERE id=1 AND slug='default' AND name='Default' AND created_at=100.25 AND created_by IS NULL)
 AND EXISTS(SELECT 1 FROM teams WHERE id=2 AND slug='east' AND name='East' AND created_at=101.5 AND created_by IS NULL)
 AND EXISTS(SELECT 1 FROM projects WHERE id=10 AND team_id=1 AND slug='default')
 AND EXISTS(SELECT 1 FROM projects WHERE id=11 AND team_id=1 AND slug='shop')
 AND EXISTS(SELECT 1 FROM projects WHERE id=12 AND team_id=2 AND slug='shop')
 AND EXISTS(SELECT 1 FROM environments WHERE id=20 AND project_id=10 AND slug='production')
 AND EXISTS(SELECT 1 FROM environments WHERE id=21 AND project_id=11 AND slug='production')
 AND EXISTS(SELECT 1 FROM environments WHERE id=22 AND project_id=12 AND slug='production')
 AND NOT EXISTS(SELECT 1 FROM projects p LEFT JOIN environments e
   ON e.project_id=p.id AND e.slug='production'
   WHERE e.id IS NULL OR (p.id>12 AND e.created_at IS NOT p.created_at))
 AND (SELECT count(*) FROM sqlite_sequence)=CASE WHEN ?2 AND EXISTS(SELECT 1 FROM apps) THEN 5 ELSE 3 END
 AND (SELECT seq FROM sqlite_sequence WHERE name='teams')=2
 AND (SELECT seq FROM sqlite_sequence WHERE name='projects')=(SELECT max(id) FROM projects)
 AND (SELECT seq FROM sqlite_sequence WHERE name='environments')=(SELECT max(id) FROM environments)`

func (d *demoLineage) verify(ctx context.Context, path, sha string) error {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 || !noSidecars(path) {
		return errDemo
	}
	db := sqlite(path, "mode=ro&immutable=1&_query_only=1")
	if db == nil {
		return errDemo
	}
	defer db.Close()
	if _, err = db.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY"); err != nil {
		return errDemo
	}
	expectedID := demoAppID
	if d.static {
		expectedID = state.StaticDemoID
	}
	var appID int
	var catalog string
	var ok bool
	if db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&appID) != nil || appID != expectedID ||
		db.QueryRowContext(ctx, demoCatalog).Scan(&catalog) != nil || catalog != d.catalog ||
		db.QueryRowContext(ctx, demoInventory, d.identity, d.static).Scan(&ok) != nil || !ok ||
		db.QueryRowContext(ctx, "PRAGMA foreign_key_check").Scan() != sql.ErrNoRows {
		return errDemo
	}
	var revision demoRevision
	if db.QueryRowContext(ctx, "SELECT parent_sha FROM main.demo_binding WHERE id=1 AND typeof(parent_sha)='text'").Scan(&revision.parent) != nil {
		return errDemo
	}
	if err := verifyDemoOwners(ctx, db, &revision); err != nil {
		return err
	}
	if d.static {
		if err := verifyStatic(ctx, db, &revision); err != nil {
			return err
		}
	}
	d.history[sha] = revision
	return nil
}

type demoOwner struct {
	id, owner  int64
	slug, name string
	at         float64
}

type demoRevision struct {
	apps                   []appshape.Record
	parent                 string
	projects, environments []demoOwner
}

// At most one new project and one new environment can be introduced per
// generation. Neither ID sequence may have gaps. Display names may change.
func verifyDemoOwners(ctx context.Context, db *sql.DB, v *demoRevision) error {
	for _, item := range []struct {
		first int64
		query string
		rows  *[]demoOwner
	}{
		{10, `SELECT id,team_id,slug,name,created_at,created_by,
            typeof(team_id)='integer' AND typeof(slug)='text' AND typeof(name)='text' AND typeof(created_at)='real'
            AND typeof(created_by) IN ('text','null') FROM projects ORDER BY id`, &v.projects},
		{20, `SELECT id,project_id,slug,name,created_at,created_by,
            typeof(project_id)='integer' AND typeof(slug)='text' AND typeof(name)='text' AND typeof(created_at)='real'
            AND typeof(created_by) IN ('text','null') FROM environments ORDER BY id`, &v.environments},
	} {
		rows, err := db.QueryContext(ctx, item.query)
		if err != nil {
			return errDemo
		}
		expected := item.first
		for rows.Next() {
			var r demoOwner
			var actor sql.NullString
			var valid bool
			if rows.Scan(&r.id, &r.owner, &r.slug, &r.name, &r.at, &actor, &valid) != nil || !valid || r.id != expected ||
				r.id >= item.first+3+maxBackups-1 || r.at <= 0 || r.at > 1e11 ||
				(r.id < item.first+3 && actor.Valid) || (r.id >= item.first+3 && actor.String != "cli") ||
				!ownerSlug.MatchString(r.slug) || !demoDisplayName(r.name) {
				rows.Close()
				return errDemo
			}
			*item.rows = append(*item.rows, r)
			expected++
		}
		if rows.Close() != nil || rows.Err() != nil {
			return errDemo
		}
	}
	return nil
}

// Each child must have exactly one typed transition: an owner rename,
// one environment, one project with its Production label, or one static
// registration and its primary. Older entries cannot silently move.
func (v demoRevision) follows(old demoRevision) bool {
	if !slices.Equal(old.apps, v.apps) {
		return len(v.apps) == len(old.apps)+1 && slices.Equal(old.apps, v.apps[:len(old.apps)]) &&
			slices.Equal(old.projects, v.projects) && slices.Equal(old.environments, v.environments)
	}
	projects := len(v.projects) - len(old.projects)
	envs := len(v.environments) - len(old.environments)
	if projects < 0 || envs < 0 || projects > 1 || envs > 1 {
		return false
	}
	renames := 0
	compatible := func(a, b []demoOwner) bool {
		for i, r := range a {
			if r.name != b[i].name {
				renames++
				r.name = b[i].name
			}
			if r != b[i] {
				return false
			}
		}
		return true
	}
	if !compatible(old.projects, v.projects) || !compatible(old.environments, v.environments) {
		return false
	}
	switch {
	case projects == 0 && envs == 0:
		return renames == 1
	case envs != 1 || renames != 0:
		return false
	case projects == 0:
		return true
	default:
		p, e := v.projects[len(old.projects)], v.environments[len(old.environments)]
		return p.id == e.owner && p.at == e.at && e.slug == projectshape.ProductionSlug && e.name == projectshape.ProductionName
	}
}

// Every retained branch, including an inactive rollback choice, must
// descend from the regenerated seed. A rollback selects existing bytes;
// a subsequent edit can legitimately start a second branch at that pin.
func (d *demoLineage) validHistory() bool {
	if seed, ok := d.history[d.digest]; !ok || seed.parent != "" {
		return false
	}
	for sha, revision := range d.history {
		if sha == d.digest {
			continue
		}
		parent, ok := d.history[revision.parent]
		if !ok || !revision.follows(parent) {
			return false
		}
		for hops := 0; sha != d.digest; hops++ {
			if hops >= len(d.history) {
				return false
			}
			sha = d.history[sha].parent
		}
	}
	return true
}
