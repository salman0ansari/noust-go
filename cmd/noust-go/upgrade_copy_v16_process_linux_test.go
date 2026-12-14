// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	upgradeV16Pin     = "e942a2f83a0321d23df8f571f0bf0bb2660a57efd9c6af15af8144b1bff75166"
	upgradeV16Fixture = "../../internal/upgrade/testdata/upgrade_copy_v16"
)

type upgradeV16Expected struct {
	Objects   int
	Schema    string `json:"schema_sha256"`
	Queries   map[string]json.RawMessage
	Approval  json.RawMessage `json:"approval_columns"`
	V17Tables map[string]struct {
		Rows        int
		Columns     json.RawMessage
		ForeignKeys json.RawMessage `json:"foreign_keys"`
	} `json:"v17_added_tables"`
}

func upgradeV16Asset(t *testing.T) ([]byte, upgradeV16Expected) {
	t.Helper()
	wire, err := os.ReadFile(upgradeV16Fixture + ".expected.json")
	upgradeProcessMust(t, err)
	if upgradeProcessSHA(wire) != "e0146b0cbef68fec857d4d24b0b5f396d3d2f8009b27a483ac366c3a378fc671" {
		t.Fatal("pinned v16 migration receipt drift")
	}
	var receipt struct {
		Source        string
		Pin           string `json:"v16_sha256"`
		Bytes         int    `json:"v16_bytes"`
		V16, V17, V18 upgradeV16Expected
	}
	upgradeProcessMust(t, json.Unmarshal(wire, &receipt))
	if receipt.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" ||
		receipt.Pin != upgradeV16Pin || receipt.Bytes != 1474560 ||
		receipt.V16.Objects != 222 || receipt.V17.Objects != 224 || receipt.V18.Objects != 264 ||
		len(receipt.V16.V17Tables) != 0 || len(receipt.V17.V17Tables) != 2 || len(receipt.V18.V17Tables) != 2 {
		t.Fatal("v16 reference did not cover both migrations")
	}
	zipped, err := os.ReadFile(upgradeV16Fixture + ".db.gz")
	upgradeProcessMust(t, err)
	if upgradeProcessSHA(zipped) != "2d82fff6ddeab7886904807910b5a39ff7fed273fe8b6a537fd796beea721217" {
		t.Fatal("pinned v16 fixture archive drift")
	}
	z, err := gzip.NewReader(bytes.NewReader(zipped))
	upgradeProcessMust(t, err)
	defer z.Close()
	raw, err := io.ReadAll(io.LimitReader(z, int64(receipt.Bytes)+1))
	upgradeProcessMust(t, err)
	if len(raw) != receipt.Bytes || upgradeProcessSHA(raw) != receipt.Pin {
		t.Fatal("pinned v16 fixture image drift")
	}
	return raw, receipt.V18
}

