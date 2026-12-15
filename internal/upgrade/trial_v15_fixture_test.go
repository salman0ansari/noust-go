// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"strings"

	"github.com/mattn/go-sqlite3"
)

// V15Report describes one internally generated 13→15 fixture's 15→16
// transition. IndexesAdded counts named indexes, not SQLite auto-indexes.
type V15Report struct {
	From                   int    `json:"from"`
	To                     int    `json:"to"`
	SplitRoles             bool   `json:"split_roles"`
	ApplicationTables      int    `json:"application_tables"`
	TablesAdded            int    `json:"tables_added"`
	IndexesAdded           int    `json:"indexes_added"`
	RoleDefinitions        int    `json:"role_definitions"`
	EditedDefinitions      int    `json:"edited_definitions"`
	Accounts               int    `json:"accounts"`
	Grants                 int    `json:"grants"`
	SourceFingerprint      string `json:"source_fingerprint"`
	DestinationFingerprint string `json:"destination_fingerprint"`
	InMemoryOnly           bool   `json:"in_memory_only"`
}

var (
	//go:embed testdata/v16.sql
	trialCatalogue string
	//go:embed testdata/trial_v15.sql
	trialRoleSeeds string
)

// Independent Python migration trace in testdata/trial_v15.py. Ordered
// catalogue digests include auto-indexes and the internal sequence table.
const (
	trialSourceSHA = "ed5e11897e907341b44b7b87d7421c7b7acbfda21f68ea52b28646725cf3f944"
	trialTargetSHA = "bcd9e4e5dcd207496d0d733b2f63e925458790e20deb0e2a1a66564d09f384db"
	trialPlainSHA  = "ff781fb45ca1b18114325afb2d4ff4d19b9373b400e0530ab554898f4730dd9f"
	trialSplitSHA  = "355755e75b82c1a8b1455dfce14bc6569edfcf5d3b365e9b78903a4a9ed08e44"
)

// RehearseV15 checks only the zero-account migration path reconstructed
// from 7dc982b8. It accepts no snapshot, file, database or role data. It
// simulates both choices of the old roles_split control, never reads local
// policy, never assigns a permission, and does not extend Rehearse's range.
func RehearseV15(ctx context.Context, splitRoles bool) (V15Report, error) {
	if ctx == nil {
		return V15Report{}, ErrMigration
	}
	if err := ctx.Err(); err != nil {
		return V15Report{}, err
	}
	source, err := trialSourceImage(ctx)
	defer clear(source)
	var r V15Report
	if err == nil && standalone(source) {
		err = memory(ctx, func(c *sql.Conn) error {
			if err := load(ctx, c, source); err != nil {
				return err
			}
			var stepErr error
			r, stepErr = trialStep(ctx, c, splitRoles)
			return stepErr
		})
	}
	if ctx.Err() != nil {
		return V15Report{}, ctx.Err()
	}
	if err != nil || r.To != 16 {
		return V15Report{}, ErrMigration
	}
	return r, nil
}

func trialHash(s string) string {
	x := sha256.Sum256([]byte(s))
	return hex.EncodeToString(x[:])
}

// Reuse the exact shared DDL rather than storing a second large fixture.
// The two independent pins below check the catalogue on either side of
// this boundary; simply relabelling a v16 or v18 store would fail.
func trialSourceImage(ctx context.Context) ([]byte, error) {
	if trialHash(trialCatalogue) != "3b5fd67c4f7753e02d4c2bfa2049aacab32bf07da3e9a932f826dd28054d40da" {
		return nil, ErrSchema
	}
	prefix, _, ok := strings.Cut(trialCatalogue, "CREATE TABLE roles (")
	if !ok {
		return nil, ErrSchema
	}
	var image []byte
	err := memory(ctx, func(c *sql.Conn) error {
		if _, err := c.ExecContext(ctx, "BEGIN IMMEDIATE;\n"+prefix+`
			INSERT INTO teams(slug,name,created_at) VALUES ('default','Default',1740000000.125);
			INSERT INTO projects(team_id,slug,name,created_at) VALUES (1,'default','Default',1740000000.125);
			INSERT INTO environments(project_id,slug,name,created_at) VALUES (1,'production','Production',1740000000.125);
			INSERT INTO schema_version(version) VALUES (13),(14),(15);
			COMMIT;`); err != nil {
			return ErrMigration
		}
		return c.Raw(func(raw any) error {
			var err error
			image, err = raw.(*sqlite3.SQLiteConn).Serialize("main")
			return err
		})
	})
	return image, err
}

