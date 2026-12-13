// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/manifest"
)

const manifestSample = `{"version":1,"applications":[{"domain":"private.example.test","source":"https://private.example.test/app","env":{"PRIVATE_NAME":"PRIVATE_VALUE","PRIVATE_VAR":{"from_env":"PRIVATE_ENV"},"PRIVATE_FILE":{"from_file":"PRIVATE_PATH"}}}]}`

func TestManifestReport(t *testing.T) {
	t.Setenv("NOUST_DATA_DIR", "/does/not/exist")
	t.Setenv("PRIVATE_ENV", "PRIVATE_RESOLUTION")
	run := func(args, document string, expect int) string {
		t.Helper()
		var out, stderr bytes.Buffer
		got := runManifest(context.Background(), strings.Fields(args), strings.NewReader(document), &out, &stderr)
		if got != expect || stderr.Len() > 0 || out.Len() == 0 || strings.Contains(strings.ToLower(out.String()), "private") {
			t.Fatalf("%s: unexpected status %d, stderr or unredacted result", args, got)
		}
		return out.String()
	}
	var v manifestValidation
	raw := run("validate - --json", manifestSample, 0)
	if err := json.Unmarshal([]byte(raw), &v); err != nil || !v.Valid || v.Version != 1 || v.Applications != 1 || v.Variables != 3 || v.References != 2 {
		t.Fatal("invalid counts")
	}
	if !strings.Contains(run("validate -", manifestSample, 0), "Valid v1") {
		t.Fatal("expected text summary")
	}
	raw = run("plan - --empty --check --json", manifestSample, 2)
	if raw != run("plan --json --empty -", strings.ReplaceAll(manifestSample, "PRIVATE_VALUE", "PRIVATE_ALTERNATIVE"), 0) {
		t.Fatal("preview exposed a variable value or was unstable")
	}
	var m manifestPreview
	if err := json.Unmarshal([]byte(raw), &m); err != nil || m.Inventory != "empty" || !m.DryRun || len(m.Digest) != 64 || m.Changes != 1 || m.Counts["app.create"] != 1 || m.Unverified != 1 || m.Complete {
		t.Fatalf("invalid preview: %+v", m)
	}
	if !strings.Contains(run("plan --empty -", manifestSample, 0), "Incomplete preview") {
		t.Fatal("unverified action went unlabelled")
	}
	if !strings.Contains(run("plan --empty --check -", `{"version":1}`, 0), "0 changes") {
		t.Fatal("expected empty result")
	}
	if !strings.Contains(run("--help", "", 0), "--format=yaml") {
		t.Fatal("missing help")
	}
}

type badManifestIO struct{}

func (badManifestIO) Read([]byte) (int, error)  { return 0, errors.New("PRIVATE_READ") }
func (badManifestIO) Write([]byte) (int, error) { return 0, errors.New("PRIVATE_WRITE") }

func TestManifestRefusals(t *testing.T) {
	for _, args := range []string{"apply -", "export", "plan -", "plan - --empty --empty", "plan - --empty --check --check", "validate --check -", "validate - --empty", "validate PRIVATE_FILE", "validate - -", "validate - --json --json", "validate - --format=YAML", "validate --format= -", "plan - --empty --format=yaml --format=json", "validate - --format=yaml --format=yaml", "validate - --format=PRIVATE"} {
		var out, stderr bytes.Buffer
		reader := strings.NewReader(manifestSample)
		code := runManifest(context.Background(), strings.Fields(args), reader, &out, &stderr)
		if code != 2 || reader.Len() != len(manifestSample) || out.Len() != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), "PRIVATE") {
			t.Fatal("invalid command accepted or stdin read")
		}
	}
	for _, input := range []io.Reader{badManifestIO{}, strings.NewReader(`{"version":1,"PRIVATE_FIELD":9}`), strings.NewReader(`{"version":1,"PRIVATE_FIELD.key":9}`), strings.NewReader(`{"version":1,"applications":[{"domain":"shop.example.test","env":{"PRIVATE_VAR":null}}]}`), strings.NewReader(`{"version":1,"version":1}`), strings.NewReader("version: 1"), strings.NewReader(strings.Repeat(" ", manifest.MaxBytes+1))} {
		var out, stderr bytes.Buffer
		if runManifest(context.Background(), []string{"validate", "-"}, input, &out, &stderr) != 1 || out.Len() != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), "PRIVATE") {
			t.Fatal("malformed input or a private value was accepted")
		}
	}
	var stderr bytes.Buffer
	if runManifest(context.Background(), []string{"validate", "-", "--json"}, strings.NewReader(manifestSample), badManifestIO{}, &stderr) != 1 || strings.Contains(stderr.String(), "PRIVATE") {
		t.Fatal("output error")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	got := make(chan int, 1)
	go func() { got <- runManifest(ctx, []string{"validate", "-"}, r, io.Discard, io.Discard) }()
	select {
	case code := <-got:
		if code != 1 {
			t.Fatal(code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("interrupted stdin did not stop")
	}
}

func TestManifestFormatsRequireExplicitSelection(t *testing.T) {
	const equivalent = `version: 1
applications:
- domain: private.example.test
  source: https://private.example.test/app
  env:
    PRIVATE_NAME: PRIVATE_VALUE
    PRIVATE_VAR: {from_env: PRIVATE_ENV}
    PRIVATE_FILE: {from_file: PRIVATE_PATH}
`
	run := func(args, input string, want int) string {
		t.Helper()
		var out, stderr bytes.Buffer
		code := runManifest(context.Background(), strings.Fields(args), strings.NewReader(input), &out, &stderr)
		if code != want || (out.Len() == 0) != (want == 1) || (stderr.Len() > 0) != (want == 1) ||
			strings.Contains(strings.ToLower(out.String()+stderr.String()), "private") {
			t.Fatalf("%s: bad status (%d), output stream or secret exposure", args, code)
		}
		return out.String()
	}
	for _, tt := range []struct {
		args   string
		status int
	}{{"validate -", 0}, {"validate - --json", 0}, {"plan --empty - --json", 0}, {"plan - --empty --check", 2}, {"plan - --empty --check --json", 2}} {
		ref := run(tt.args, manifestSample, tt.status)
		if run(tt.args+" --format=json", manifestSample, tt.status) != ref || run(tt.args+" --format=yaml", equivalent, tt.status) != ref {
			t.Errorf("%s: equivalent YAML and JSON reports differ", tt.args)
		}
	}
	for _, flags := range []string{"", " --format=json"} {
		run("validate -"+flags, equivalent, 1)
	}
	for _, invalid := range []string{
		"version: 1\nPRIVATE_KEY: value\n", "version: 1\nversion: 1\n",
		"version: 1\nname: !private tag", "version: 1\nname: &PRIVATE foo\n",
		"version: 1\n---\nversion: 1", "version: 1\nname: [PRIVATE",
		"version: 1\nname: PRIVATE" + strings.Repeat("a", manifest.MaxBytes),
	} {
		run("plan - --empty --format=yaml --json", invalid, 1)
	}
}