func upgradeV16Logical(t *testing.T, path string, expected upgradeV16Expected) {
	t.Helper()
	loc := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite3", loc.String())
	upgradeProcessMust(t, err)
	defer db.Close()
	rows := upgradeProcessRows(t, db, "SELECT type,name,tbl_name,sql FROM sqlite_schema WHERE sql IS NOT NULL ORDER BY type,name")
	h := sha256.New()
	for _, row := range rows {
		for _, field := range row {
			s, ok := field.(string)
			if !ok {
				t.Fatal("non-string SQLite catalogue field")
			}
			_, _ = io.WriteString(h, s+"\x00")
		}
	}
	if len(rows) != expected.Objects || hex.EncodeToString(h.Sum(nil)) != expected.Schema {
		t.Fatal("v16 copy's v18 schema disagrees with pinned Python replay")
	}
	if len(upgradeProcessRows(t, db, "PRAGMA foreign_key_check")) != 0 {
		t.Fatal("v16 copy left inconsistent foreign keys")
	}
	upgradeProcessEqual(t, upgradeProcessRows(t, db, "PRAGMA integrity_check"), json.RawMessage("[[\"ok\"]]"))
	upgradeProcessEqual(t, upgradeProcessRows(t, db, "SELECT count(*) FROM accounts"), json.RawMessage("[[0]]"))
	// The names are fixed test constants, never read from the receipt or the source image.
	for _, table := range []string{"account_dashboards", "installed_software"} {
		entry, ok := expected.V17Tables[table]
		if !ok || entry.Rows != 0 {
			t.Fatal("pinned v17 table proof absent or nonempty")
		}
		upgradeProcessEqual(t, upgradeProcessRows(t, db, "PRAGMA table_info("+table+")"), entry.Columns)
		upgradeProcessEqual(t, upgradeProcessRows(t, db, "PRAGMA foreign_key_list("+table+")"), entry.ForeignKeys)
		upgradeProcessEqual(t, upgradeProcessRows(t, db, "SELECT count(*) FROM "+table), json.RawMessage("[[0]]"))
	}
	queries := map[string]string{
		"owners":        "SELECT a.id,a.domain,a.app_type,a.app_path,a.source,a.port,a.ssl_enabled,a.is_static,a.created_at,a.updated_at,t.id,t.slug,p.id,p.slug,e.id,e.slug FROM apps a JOIN environments e ON a.environment_id=e.id JOIN projects p ON a.project_id=p.id AND e.project_id=p.id JOIN teams t ON p.team_id=t.id ORDER BY a.id",
		"domains":       "SELECT id,app_id,domain,kind,created_at,port,enabled,certificate FROM domains ORDER BY id",
		"tags":          "SELECT app_id,tag,created_at FROM app_tags ORDER BY app_id,tag",
		"approval":      "SELECT id,action,kind,method,path,parameters,fingerprint,state,requester_kind,requester_name,created_at,expires_at FROM approval_requests ORDER BY id",
		"approval_late": "SELECT caller,origin,environment,domain,needs,client FROM approval_requests",
		"ledger":        "SELECT version FROM schema_version ORDER BY version",
	}
	for key, query := range queries {
		upgradeProcessEqual(t, upgradeProcessRows(t, db, query), expected.Queries[key])
	}
	columns := [][]any{}
	for _, row := range upgradeProcessRows(t, db, "PRAGMA table_info(approval_requests)") {
		columns = append(columns, []any{row[1], row[4]})
	}
	upgradeProcessEqual(t, columns, expected.Approval)
	upgradeProcessEqual(t, upgradeProcessRows(t, db, "SELECT applied_at FROM schema_version WHERE version=16"),
		json.RawMessage("[[\"2026-01-02 03:04:05\"]]"))
	if rows := upgradeProcessRows(t, db, "SELECT version FROM schema_version WHERE datetime(applied_at) IS NULL"); len(rows) != 0 {
		t.Fatal("unrecorded migration timestamp")
	}
}

func upgradeV16CLIRead(t *testing.T, bin, home, root string) {
	t.Helper()
	var list struct {
		Items []struct{ Domain, Type, Team, Project, Environment string }
	}
	upgradeProcessMust(t, json.Unmarshal(upgradeProcessRun(t, bin, home, root, 0,
		"list", "--json", "--team", "sample", "--project", "migration", "--env", "staging", "--tag", "violet"), &list))
	if len(list.Items) != 1 || list.Items[0].Domain != upgradeProcessDomain || list.Items[0].Type != "static" ||
		list.Items[0].Team != "sample" || list.Items[0].Project != "migration" || list.Items[0].Environment != "staging" {
		t.Fatal("migrated app not visible in native filtered list")
	}
	var status struct {
		App struct{ Domain, Type, Path string }
	}
	upgradeProcessMust(t, json.Unmarshal(upgradeProcessRun(t, bin, home, root, 0,
		"status", upgradeProcessDomain, "--json"), &status))
	if status.App.Domain != upgradeProcessDomain || status.App.Type != "static" || status.App.Path != "/fixture/prebuilt" {
		t.Fatal("migrated app not visible in native status")
	}
}

