// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/state"
)

const (
	upgradeV15Fixture    = "../../internal/upgrade/testdata/upgrade_copy_v15"
	upgradeV15Pin        = "d0be571eeea6a644709ae929266582926f140ae42e6412e63cf60dd76d999a59"
	upgradeV15PlainRoles = "ff781fb45ca1b18114325afb2d4ff4d19b9373b400e0530ab554898f4730dd9f"
)

type upgradeV15Stage struct {
	Objects        int
	Canonical      string `json:"schema_canonical_sha256"`
	Ledger         []int
	OriginalStamps json.RawMessage `json:"original_stamps"`
	Ownership      json.RawMessage
	Sequences      json.RawMessage
	Population     map[string]int `json:"populated_tables"`
	EmptyTables    int            `json:"empty_tables_checked"`
	Roles          json.RawMessage
	RoleDigest     string `json:"role_rows_sha256"`
}

func upgradeV15Asset(t *testing.T) ([]byte, upgradeV15Stage) {
	t.Helper()
	wire, err := os.ReadFile(upgradeV15Fixture + ".expected.json")
	upgradeProcessMust(t, err)
	if upgradeProcessSHA(wire) != "585ad211431bd089d4150d2c9a9a4d1d9a4a04019f238da636a3c447ec9df3f4" {
		t.Fatal("exact plain-role migration receipt drifted")
	}
	var receipt struct {
		Upstream string
		Source   string `json:"source_sha256"`
		Bytes    int    `json:"source_bytes"`
		PageSize int    `json:"source_page_size"`
		Stages   map[string]upgradeV15Stage
	}
	upgradeProcessMust(t, json.Unmarshal(wire, &receipt))
	a, b, c, d := receipt.Stages["v15"], receipt.Stages["v16"], receipt.Stages["v17"], receipt.Stages["v18"]
	if receipt.Upstream != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || receipt.Source != upgradeV15Pin ||
		receipt.Bytes != 1335296 || receipt.PageSize != 4096 || a.Objects != 310 || b.Objects != 343 || c.Objects != 347 || d.Objects != 405 ||
		a.RoleDigest != "" || b.RoleDigest != upgradeV15PlainRoles || c.RoleDigest != upgradeV15PlainRoles || d.RoleDigest != upgradeV15PlainRoles ||
		!slices.Equal(a.Ledger, []int{13, 14, 15}) || !slices.Equal(d.Ledger, []int{13, 14, 15, 16, 17, 18}) {
		t.Fatal("expected closed v15 and all three pinned plain migrations")
	}
	gz, err := os.ReadFile(upgradeV15Fixture + ".db.gz")
	upgradeProcessMust(t, err)
	if upgradeProcessSHA(gz) != "e00a27f2db3fa020cfbbecc714ba05e09b331b8da413370bdba84e7bfa2cd73a" {
		t.Fatal("pinned v15 archive drifted")
	}
	r, err := gzip.NewReader(bytes.NewReader(gz))
	upgradeProcessMust(t, err)
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, int64(receipt.Bytes)+1))
	upgradeProcessMust(t, err)
	if len(raw) != receipt.Bytes || upgradeProcessSHA(raw) != upgradeV15Pin {
		t.Fatal("closed v15 source image does not match its exact pin")
	}
	return raw, d
}

