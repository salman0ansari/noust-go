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

var (
	//go:embed testdata/v16.sql
	copyV16Catalogue string
	//go:embed testdata/trial_v15.sql
	copyV16RoleSeeds string
)

const (
	copyV16CatalogueSHA    = "3b5fd67c4f7753e02d4c2bfa2049aacab32bf07da3e9a932f826dd28054d40da"
	copyV16RoleSeedsSHA    = "9fb99939f2abf5a927bf28be6a8ee311192fcf73ed25aa355cde919910d304a5"
	copyV15PlainRolesSHA   = "ff781fb45ca1b18114325afb2d4ff4d19b9373b400e0530ab554898f4730dd9f"
	copyV15HistoricalStamp = "2026-01-02 03:04:05"
)

// applyCopyV16 executes only the reviewed plain, unassigned role seed and
// structural v16 delta. Neither the input nor a host policy supplies SQL;
// the alternate split rehearsal is never enabled on the copy path.
func applyCopyV16(ctx context.Context, db *sql.Conn) error {
	if !checkCopyV15Stage(ctx, db, 15) ||
		copyV15Hash(copyV16Catalogue) != copyV16CatalogueSHA ||
		copyV15Hash(copyV16RoleSeeds) != copyV16RoleSeedsSHA {
		return ErrSchema
	}
	const first = "CREATE TABLE roles ("
	_, tail, found := strings.Cut(copyV16Catalogue, first)
	ddl, stamped := strings.CutSuffix(tail, "INSERT INTO schema_version(version) VALUES(16);\n")
	plain, _, marked := strings.Cut(copyV16RoleSeeds, "-- split only\n")
	if !found || !stamped || !marked {
		return ErrSchema
	}
	if _, err := db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return ErrMigration
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = db.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if !copyTransaction(db, true) {
		return ErrMigration
	}
	if _, err := db.ExecContext(ctx, first+ddl+plain); err != nil {
		return ErrMigration
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO main.schema_version(version) VALUES(16)"); err != nil {
		return ErrMigration
	}
	if !checkCopyV15Stage(ctx, db, 16) || ctx.Err() != nil || !copyTransaction(db, true) {
		return ErrMigration
	}
	if _, err := db.ExecContext(ctx, "COMMIT"); err != nil || !copyTransaction(db, false) {
		return ErrMigration
	}
	committed = true
	return nil
}

func copyTransaction(db *sql.Conn, active bool) bool {
	var exact bool
	err := db.Raw(func(raw any) error {
		conn, ok := raw.(*sqlite3.SQLiteConn)
		exact = ok && conn.AutoCommit() != active
		return nil
	})
	return err == nil && exact
}