// Both versions use the exact same pinned executable and real command, with
// blank PATH and no developer oracle at runtime. Swapping the two otherwise
// approved SHA-256 pins must fail before either requested destination exists.
func TestNativeUpgradeCopyV16Process(t *testing.T) {
	bin, binPin := os.Getenv("NOUST_TEST_UPGRADE_COPY_CLI"), os.Getenv("NOUST_TEST_UPGRADE_COPY_CLI_SHA256")
	if bin == "" && binPin == "" {
		t.Skip("provide the SHA-256-pinned native upgrade-copy CLI")
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Fatal("requires an ordinary Linux account")
	}
	nativeStaticPinCLI(t, bin, binPin)
	v16, v16Expected := upgradeV16Asset(t)
	v17, v17Expected := upgradeProcessAsset(t)
	for _, tc := range []struct {
		name       string
		from       int
		raw        []byte
		pin, wrong string
		check      func(*testing.T, string)
	}{
		{"v16-two-migrations", 16, v16, upgradeV16Pin, upgradeProcessPin, func(t *testing.T, db string) { upgradeV16Logical(t, db, v16Expected) }},
		{"v17-retained", 17, v17, upgradeProcessPin, upgradeV16Pin, func(t *testing.T, db string) { upgradeProcessOracle(t, db, v17Expected) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, home := t.TempDir(), t.TempDir()
			upgradeProcessMust(t, os.Chmod(parent, 0700))
			source, dest := filepath.Join(parent, "snapshot.db"), filepath.Join(parent, "copy")
			sandbox := filepath.Join(home, "no-home-state")
			upgradeProcessMust(t, os.WriteFile(source, tc.raw, 0400))
			initial := upgradeProcessMode(t, source, 0400)
			run := func(pin string, want int) []byte {
				return upgradeProcessRun(t, bin, home, sandbox, want, "snapshot", "upgrade-copy",
					"--root", dest, "--from", source, "--sha256", pin)
			}
			run(tc.wrong, 1)
			upgradeProcessAbsent(t, dest)
			upgradeProcessNamed(t, parent, "snapshot.db")

			var report struct {
				Operation string
				LocalOnly bool `json:"local_only"`
				From, To  int
				SourceSHA string `json:"source_sha256"`
				SHA       string `json:"sha256"`
			}
			upgradeProcessMust(t, json.Unmarshal(run(tc.pin, 0), &report))
			state, brand := filepath.Join(dest, "state"), filepath.Join(dest, ".noust-upgrade-copy-v1")
			upgradeProcessMode(t, dest, os.ModeDir|0700)
			upgradeProcessMode(t, state, os.ModeDir|0700)
			upgradeProcessMode(t, brand, 0400)
			db := filepath.Join(state, "noust.db")
			upgradeProcessMode(t, db, 0400)
			actual, err := os.ReadFile(db)
			upgradeProcessMust(t, err)
			seal, err := os.ReadFile(brand)
			upgradeProcessMust(t, err)
			header := "noust-upgrade-copy-v1 " + strconv.Itoa(tc.from) + " 18\n"
			if report.Operation != "upgrade-copy" || !report.LocalOnly || report.From != tc.from || report.To != 18 ||
				report.SourceSHA != tc.pin || report.SHA != upgradeProcessSHA(actual) || report.SHA == tc.pin ||
				bytes.Count(seal, []byte("\n")) != 7 || !strings.HasPrefix(string(seal), header) ||
				!strings.HasSuffix(string(seal), tc.pin+"\n"+report.SHA+"\n") {
				t.Fatal("published upgrade digest, seal and version report disagree")
			}

			tc.check(t, db)
			upgradeV16CLIRead(t, bin, home, dest)
			run(tc.pin, 1)
			after, err := os.ReadFile(source)
			upgradeProcessMust(t, err)
			if !os.SameFile(initial, upgradeProcessMode(t, source, 0400)) || !bytes.Equal(tc.raw, after) {
				t.Fatal("copy or refusal changed the pinned input")
			}
			after, err = os.ReadFile(db)
			upgradeProcessMust(t, err)
			afterSeal, err := os.ReadFile(brand)
			upgradeProcessMust(t, err)
			if !bytes.Equal(actual, after) || !bytes.Equal(seal, afterSeal) {
				t.Fatal("native read or refusal changed the sealed copy")
			}
			upgradeProcessNamed(t, parent, "copy", "snapshot.db")
			upgradeProcessNamed(t, dest, ".noust-upgrade-copy-v1", "state")
			upgradeProcessNamed(t, state, "noust.db")
			upgradeProcessNamed(t, home)
		})
	}
}