func upgradeV15Logical(t *testing.T, path string, expected upgradeV15Stage) {
	t.Helper()
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1&_query_only=1"}
	db, err := sql.Open("sqlite3", uri.String())
	upgradeProcessMust(t, err)
	defer db.Close()
	schema := upgradeProcessRows(t, db,
		"SELECT type,name,tbl_name,coalesce(sql,'') FROM main.sqlite_schema ORDER BY type,name")
	h := sha256.New()
	var tables []string
	for _, obj := range schema {
		if len(obj) != 4 {
			t.Fatal("unexpected SQLite catalogue shape")
		}
		for _, field := range obj {
			s, ok := field.(string)
			if !ok {
				t.Fatal("non-string SQLite catalogue field")
			}
			_, _ = io.WriteString(h, s+"\x00")
		}
		if obj[0] == "table" {
			tables = append(tables, obj[1].(string))
		}
	}
	if len(schema) != expected.Objects || hex.EncodeToString(h.Sum(nil)) != expected.Canonical {
		t.Fatal("sealed v18 schema, including implicit objects, differs from pinned Python")
	}
	// Every table name used below has just matched the exact canonical
	// catalogue. Only row counts are inspected in sensitive tables.
	empty := 0
	for _, table := range tables {
		var n int
		query := `SELECT count(*) FROM main."` + strings.ReplaceAll(table, `"`, `""`) + `"`
		upgradeProcessMust(t, db.QueryRow(query).Scan(&n))
		if n != expected.Population[table] {
			t.Fatal("sealed copy unexpectedly changed a table population")
		}
		if n == 0 {
			empty++
		}
	}
	if empty != expected.EmptyTables || expected.Population["roles"] != 6 {
		t.Fatal("zero-account plain role population differs from pinned Python")
	}
	var roles, ledger string
	upgradeProcessMust(t, db.QueryRow(`SELECT json_group_array(json_array(name,kind,label,
		description,permissions,edited,base,created_at,created_by,updated_at,updated_by) ORDER BY rowid)
		FROM main.roles`).Scan(&roles))
	if upgradeProcessSHA([]byte(roles)) != expected.RoleDigest {
		t.Fatal("the six unassigned plain roles differ from the exact Python backfill")
	}
	upgradeProcessEqual(t, upgradeProcessRows(t, db, "SELECT name,kind,edited FROM main.roles ORDER BY rowid"), expected.Roles)
	upgradeProcessMust(t, db.QueryRow("SELECT json_group_array(version ORDER BY version) FROM main.schema_version").Scan(&ledger))
	var versions []int
	upgradeProcessMust(t, json.Unmarshal([]byte(ledger), &versions))
	if !slices.Equal(versions, expected.Ledger) {
		t.Fatal("sealed copy lost or skipped a migration ledger entry")
	}
	upgradeProcessEqual(t, upgradeProcessRows(t, db,
		"SELECT version,applied_at FROM main.schema_version WHERE version<=15 ORDER BY version"), expected.OriginalStamps)
	if len(upgradeProcessRows(t, db, "SELECT version FROM main.schema_version WHERE datetime(applied_at) IS NULL")) != 0 {
		t.Fatal("invalid or missing committed migration timestamp")
	}
	upgradeProcessEqual(t, upgradeProcessRows(t, db, `SELECT t.id,t.slug,t.name,t.created_at,t.created_by,p.id,p.slug,p.name,
		p.created_at,p.created_by,e.id,e.slug,e.name,e.created_at,e.created_by FROM main.teams t
		JOIN main.projects p ON p.team_id=t.id JOIN main.environments e ON e.project_id=p.id ORDER BY t.id,p.id,e.id`), expected.Ownership)
	upgradeProcessEqual(t, upgradeProcessRows(t, db, "SELECT name,seq FROM main.sqlite_sequence ORDER BY name"), expected.Sequences)
	upgradeProcessEqual(t, upgradeProcessRows(t, db, "PRAGMA integrity_check"), json.RawMessage("[[\"ok\"]]"))
	if len(upgradeProcessRows(t, db, "PRAGMA foreign_key_check")) != 0 {
		t.Fatal("sealed copy failed foreign-key validation")
	}
	// No role or app is invented to pass read-back. The real native snapshot
	// opener must accept v18 and return an empty app inventory.
	store, err := state.Open(path)
	upgradeProcessMust(t, err)
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	apps, err := store.ListApps(ctx, state.AppFilter{})
	upgradeProcessMust(t, err)
	if apps.Total != 0 || len(apps.Apps) != 0 {
		t.Fatal("zero-app fixture unexpectedly became nonempty in native read-back")
	}
}

