// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/mattn/go-sqlite3"
)

//go:embed testdata/v16.sql
var fixture string

func exec(t *testing.T, db *sql.Conn, q string) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), q); err != nil {
		t.Fatal(err)
	}
}

func image(t *testing.T, change func(*sql.Conn)) []byte {
	t.Helper()
	var data []byte
	err := memory(context.Background(), func(db *sql.Conn) error {
		exec(t, db, fixture)
		if change != nil {
			change(db)
		}
		return db.Raw(func(raw any) error {
			var err error
			data, err = raw.(*sqlite3.SQLiteConn).Serialize("main")
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func mustRehearse(t *testing.T, data []byte) Report {
	t.Helper()
	input := bytes.Clone(data)
	got, err := Rehearse(context.Background(), data)
	if err != nil || !bytes.Equal(input, data) {
		t.Fatalf("rehearsal failed or changed input: %v", err)
	}
	encoded, err := json.Marshal(got)
	if err != nil || bytes.Contains(encoded, []byte("PRIVATE")) || bytes.Contains(encoded, []byte(":null")) {
		t.Fatal("report must be typed, populated and free from snapshot values")
	}
	return got
}

func TestRehearseClimb(t *testing.T) {
	data := image(t, nil)
	a := mustRehearse(t, data)
	b := mustRehearse(t, data)
	if !reflect.DeepEqual(a, b) || a.From != 16 || a.To != 18 || !a.Rehearsal || len(a.Steps) != 2 || !a.Steps[0].Advance || !a.Steps[1].Advance {
		t.Fatalf("unexpected upgrade %+v", a)
	}
	if len(a.Steps[1].Tables) != 24 || len(a.Steps[1].Indexes) != 16 || !reflect.DeepEqual(a.Steps[0].Tables, []string{"account_dashboards", "installed_software"}) || a.Steps[0].Release != "4.2.0" || a.Steps[1].Release != "4.3.0" {
		t.Fatalf("release order: %+v", a)
	}
	want := []string{"approval_requests.caller", "approval_requests.origin", "approval_requests.environment", "approval_requests.domain", "approval_requests.needs", "approval_requests.client"}
	if !reflect.DeepEqual(a.Steps[1].Columns, want) {
		t.Errorf("columns: %v", a.Steps[1].Columns)
	}
	a.Steps[0].Tables[0] = "PRIVATE"
	if !reflect.DeepEqual(mustRehearse(t, data), b) {
		t.Fatal("response aliased registry")
	}
}

func prepared(t *testing.T, db *sql.Conn) {
	t.Helper()
	ctx := context.Background()
	if _, err := rehearse(ctx, db); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, db *sql.Conn, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestStampedRepairsAndNoOp(t *testing.T) {
	t.Run("v17 before v18", func(t *testing.T) {
		report := mustRehearse(t, image(t, func(db *sql.Conn) {
			exec(t, db, "INSERT INTO schema_version(version) VALUES(17)")
		}))
		if report.From != 17 || len(report.Steps) != 2 || report.Steps[0].Advance || !report.Steps[1].Advance || len(report.Steps[0].Tables) != 2 {
			t.Fatal(report)
		}
	})
	t.Run("v18 with a missing index and earlier table", func(t *testing.T) {
		report := mustRehearse(t, image(t, func(db *sql.Conn) {
			prepared(t, db)
			exec(t, db, "DROP INDEX idx_first_deploys_domain; DROP TABLE installed_software")
		}))
		if report.From != 18 || len(report.Steps) != 2 || report.Steps[0].Advance || report.Steps[1].Advance ||
			!reflect.DeepEqual(report.Steps[0].Tables, []string{"installed_software"}) ||
			!reflect.DeepEqual(report.Steps[1].Indexes, []string{"idx_first_deploys_domain"}) {
			t.Fatal(report)
		}
	})
	t.Run("complete", func(t *testing.T) {
		report := mustRehearse(t, image(t, func(db *sql.Conn) {
			prepared(t, db)
			exec(t, db, "DELETE FROM schema_version WHERE version<18; PRAGMA user_version=91")
		}))
		if report.From != 18 || report.To != 18 || report.Steps == nil || len(report.Steps) != 0 {
			t.Fatal(report)
		}
	})
}

func TestLateColumnsKeepRowsAndApplyDefaults(t *testing.T) {
	data := image(t, func(db *sql.Conn) {
		prepared(t, db)
		for _, c := range ladder[1].columns {
			exec(t, db, "ALTER TABLE "+c.table+" DROP COLUMN "+c.name)
		}
		exec(t, db, `
        INSERT INTO apps (domain,app_path) VALUES ('test.example.test','PRIVATE-path');
        INSERT INTO approval_requests(action,kind,method,path,fingerprint,requester_kind,requester_name,created_at,expires_at)
        VALUES('action','role_change','POST','PRIVATE-path','PRIVATE-fingerprint','token','PRIVATE-name',1,2);
        INSERT INTO assistant_settings (id,updated_at) VALUES (1,'time');
        INSERT INTO assistant_proposals(id,conversation_id,turn_id,account_id,seq,tool,klass,state,method,path,fingerprint,request_id,created_at)
        VALUES('p','c','t',1,1,'tool','ask','pending','POST','PRIVATE-path','PRIVATE-fingerprint','req','time');
        INSERT INTO collected_backups(node,kind,item_id,owner,folder,origin,created_at,collected_at,size,files,verified)
        VALUES('n','app','i','PRIVATE-owner','f','o','time','time',1,'[]','{}');`)
	})
	got := mustRehearse(t, data)
	if len(got.Steps) != 1 || got.Steps[0].Advance || len(got.Steps[0].Columns) != 9 || len(got.Steps[0].Tables) != 0 || len(got.Steps[0].Indexes) != 0 {
		t.Fatal(got)
	}
	ctx := context.Background()
	if err := memory(ctx, func(db *sql.Conn) error {
		if err := load(ctx, db, data); err != nil {
			return err
		}
		prepared(t, db)
		for _, q := range []string{
			"SELECT COUNT(*) FROM apps WHERE app_path='PRIVATE-path'",
			"SELECT COUNT(*) FROM approval_requests WHERE requester_name='PRIVATE-name' AND caller IS NULL AND origin IS NULL AND environment IS NULL AND domain IS NULL AND needs IS NULL AND client IS NULL",
			"SELECT COUNT(*) FROM assistant_settings WHERE private_host=''",
			"SELECT COUNT(*) FROM assistant_proposals WHERE template='' AND path='PRIVATE-path'",
			"SELECT COUNT(*) FROM collected_backups WHERE meta='{}' AND owner='PRIVATE-owner'",
			"SELECT COUNT(*) FROM schema_version WHERE version=18",
		} {
			if count(t, db, q) != 1 {
				t.Fatal("row changed or lost")
			}
		}
		before := count(t, db, "SELECT total_changes()")
		prepared(t, db)
		if count(t, db, "SELECT total_changes()") != before {
			t.Fatal("an idempotent rehearsal rewrote data")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func refuse(t *testing.T, ctx context.Context, data []byte, want error) {
	t.Helper()
	input := bytes.Clone(data)
	report, err := Rehearse(ctx, data)
	if err != want || !reflect.DeepEqual(report, Report{}) || !bytes.Equal(input, data) {
		t.Fatalf("want %v and unchanged input, got %v and %+v", want, err, report)
	}
}

func TestRefuseUnknownOrAmbiguousSchema(t *testing.T) {
	for _, tt := range []struct {
		name, sql string
		want      error
	}{
		{"newer", "UPDATE schema_version SET version=19", ErrNewer},
		{"older", "UPDATE schema_version SET version=15", ErrSchema},
		{"gap", "INSERT INTO schema_version(version) VALUES(18)", ErrSchema},
		{"empty", "DELETE FROM schema_version", ErrSchema},
		{"missing", "DROP TABLE schema_version", ErrSchema},
		{"view", "DROP TABLE schema_version; CREATE VIEW schema_version AS SELECT 16 AS version", ErrSchema},
		{"foreign app", "PRAGMA application_id=344", ErrSchema},
		{"shared", "CREATE TABLE PRIVATE_customer(id INTEGER)", ErrSchema},
		{"partial roles", "DROP TABLE roles", ErrSchema},
		{"missing guard", "DROP TRIGGER trg_apps_environment_insert", ErrSchema},
		{"trigger", "CREATE TRIGGER PRIVATE_actor AFTER INSERT ON schema_version BEGIN SELECT RAISE(ABORT,'PRIVATE'); END", ErrSchema},
		{"reserved name", "CREATE TABLE pragma_table_xinfo(name TEXT)", ErrSchema},
		{"counterfeit fragment", "CREATE TABLE installed_software(component TEXT)", ErrSchema},
		{"fake index", "CREATE INDEX idx_first_deploys_domain ON apps(domain)", ErrSchema},
		{"unsafe late column", "ALTER TABLE approval_requests ADD COLUMN caller TEXT DEFAULT 'PRIVATE'", ErrSchema},
		{"orphan", "PRAGMA foreign_keys=OFF; INSERT INTO account_roles(account_id,role,created_at) VALUES(1,'PRIVATE',1)", ErrSchema},
	} {
		t.Run(tt.name, func(t *testing.T) {
			refuse(t, context.Background(), image(t, func(db *sql.Conn) { exec(t, db, tt.sql) }), tt.want)
		})
	}
}

func TestInputBoundsAndCancellation(t *testing.T) {
	data := image(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	refuse(t, ctx, data, context.Canceled)
	for _, input := range [][]byte{nil, []byte("PRIVATE"), data[:len(data)-1], append(bytes.Clone(data), make([]byte, 4096)...)} {
		refuse(t, context.Background(), input, ErrSnapshot)
	}
	if standalone(make([]byte, MaxSnapshotBytes+1)) {
		t.Fatal("accepted oversized image")
	}
	for i, value := range map[int]byte{0: 0, 16: 3, 18: 2, 19: 2, 92: data[92] ^ 1} {
		bad := bytes.Clone(data)
		bad[i] = value
		refuse(t, context.Background(), bad, ErrSnapshot)
	}
}
