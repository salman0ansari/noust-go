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
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	upgradeProcessPin     = "488c2a0f93985cb95d4456957aa695b487d0939cc00fba4c6fd61e39cc28c6e0"
	upgradeProcessFixture = "../../internal/upgrade/testdata/upgrade_copy_v17"
	upgradeProcessDomain  = "migrating.example.test"
)

func upgradeProcessMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func upgradeProcessSHA(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

type upgradeProcessExpected struct {
	Source string
	SHA    string `json:"v17_sha256"`
	Bytes  int    `json:"v17_bytes"`
	V18    struct {
		Schema   string `json:"schema_sha256"`
		Objects  int
		Queries  map[string]json.RawMessage
		Approval json.RawMessage `json:"approval_columns"`
	}
}

func upgradeProcessAsset(t *testing.T) ([]byte, upgradeProcessExpected) {
	t.Helper()
	p, err := os.ReadFile(upgradeProcessFixture + ".expected.json")
	upgradeProcessMust(t, err)
	if upgradeProcessSHA(p) != "a2c79bbce904bdc26bbbffe54628927019982548f970714952ccd6e4666e7eeb" {
		t.Fatal("expected migration oracle drift")
	}
	var proof upgradeProcessExpected
	upgradeProcessMust(t, json.Unmarshal(p, &proof))
	if proof.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || proof.SHA != upgradeProcessPin ||
		proof.Bytes != 1490944 || proof.V18.Objects != 264 {
		t.Fatal("unexpected fixture identity")
	}
	compressed, err := os.ReadFile(upgradeProcessFixture + ".db.gz")
	upgradeProcessMust(t, err)
	if upgradeProcessSHA(compressed) != "0cbecb9ef3929d57cae36726bb8237cdeac613cf375cd18c6ca45a272d44a523" {
		t.Fatal("v17 fixture archive drift")
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	upgradeProcessMust(t, err)
	defer reader.Close()
	raw, err := io.ReadAll(io.LimitReader(reader, int64(proof.Bytes)+1))
	upgradeProcessMust(t, err)
	if len(raw) != proof.Bytes || upgradeProcessSHA(raw) != proof.SHA {
		t.Fatal("decompressed v17 bytes disagree")
	}
	return raw, proof
}

func upgradeProcessRun(t *testing.T, bin, home, data string, want int, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = home
	cmd.Env = []string{"PATH=", "HOME=" + home, "TZ=UTC", "LC_ALL=C", "NOUST_DATA_DIR=" + data,
		"XDG_DATA_HOME=" + filepath.Join(home, "xdg-data"), "XDG_CONFIG_HOME=" + filepath.Join(home, "xdg-conf")}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var e *exec.ExitError
		if !errors.As(err, &e) || ctx.Err() != nil {
			t.Fatal("native process did not complete")
		}
		code = e.ExitCode()
	}
	if code != want || (want == 0 && (!json.Valid(stdout.Bytes()) || stderr.Len() != 0)) ||
		(want != 0 && (stdout.Len() != 0 || stderr.Len() == 0)) {
		t.Fatalf("native invocation %s exit=%d, want %d, or unexpected output shape", args[0], code, want)
	}
	return stdout.Bytes()
}

func upgradeProcessMode(t *testing.T, path string, want os.FileMode) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	upgradeProcessMust(t, err)
	if info.Mode() != want {
		t.Fatal("unexpected published fixture mode or type")
	}
	return info
}

func upgradeProcessAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refusal wrote unexpected fixture path")
	}
}

func upgradeProcessNamed(t *testing.T, path string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(path)
	upgradeProcessMust(t, err)
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if len(got) != len(want) {
		t.Fatal("unexpected published files or SQLite sidecars")
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatal("unexpected published files or SQLite sidecars")
		}
	}
}

func upgradeProcessRows(t *testing.T, db *sql.DB, query string) [][]any {
	t.Helper()
	rs, err := db.Query(query)
	upgradeProcessMust(t, err)
	defer rs.Close()
	cols, err := rs.Columns()
	upgradeProcessMust(t, err)
	out := [][]any{}
	for rs.Next() {
		data := make([]any, len(cols))
		pointers := make([]any, len(cols))
		for i := range data {
			pointers[i] = &data[i]
		}
		upgradeProcessMust(t, rs.Scan(pointers...))
		for i, v := range data {
			if b, ok := v.([]byte); ok {
				data[i] = string(b)
			}
		}
		out = append(out, data)
	}
	upgradeProcessMust(t, rs.Err())
	return out
}

func upgradeProcessEqual(t *testing.T, got [][]any, expected json.RawMessage) {
	t.Helper()
	var left, right any
	wire, err := json.Marshal(got)
	upgradeProcessMust(t, err)
	upgradeProcessMust(t, json.Unmarshal(wire, &left))
	upgradeProcessMust(t, json.Unmarshal(expected, &right))
	if !reflect.DeepEqual(left, right) {
		t.Fatal("native migration changed pinned logical rows or defaults")
	}
}

