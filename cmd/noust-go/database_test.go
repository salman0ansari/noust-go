// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	db "github.com/salman0ansari/noust-go/internal/dbplan"
)

func databaseSample(t *testing.T, op string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/postgres-" + op + ".json")
	if err != nil {
		t.Fatal(err)
	}
	pins := map[string]string{
		"provision":    "6221ac50a4e715133e84b17ddf42681ce3593933c0a8d5b69270249632548f1b",
		"restore-copy": "df2835d092200fd5be1ac6a772a04ab5c81abd9294b2eadd708cc712699fb23b",
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != pins[op] {
		t.Fatal("changed reference fixture")
	}
	return raw
}

func databaseArgs(raw []byte) []string {
	return []string{"plan-local", "-", "--sha256", fmt.Sprintf("%x", sha256.Sum256(raw))}
}

func databaseProbe(t *testing.T, args []string, raw []byte, want int) []byte {
	t.Helper()
	var out, diagnostic bytes.Buffer
	code := runDatabase(context.Background(), args, bytes.NewReader(raw), &out, &diagnostic)
	if code != want || (code == 0) != (diagnostic.Len() == 0) || (code != 0) != (out.Len() == 0) {
		t.Fatalf("database preview exit %d, expected %d with output on one stream", code, want)
	}
	for _, private := range []string{"PRIVATE", "worker.example.test", "worker_example_test_user", "material_recorded", "owner_domain", "observed_sha256", "scratch_free_bytes", "access_token"} {
		if strings.Contains(out.String()+diagnostic.String(), private) {
			t.Fatal("unexpected raw input in output")
		}
	}
	return out.Bytes()
}

func TestDatabasePlanReports(t *testing.T) {
	t.Setenv("NOUST_DATA_DIR", "/must-not-open-PRIVATE")
	for _, op := range []string{"provision", "restore-copy"} {
		raw := databaseSample(t, op)
		args := databaseArgs(raw)
		data := databaseProbe(t, args, raw, 0)
		var got databaseReport
		var fields map[string]any
		if json.Unmarshal(data, &got) != nil || json.Unmarshal(data, &fields) != nil || !got.PreviewOnly || !got.Synthetic ||
			got.Operation != op || got.FixtureSHA256 != args[3] || got.Engine != "postgresql" || got.RunningVersion != "17.2" || got.Database != "worker_example_test_db" {
			t.Fatal("incorrect or unsafe PostgreSQL review")
		}
		if op == "provision" {
			if len(fields) != 10 || got.DatabaseExists || got.RoleExists || got.Copy != nil || !slices.Equal(got.WouldWrite, []db.Mutation{
				db.StageRoleMaterial, db.RecordRoleOwner, db.TrackDatabase, db.CreateRole, db.CreateOwnedDatabase, db.GrantAccess,
			}) {
				t.Fatal("wrong provision review")
			}
		} else if len(fields) != 11 || !got.DatabaseExists || !got.RoleExists || got.Copy == nil || got.Copy.Name != "worker_example_test_db_restored_20240229_2" ||
			!got.Copy.Detached || !got.Copy.Isolated || !slices.Equal(got.WouldWrite, []db.Mutation{db.CreateCopy, db.LoadIsolated, db.TrackDetachedCopy}) {
			t.Fatal("wrong isolated copy review")
		}
		// Object order and insignificant whitespace are flexible. The digest
		// is always over the exact transport and must change accordingly.
		var sorted map[string]any
		if json.Unmarshal(raw, &sorted) != nil {
			t.Fatal("invalid sample")
		}
		reordered, err := json.Marshal(sorted)
		if err != nil {
			t.Fatal(err)
		}
		databaseProbe(t, args, reordered, 1)
		databaseProbe(t, databaseArgs(reordered), reordered, 0)
		if !bytes.Equal(data, databaseProbe(t, args, raw, 0)) {
			t.Fatal("same fixture produced unstable output")
		}
	}
}

func TestDatabasePlanInput(t *testing.T) {
	raw := databaseSample(t, "restore-copy")
	bad := func(data []byte) { t.Helper(); databaseProbe(t, databaseArgs(data), data, 1) }
	for _, pair := range [][2]string{
		{"noust-db-lab-v1", "other"},
		{`"synthetic": true`, `"synthetic": false`},
		{`"synthetic": true`, `"synthetic": true,"synthetic": true`},
		{`"synthetic": true`, `"synth\u0065tic": true,"synthetic": true`},
		{`"synthetic": true`, `"SYNTHETIC": true`},
		{`"operation":`, `"PRIVATE": 1,"operation":`},
		{`"operation": "restore-copy"`, `"operation": "provision"`},
		{`"operation": "restore-copy"`, `"operation": "replace"`},
		{`"request": {`, `"request": {"host":"PRIVATE",`},
		{`"request": {`, `"request": {"password":"PRIVATE",`},
		{`"request": {`, `"request": {"sql":"PRIVATE",`},
		{`"app_id": 1002`, `"app_id": 1003`},
		{`"project_id": 11`, `"project_id": 11,"project_id": 11`},
		{`"app_id": 1002`, `"app_id": 9007199254740992`},
		{`"version": "17"`, `"version": "16"`},
		{`"complete": true`, `"complete": false`},
		{`"administrator": true`, `"administrator": false`},
		{`"owner_recorded": true`, `"owner_recorded": false`},
		{`"linked_elsewhere": false,`, ``},
		{`"elevated": false`, `"elevated": true`},
		{`"elevated": false`, `"elevated": null`},
		{`"elevated": false`, `"elevated": false,"elevated":false`},
		{`"role":`, `"username":`},
		{`"observed_bytes": 4096`, `"observed_bytes": 4095`},
		{`"restore_tested": true`, `"restore_tested": false`},
		{`"scratch_free_bytes": 67117057`, `"scratch_free_bytes": 67117056`},
		{`"names_complete": true`, `"names_complete": false`},
		{`"occupied": [`, `"occupied": ["PRIVATE",`},
	} {
		changed := bytes.Replace(raw, []byte(pair[0]), []byte(pair[1]), 1)
		if bytes.Equal(changed, raw) {
			t.Fatalf("outdated negative case %q", pair[0])
		}
		bad(changed)
	}
	bad(nil)
	bad([]byte("null"))
	bad([]byte{0xff})
	bad(raw[:len(raw)-2])
	bad(append(slices.Clone(raw), raw...))
	bad(bytes.ReplaceAll(raw, []byte("worker.example.test"), []byte("worker.example.org")))
	provision := databaseSample(t, "provision")
	bad(bytes.Replace(provision, []byte(`"records": []`), []byte(`"records": null`), 1))
	bad(bytes.Replace(provision, []byte(`"roles": []`), []byte(`"roles": [{},{}]`), 1))
	bad(bytes.Replace(provision, []byte(`"provision"`), []byte(`"restore-copy"`), 1))
	exact := append(slices.Clone(raw), bytes.Repeat([]byte(" "), databaseLimit-len(raw))...)
	databaseProbe(t, databaseArgs(exact), exact, 0)
	bad(append(exact, ' '))
}

type failedDatabaseIO struct{}

func (failedDatabaseIO) Read([]byte) (int, error)  { return 0, fmt.Errorf("PRIVATE read") }
func (failedDatabaseIO) Write([]byte) (int, error) { return 0, fmt.Errorf("PRIVATE write") }

func TestDatabasePlanBoundaries(t *testing.T) {
	raw := databaseSample(t, "provision")
	args := databaseArgs(raw)
	for _, bad := range [][]string{{"restore"}, {"apply"}, {"plan-local", "PRIVATE-file", "--sha256", args[3]},
		args[:3], {args[0], "-", "--sha256", "short"}, {args[0], "-", "--sha256", strings.Repeat("x", 64)},
		{args[0], "-", "--sha256", strings.ToUpper(args[3])}, append(slices.Clone(args), "--apply")} {
		databaseProbe(t, bad, raw, 2)
	}
	for _, help := range [][]string{nil, {"help"}, {"--help"}, {"plan-local", "-h"}} {
		if string(databaseProbe(t, help, nil, 0)) != databaseHelp {
			t.Fatal("missing help")
		}
	}
	var diag bytes.Buffer
	if runDatabase(context.Background(), args, failedDatabaseIO{}, io.Discard, &diag) != 1 ||
		runDatabase(context.Background(), args, bytes.NewReader(raw), failedDatabaseIO{}, &diag) != 1 ||
		runDatabase(context.Background(), nil, nil, failedDatabaseIO{}, &diag) != 1 || strings.Contains(diag.String(), "PRIVATE") {
		t.Fatal("I/O error was exposed or ignored")
	}
	source := bytes.NewReader(bytes.Repeat([]byte(" "), databaseLimit+8193))
	if runDatabase(context.Background(), args, source, io.Discard, io.Discard) != 1 || source.Len() != 8192 {
		t.Fatal("stdin consumption is not bounded")
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan int, 1)
	go func() { result <- runDatabase(ctx, args, reader, io.Discard, io.Discard) }()
	if _, err := writer.Write(raw[:1]); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case code := <-result:
		if code != 1 {
			t.Fatal("cancelled partial input produced a plan")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation blocked on stdin")
	}
}