func copyV15Hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// Use the oracle's byte-exact, type/name ordered catalogue, including auto
// indexes, before interpolating any trusted table name. Verify all fixture
// rows rather than assuming the presence of accounts or a fictional app.
func checkCopyV15Stage(ctx context.Context, db *sql.Conn, end int) bool {
	var objects int
	var digest string
	switch end {
	case 15:
		objects, digest = 310, "0d1ea40cf30ea5545a47e687a5608f90baa1a7cf92baa2e0e25bb72245416be8"
	case 16:
		objects, digest = 343, "22d1143f0e3a5c04e692a88e0ff40186cb49a70b0ab95fa1316bb0d1dbb4e485"
	case 17:
		objects, digest = 347, "624776d9258b28e5332caaa80ac48106cc556febe6da91f2c17f28ef829a44ab"
	case 18:
		objects, digest = 405, "5e3307c236aca318dbc9bfa5762eee17a07d3689c2d1a90aa763d165553bcede"
	default:
		return false
	}
	const catalogue = `SELECT substr(type,1,16),substr(name,1,128),substr(tbl_name,1,128),
		substr(coalesce(sql,''),1,16384),length(CAST(coalesce(sql,'') AS BLOB)),
		length(CAST(name AS BLOB)),length(CAST(tbl_name AS BLOB))
		FROM main.sqlite_schema ORDER BY type,name LIMIT ?`
	rows, err := db.QueryContext(ctx, catalogue, objects+1)
	if err != nil {
		return false
	}
	defer rows.Close()
	hash := sha256.New()
	var tables []string
	for rows.Next() {
		objects--
		var f [4]string
		var sqlBytes, nameBytes, tableBytes int
		if objects < 0 || rows.Scan(&f[0], &f[1], &f[2], &f[3], &sqlBytes, &nameBytes, &tableBytes) != nil ||
			len(f[3]) != sqlBytes || len(f[1]) != nameBytes || len(f[2]) != tableBytes {
			return false
		}
		for _, s := range f {
			hash.Write([]byte(s))
			hash.Write([]byte{0})
		}
		if f[0] == "table" {
			tables = append(tables, f[1])
		}
	}
	if rows.Err() != nil || rows.Close() != nil || objects != 0 || hex.EncodeToString(hash.Sum(nil)) != digest {
		return false
	}
	const profile = `SELECT
		(SELECT count(*) FROM main.schema_version WHERE version BETWEEN 13 AND ?1)=?1-12
		AND (SELECT count(*) FROM main.schema_version WHERE version BETWEEN 13 AND 15 AND applied_at=?2)=3
		AND NOT EXISTS(SELECT 1 FROM main.schema_version WHERE datetime(applied_at) IS NOT applied_at)
		AND (SELECT application_id FROM pragma_application_id)=0
		AND (SELECT user_version FROM pragma_user_version)=0
		AND (SELECT foreign_keys FROM pragma_foreign_keys)=1
		AND (SELECT temp_store FROM pragma_temp_store)=2
		AND (SELECT trusted_schema FROM pragma_trusted_schema)=0
		AND NOT EXISTS(SELECT 1 FROM pragma_database_list WHERE file<>'' OR name NOT IN ('main','temp'))
		AND NOT EXISTS(SELECT 1 FROM temp.sqlite_schema)
		AND (SELECT count(DISTINCT name) FROM main.sqlite_sequence
		     WHERE name IN ('teams','projects','environments') AND seq=1)=3
		AND EXISTS(SELECT 1 FROM main.teams t JOIN main.projects p ON t.id=p.team_id
		    JOIN main.environments e ON p.id=e.project_id WHERE t.id=1 AND p.id=1 AND e.id=1
		    AND t.slug='default' AND t.name='Default' AND p.slug='default' AND p.name='Default'
		    AND e.slug='production' AND e.name='Production' AND t.created_by IS NULL
		    AND p.created_by IS NULL AND e.created_by IS NULL AND t.created_at=1740000000.125
		    AND p.created_at=t.created_at AND e.created_at=t.created_at)`
	var exact bool
	if db.QueryRowContext(ctx, profile, end, copyV15HistoricalStamp).Scan(&exact) != nil || !exact {
		return false
	}
	wantCount := map[string]int{"teams": 1, "projects": 1, "environments": 1, "schema_version": end - 12, "sqlite_sequence": 3}
	if end >= 16 {
		wantCount["roles"] = 6
		var roles string
		const plainRoles = `SELECT json_group_array(json_array(name,kind,label,description,permissions,edited,base,
			created_at,created_by,updated_at,updated_by) ORDER BY rowid) FROM main.roles`
		if db.QueryRowContext(ctx, plainRoles).Scan(&roles) != nil || copyV15Hash(roles) != copyV15PlainRolesSHA {
			return false
		}
	}
	for _, table := range tables {
		var count int
		if db.QueryRowContext(ctx, `SELECT count(*) FROM main."`+table+`"`).Scan(&count) != nil || count != wantCount[table] {
			return false
		}
	}
	var result string
	var problem int
	return db.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&result) == nil && result == "ok" &&
		db.QueryRowContext(ctx, "SELECT 1 FROM pragma_foreign_key_check LIMIT 1").Scan(&problem) == sql.ErrNoRows
}