func upgradeProcessOracle(t *testing.T, path string, proof upgradeProcessExpected) {
	t.Helper()
	loc := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite3", loc.String())
	upgradeProcessMust(t, err)
	defer db.Close()
	schema := upgradeProcessRows(t, db, "SELECT type,name,tbl_name,sql FROM sqlite_schema WHERE sql IS NOT NULL ORDER BY type,name")
	h := sha256.New()
	for _, row := range schema {
		for _, f := range row {
			s, ok := f.(string)
			if !ok {
				t.Fatal("unexpected SQLite catalogue field")
			}
			_, _ = io.WriteString(h, s+"\x00")
		}
	}
	if len(schema) != proof.V18.Objects || hex.EncodeToString(h.Sum(nil)) != proof.V18.Schema {
		t.Fatal("published catalogue differs from pinned Python migration")
	}
	if fk := upgradeProcessRows(t, db, "PRAGMA foreign_key_check"); len(fk) != 0 {
		t.Fatal("published foreign-key check failed")
	}
	upgradeProcessEqual(t, upgradeProcessRows(t, db, "PRAGMA integrity_check"), json.RawMessage("[[\"ok\"]]"))
	queries := map[string]string{
		"owners":        "SELECT a.id,a.domain,a.app_type,a.app_path,a.source,a.port,a.ssl_enabled,a.is_static,a.created_at,a.updated_at,t.id,t.slug,p.id,p.slug,e.id,e.slug FROM apps a JOIN environments e ON a.environment_id=e.id JOIN projects p ON a.project_id=p.id AND e.project_id=p.id JOIN teams t ON p.team_id=t.id ORDER BY a.id",
		"domains":       "SELECT id,app_id,domain,kind,created_at,port,enabled,certificate FROM domains ORDER BY id",
		"tags":          "SELECT app_id,tag,created_at FROM app_tags ORDER BY app_id,tag",
		"approval":      "SELECT id,action,kind,method,path,parameters,fingerprint,state,requester_kind,requester_name,created_at,expires_at FROM approval_requests ORDER BY id",
		"approval_late": "SELECT caller,origin,environment,domain,needs,client FROM approval_requests",
		"ledger":        "SELECT version FROM schema_version ORDER BY version",
	}
	for key, statement := range queries {
		upgradeProcessEqual(t, upgradeProcessRows(t, db, statement), proof.V18.Queries[key])
	}
	info := [][]any{}
	for _, row := range upgradeProcessRows(t, db, "PRAGMA table_info(approval_requests)") {
		info = append(info, []any{row[1], row[4]})
	}
	upgradeProcessEqual(t, info, proof.V18.Approval)
	upgradeProcessEqual(t, upgradeProcessRows(t, db, "SELECT version,applied_at FROM schema_version WHERE version IN (16,17) ORDER BY version"),
		json.RawMessage("[[16,\"2026-01-02 03:04:05\"],[17,\"2026-01-02 03:04:05\"]]"))
}