func trialStep(ctx context.Context, c *sql.Conn, split bool) (V15Report, error) {
	if _, err := c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return V15Report{}, ErrMigration
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = c.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if !trialTransaction(c, true) || !trialStage(ctx, c, 15) {
		return V15Report{}, ErrSchema
	}

	// schema_v16 adds only new tables and indexes. Its shipped data step
	// runs before the ledger insert. No custom or assigned roles exist on
	// this path, so account reconciliation and owner promotion never run.
	_, tail, ok := strings.Cut(trialCatalogue, "CREATE TABLE roles (")
	ddl, stamp := strings.CutSuffix(tail, "INSERT INTO schema_version(version) VALUES(16);\n")
	seeds, splitUpdate, marker := strings.Cut(trialRoleSeeds, "-- split only\n")
	if !ok || !stamp || !marker || trialHash(trialRoleSeeds) != "9fb99939f2abf5a927bf28be6a8ee311192fcf73ed25aa355cde919910d304a5" {
		return V15Report{}, ErrSchema
	}
	want := trialPlainSHA
	if split {
		seeds += splitUpdate
		want = trialSplitSHA
	}
	if _, err := c.ExecContext(ctx, "CREATE TABLE roles ("+ddl+seeds); err != nil {
		return V15Report{}, ErrMigration
	}
	var roleRows string
	r := V15Report{From: 15, To: 16, SplitRoles: split, ApplicationTables: 157, TablesAdded: 15, IndexesAdded: 5,
		SourceFingerprint: trialSourceSHA, DestinationFingerprint: trialTargetSHA, InMemoryOnly: true}
	if c.QueryRowContext(ctx, `SELECT count(*),sum(edited),json_group_array(json_array(name,kind,label,
		description,permissions,edited,base,created_at,created_by,updated_at,updated_by) ORDER BY rowid)
		FROM main.roles`).Scan(&r.RoleDefinitions, &r.EditedDefinitions, &roleRows) != nil || trialHash(roleRows) != want {
		return V15Report{}, ErrMigration
	}
	if _, err := c.ExecContext(ctx, "INSERT INTO main.schema_version(version) VALUES(16)"); err != nil {
		return V15Report{}, ErrMigration
	}
	if !trialStage(ctx, c, 16) || baseline(ctx, c) != nil || ctx.Err() != nil || !trialTransaction(c, true) {
		return V15Report{}, ErrMigration
	}
	if _, err := c.ExecContext(ctx, "COMMIT"); err != nil || !trialTransaction(c, false) {
		return V15Report{}, ErrMigration
	}
	committed = true
	return r, nil
}

func trialTransaction(c *sql.Conn, active bool) bool {
	var match bool
	err := c.Raw(func(dc any) error { match = dc.(*sqlite3.SQLiteConn).AutoCommit() != active; return nil })
	return err == nil && match
}

// Require the exact ordered object inventory before using any of its table
// names. Reject all other data, not only populated account tables. This is
// intentionally narrower than a general upgrade from a 4.0 installation.
func trialStage(ctx context.Context, c *sql.Conn, end int) bool {
	digest, versions := trialSourceSHA, "13,14,15"
	if end == 16 {
		digest, versions = trialTargetSHA, "13,14,15,16"
	} else if end != 15 {
		return false
	}
	rs, err := c.QueryContext(ctx, "SELECT type,name,tbl_name,coalesce(sql,'') FROM main.sqlite_schema ORDER BY rowid")
	if err != nil {
		return false
	}
	defer rs.Close()
	h := sha256.New()
	var tables []string
	for rs.Next() {
		var f [4]string
		if rs.Scan(&f[0], &f[1], &f[2], &f[3]) != nil {
			return false
		}
		for _, s := range f {
			h.Write([]byte(s))
			h.Write([]byte{0})
		}
		if f[0] == "table" {
			tables = append(tables, f[1])
		}
	}
	if rs.Err() != nil || rs.Close() != nil || hex.EncodeToString(h.Sum(nil)) != digest {
		return false
	}
	var ok bool
	if c.QueryRowContext(ctx, `SELECT
		(SELECT group_concat(version,',' ORDER BY version) FROM main.schema_version)=?
		AND (SELECT application_id FROM pragma_application_id)=0
		AND (SELECT user_version FROM pragma_user_version)=0
		AND (SELECT foreign_keys FROM pragma_foreign_keys)=1
		AND (SELECT temp_store FROM pragma_temp_store)=2
		AND (SELECT trusted_schema FROM pragma_trusted_schema)=0
		AND NOT EXISTS(SELECT 1 FROM pragma_database_list WHERE file<>'' OR name NOT IN ('main','temp'))
		AND NOT EXISTS(SELECT 1 FROM temp.sqlite_schema)
		AND (SELECT count(*) FROM main.sqlite_sequence WHERE name IN ('teams','projects','environments') AND seq=1)=3
		AND EXISTS(SELECT 1 FROM main.teams t JOIN main.projects p ON t.id=p.team_id
			JOIN main.environments e ON p.id=e.project_id WHERE t.id=1 AND p.id=1 AND e.id=1
			AND t.slug='default' AND t.name='Default' AND p.slug='default' AND p.name='Default'
			AND e.slug='production' AND e.name='Production' AND t.created_by IS NULL
			AND p.created_by IS NULL AND e.created_by IS NULL AND t.created_at=1740000000.125
			AND p.created_at=t.created_at AND e.created_at=t.created_at)`, versions).Scan(&ok) != nil || !ok {
		return false
	}
	counts := map[string]int{"teams": 1, "projects": 1, "environments": 1, "schema_version": end - 12, "sqlite_sequence": 3, "roles": 6}
	for _, table := range tables {
		var n int
		if c.QueryRowContext(ctx, `SELECT count(*) FROM main."`+table+`"`).Scan(&n) != nil || n != counts[table] {
			return false
		}
	}
	return integrity(ctx, c) == nil
}