// Opt-in, one independently pinned synthetic v15 fixture only. The v16 and
// v17 acceptance cases remain their existing separate process tests.
func TestNativeUpgradeCopyV15Process(t *testing.T) {
	bin, pin := os.Getenv("NOUST_TEST_UPGRADE_COPY_CLI"), os.Getenv("NOUST_TEST_UPGRADE_COPY_CLI_SHA256")
	if bin == "" && pin == "" {
		t.Skip("supply the SHA-256-pinned installed noust-go executable")
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Fatal("closed copy proof requires an ordinary Linux account")
	}
	nativeStaticPinCLI(t, bin, pin)
	raw, expected := upgradeV15Asset(t)
	parent, home := t.TempDir(), t.TempDir()
	upgradeProcessMust(t, os.Chmod(parent, 0700))
	src, dest, existing := filepath.Join(parent, "snapshot.db"), filepath.Join(parent, "migrated"), filepath.Join(parent, "reserved")
	upgradeProcessMust(t, os.WriteFile(src, raw, 0400))
	sourceBefore := upgradeProcessMode(t, src, 0400)
	upgradeProcessMust(t, os.Mkdir(existing, 0700))
	reservedBefore := upgradeProcessMode(t, existing, os.ModeDir|0700)
	sentinel := filepath.Join(existing, "sentinel")
	upgradeProcessMust(t, os.WriteFile(sentinel, []byte("no replace\n"), 0600))
	sentinelBefore := upgradeProcessMode(t, sentinel, 0600)

	run := func(root, sha string, want int) []byte {
		t.Helper()
		return upgradeProcessRun(t, bin, home, filepath.Join(home, "unconfigured"), want,
			"snapshot", "upgrade-copy", "--root", root, "--from", src, "--sha256", sha)
	}
	assertSource := func() {
		t.Helper()
		after, err := os.ReadFile(src)
		upgradeProcessMust(t, err)
		st := upgradeProcessMode(t, src, 0400)
		if !bytes.Equal(after, raw) || !os.SameFile(sourceBefore, st) || !st.ModTime().Equal(sourceBefore.ModTime()) {
			t.Fatal("sealed copy or refusal changed the original v15 file")
		}
	}
	assertReserved := func() {
		t.Helper()
		upgradeProcessNamed(t, existing, "sentinel")
		body, err := os.ReadFile(sentinel)
		upgradeProcessMust(t, err)
		if !os.SameFile(reservedBefore, upgradeProcessMode(t, existing, os.ModeDir|0700)) ||
			!os.SameFile(sentinelBefore, upgradeProcessMode(t, sentinel, 0600)) || string(body) != "no replace\n" {
			t.Fatal("valid v15 pin did not preserve an existing destination")
		}
	}
	for _, wrong := range []string{strings.Repeat("0", 64), upgradeV16Pin, upgradeProcessPin} {
		run(dest, wrong, 1)
		upgradeProcessAbsent(t, dest)
		upgradeProcessNamed(t, parent, "reserved", "snapshot.db")
		assertSource()
	}
	run(existing, upgradeV15Pin, 1)
	assertReserved()
	assertSource()

	var out struct {
		Operation string `json:"operation"`
		LocalOnly bool   `json:"local_only"`
		From      int    `json:"from"`
		To        int    `json:"to"`
		SourceSHA string `json:"source_sha256"`
		SHA       string `json:"sha256"`
	}
	upgradeProcessMust(t, json.Unmarshal(run(dest, upgradeV15Pin, 0), &out))
	stateDir, brand := filepath.Join(dest, "state"), filepath.Join(dest, ".noust-upgrade-copy-v1")
	db := filepath.Join(stateDir, "noust.db")
	upgradeProcessMode(t, dest, os.ModeDir|0700)
	upgradeProcessMode(t, stateDir, os.ModeDir|0700)
	upgradeProcessMode(t, brand, 0400)
	published := upgradeProcessMode(t, db, 0400)
	contents, err := os.ReadFile(db)
	upgradeProcessMust(t, err)
	seal, err := os.ReadFile(brand)
	upgradeProcessMust(t, err)
	if out.Operation != "upgrade-copy" || !out.LocalOnly || out.From != 15 || out.To != 18 || out.SourceSHA != upgradeV15Pin ||
		out.SHA != upgradeProcessSHA(contents) || out.SHA == upgradeV15Pin ||
		bytes.Count(seal, []byte("\n")) != 7 || !strings.HasPrefix(string(seal), "noust-upgrade-copy-v1 15 18\n") ||
		!strings.HasSuffix(string(seal), upgradeV15Pin+"\n"+out.SHA+"\n") || bytes.Contains(seal, []byte(src)) {
		t.Fatal("published closed v15 copy disagrees with its seal or version receipt")
	}
	upgradeV15Logical(t, db, expected)
	var inventory struct {
		Items *[]json.RawMessage `json:"items"`
	}
	upgradeProcessMust(t, json.Unmarshal(upgradeProcessRun(t, bin, home, dest, 0, "list", "--json"), &inventory))
	if inventory.Items == nil || len(*inventory.Items) != 0 {
		t.Fatal("real native CLI did not return a present, empty application inventory")
	}
	run(dest, upgradeV15Pin, 1)
	assertSource()
	assertReserved()
	after, err := os.ReadFile(db)
	upgradeProcessMust(t, err)
	sealAfter, err := os.ReadFile(brand)
	upgradeProcessMust(t, err)
	if !os.SameFile(published, upgradeProcessMode(t, db, 0400)) || !bytes.Equal(contents, after) || !bytes.Equal(seal, sealAfter) {
		t.Fatal("native read or refusal changed the verified sealed result")
	}
	upgradeProcessNamed(t, parent, "migrated", "reserved", "snapshot.db")
	upgradeProcessNamed(t, dest, ".noust-upgrade-copy-v1", "state")
	upgradeProcessNamed(t, stateDir, "noust.db")
	upgradeProcessNamed(t, home)
	t.Log("sealed v15 to v18: exact 405 objects, six unchanged seeded definitions, empty native inventory")
}