// The pinned, prebuilt native binary and a synthetic fixture are sufficient.
// No Python, host database, sockets, installer or live-service access.
func TestNativeUpgradeCopyProcess(t *testing.T) {
	bin, pin := os.Getenv("NOUST_TEST_UPGRADE_COPY_CLI"), os.Getenv("NOUST_TEST_UPGRADE_COPY_CLI_SHA256")
	if bin == "" && pin == "" {
		t.Skip("provide the SHA-256-pinned native upgrade-copy CLI")
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Fatal("requires an ordinary Linux account")
	}
	nativeStaticPinCLI(t, bin, pin)
	raw, proof := upgradeProcessAsset(t)
	parent, home := t.TempDir(), t.TempDir()
	upgradeProcessMust(t, os.Chmod(parent, 0700))
	source := filepath.Join(parent, "snapshot.db")
	target := filepath.Join(parent, "migrated")
	readerOnly := filepath.Join(home, "not-a-runtime-db")
	upgradeProcessMust(t, os.WriteFile(source, raw, 0400))
	original := upgradeProcessMode(t, source, 0400)
	run := func(dest, src, hash string, want int) []byte {
		t.Helper()
		return upgradeProcessRun(t, bin, home, readerOnly, want, "snapshot", "upgrade-copy", "--root", dest, "--from", src, "--sha256", hash)
	}
	run(target, source, strings.Repeat("0", 64), 1)
	upgradeProcessAbsent(t, target)
	run(target, source, strings.ToUpper(proof.SHA), 2)
	upgradeProcessAbsent(t, target)
	reserved := filepath.Join(parent, "reserved")
	upgradeProcessMust(t, os.Mkdir(reserved, 0700))
	sentinel := filepath.Join(reserved, "test-sentinel")
	upgradeProcessMust(t, os.WriteFile(sentinel, []byte("leave unchanged\n"), 0600))
	reservedBefore := upgradeProcessMode(t, reserved, os.ModeDir|0700)
	run(reserved, source, proof.SHA, 1)
	if !os.SameFile(reservedBefore, upgradeProcessMode(t, reserved, os.ModeDir|0700)) {
		t.Fatal("existing fixture directory was replaced")
	}
	upgradeProcessNamed(t, reserved, "test-sentinel")
	b, err := os.ReadFile(sentinel)
	upgradeProcessMust(t, err)
	if !bytes.Equal(b, []byte("leave unchanged\n")) {
		t.Fatal("existing destination changed")
	}

	var result struct {
		Operation string
		LocalOnly bool `json:"local_only"`
		From, To  int
		SourceSHA string `json:"source_sha256"`
		SHA       string `json:"sha256"`
	}
	upgradeProcessMust(t, json.Unmarshal(run(target, source, proof.SHA, 0), &result))
	upgradeProcessMode(t, target, os.ModeDir|0700)
	upgradeProcessNamed(t, target, ".noust-upgrade-copy-v1", "state")
	state := filepath.Join(target, "state")
	upgradeProcessMode(t, state, os.ModeDir|0700)
	upgradeProcessNamed(t, state, "noust.db")
	output := filepath.Join(state, "noust.db")
	upgradeProcessMode(t, output, 0400)
	brand := filepath.Join(target, ".noust-upgrade-copy-v1")
	upgradeProcessMode(t, brand, 0400)
	contents, err := os.ReadFile(output)
	upgradeProcessMust(t, err)
	marker, err := os.ReadFile(brand)
	upgradeProcessMust(t, err)
	if result.Operation != "upgrade-copy" || !result.LocalOnly || result.From != 17 || result.To != 18 ||
		result.SourceSHA != proof.SHA || result.SHA != upgradeProcessSHA(contents) || result.SHA == proof.SHA ||
		!strings.HasPrefix(string(marker), "noust-upgrade-copy-v1 17 18\n") ||
		!strings.HasSuffix(string(marker), proof.SHA+"\n"+result.SHA+"\n") ||
		bytes.Contains(marker, []byte(source)) || bytes.Contains(marker, []byte(upgradeProcessDomain)) {
		t.Fatal("native result and sealed marker disagree")
	}
	upgradeProcessOracle(t, output, proof)

	var list struct {
		Items []struct{ Domain, Type, Team, Project, Environment string }
	}
	out := upgradeProcessRun(t, bin, home, target, 0, "list", "--json", "--team", "sample", "--project", "migration", "--env", "staging", "--tag", "violet")
	upgradeProcessMust(t, json.Unmarshal(out, &list))
	if len(list.Items) != 1 || list.Items[0].Domain != upgradeProcessDomain || list.Items[0].Type != "static" ||
		list.Items[0].Team != "sample" || list.Items[0].Project != "migration" || list.Items[0].Environment != "staging" {
		t.Fatal("exact migrated app not visible in real native list")
	}
	var status struct {
		App struct{ Domain, Type, Path string }
	}
	upgradeProcessMust(t, json.Unmarshal(upgradeProcessRun(t, bin, home, target, 0, "status", upgradeProcessDomain, "--json"), &status))
	if status.App.Domain != upgradeProcessDomain || status.App.Type != "static" || status.App.Path != "/fixture/prebuilt" {
		t.Fatal("native status did not read the exact migrated app")
	}

	// Even a valid-shaped, independently pinned v18 output is not an
	// authorized source. The whitelist is v17 fixture-only.
	badRoot := t.TempDir()
	upgradeProcessMust(t, os.Chmod(badRoot, 0700))
	badSource, badDest := filepath.Join(badRoot, "snapshot.db"), filepath.Join(badRoot, "unwanted")
	upgradeProcessMust(t, os.WriteFile(badSource, contents, 0400))
	run(badDest, badSource, result.SHA, 1)
	upgradeProcessNamed(t, badRoot, "snapshot.db")
	run(target, source, proof.SHA, 1)
	after, err := os.ReadFile(source)
	upgradeProcessMust(t, err)
	if !bytes.Equal(raw, after) || !os.SameFile(original, upgradeProcessMode(t, source, 0400)) {
		t.Fatal("source bytes or identity changed")
	}
	final, err := os.ReadFile(output)
	upgradeProcessMust(t, err)
	if !bytes.Equal(contents, final) {
		t.Fatal("published DB changed after native reads or refusal")
	}
	upgradeProcessNamed(t, parent, "migrated", "reserved", "snapshot.db")
	upgradeProcessNamed(t, state, "noust.db")
	upgradeProcessNamed(t, home)
}
