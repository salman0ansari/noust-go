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
)

const variablePin = "a0b140e6670f4cd95b300351d264feb2fbd7d5784e9374fe83f4900c445f619b"

func variableSample(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/variables.json")
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(b)) != variablePin {
		t.Fatal("variable fixture missing or changed")
	}
	return b
}

func variableProbe(t *testing.T, data []byte, pin string, want int) []byte {
	t.Helper()
	if pin == "" {
		pin = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	args := []string{"plan-local", "-", "--sha256", pin}
	var out, stderr bytes.Buffer
	got := runVariables(context.Background(), args, bytes.NewReader(data), &out, &stderr)
	if got != want || (got == 0) != (stderr.Len() == 0) || (got != 0) != (out.Len() == 0) {
		t.Fatalf("variable review exit %d; expected %d and output on one stream", got, want)
	}
	for _, s := range []string{"PRIVATE", "portal.example.test", "app_id", "owner", "DISPLAY_SOURCE", "ENV_LABEL", "THEME_DEFAULT", "UNUSED_ROW", "BRANCH"} {
		if strings.Contains(out.String()+stderr.String(), s) {
			t.Fatal("reported source evidence or private input")
		}
	}
	return out.Bytes()
}

func TestVariablesReview(t *testing.T) {
	raw := variableSample(t)
	const want = `{"preview_only":true,"synthetic":true,"metadata_only":true,"added":["ASSET_PATH","DISPLAY_NAME"],"removed":["OLD_SETTING"],"runtime":["DISPLAY_NAME","LOG_STYLE"],"build_only":["ASSET_PATH","COLOR_MODE"],"hide_from_build":["LOG_STYLE"],"rows":["ASSET_PATH","COLOR_MODE","DISPLAY_NAME","LOG_STYLE"],"bindings":[{"name":"ASSET_PATH","audience":"build","source":"literal","retained":false,"via":[]},{"name":"COLOR_MODE","audience":"build","source":"reference","retained":true,"via":[]},{"name":"DISPLAY_NAME","audience":"both","source":"reference","retained":false,"via":["project","environment","app"]},{"name":"LOG_STYLE","audience":"runtime","source":"literal","retained":false,"via":[]}]}`
	if got := string(variableProbe(t, raw, variablePin, 0)); got != want+"\n" {
		t.Fatal("wrong metadata placement or provenance")
	}
	var reordered map[string]any
	if err := json.Unmarshal(raw, &reordered); err != nil {
		t.Fatal(err)
	}
	compact, err := json.Marshal(reordered)
	if err != nil {
		t.Fatal(err)
	}
	variableProbe(t, compact, variablePin, 1)
	if got := string(variableProbe(t, compact, "", 0)); got != want+"\n" {
		t.Fatal("review changed with object order")
	}
	// An explicit empty replacement removes only effective prior names;
	// the non-build row absent from file_names is stale, not a removal.
	var f variableFixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	f.Inventory.Desired = f.Inventory.Desired[:0]
	f.Inventory.Overrides = f.Inventory.Overrides[:0]
	empty, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(variableProbe(t, empty, "", 0)); got != `{"preview_only":true,"synthetic":true,"metadata_only":true,"added":[],"removed":["COLOR_MODE","LOG_STYLE","OLD_SETTING"],"runtime":[],"build_only":[],"hide_from_build":[],"rows":[],"bindings":[]}`+"\n" {
		t.Fatal("empty desired set misreported")
	}
}

func TestVariablesReject(t *testing.T) {
	raw := variableSample(t)
	for _, pair := range [][2]string{
		{"noust-vars-lab-v1", "unknown"},
		{`"synthetic": true`, `"synthetic":false`},
		{`"synthetic": true`, `"synthetic":true, "syntheti\u0063":true`},
		{`"complete": true`, `"complete":false`},
		{`"builds": true`, `"builds":false`},
		{`"commit": false,`, ""},
		{`"branch": true`, `"branch":false`},
		{`"port": false`, `"PORT":false`},
		{`"release": false`, `"release":null`},
		{`"team_id": 1`, `"team_id":1, "team_id":1`},
		{`"project_id": 11`, `"project_id":12`},
		{`"owner": 11`, `"owner":10`},
		{`"owner": 111`, `"owner":111, "value":"PRIVATE"`},
		{`"source": {`, `"source":{"expression":"PRIVATE",`},
		{`"source": {`, `"source":{"provider":"PRIVATE",`},
		{`"source": {`, `"source":{"sha256":"PRIVATE",`},
		{`"file_names": [`, `"file_names":["COLOR_MODE",`},
		{`"file_names": [`, `"file_names":["NOUST_URL",`},
		{`"file_names": [`, `"file_names":["PRIVATE/path",`},
		{`"overrides": [`, `"overrides":[{"name":"ASSET_PATH","audience":"both"},`},
		{`"scope": "app", "name": "BRANCH"`, `"scope":"project","name":"DISPLAY_SOURCE"`},
		{`"scope": "app", "name": "BRANCH"`, `"scope":"app","name":"PRIVATE"`},
		// The server still has DISPLAY_SOURCE. It must not be used as a
		// fallback when the named project source was not declared.
		{`"name": "DISPLAY_SOURCE"`, `"name":"DIFFERENT"`},
		{`"kind": "retain"`, `"kind":"reference","scope":"project","name":"THEME_DEFAULT"`},
		{`"kind": "retain"`, `"kind":"retain","name":"PRIVATE"`},
		{`"name": "ASSET_PATH"`, `"name":"LOG_STYLE"`},
		{`"app_id": 1002`, `"app_id":1002.0`},
		{`"shared": [`, `"shared":[null,`},
	} {
		b := bytes.Replace(raw, []byte(pair[0]), []byte(pair[1]), 1)
		if bytes.Equal(b, raw) {
			t.Fatalf("stale negative fixture: %q", pair[0])
		}
		variableProbe(t, b, "", 1)
	}
	for _, pair := range [][2]string{{"portal.example.test", "portal.example.com"}, {"portal.example.test", "UPPER.test"}, {"1002", "9007199254740992"}} {
		variableProbe(t, bytes.ReplaceAll(raw, []byte(pair[0]), []byte(pair[1])), "", 1)
	}
	for _, data := range [][]byte{nil, []byte("null"), append(slices.Clone(raw), '[', ']'), append(slices.Clone(raw), 0xff)} {
		variableProbe(t, data, "", 1)
	}
}

type shortReviewWriter struct{}

func (shortReviewWriter) Write([]byte) (int, error) { return 0, nil }

func TestVariablesBoundary(t *testing.T) {
	raw := variableSample(t)
	args := []string{"plan-local", "-", "--sha256", variablePin}
	for _, argv := range [][]string{{"set", "PRIVATE"}, {"plan-local", "PRIVATE", "--sha256", variablePin}, args[:3], append(args, "--apply"), {"plan-local", "-", "--sha256", strings.ToUpper(variablePin)}} {
		src := bytes.NewReader(raw)
		var out, stderr bytes.Buffer
		if runVariables(context.Background(), argv, src, &out, &stderr) != 2 || src.Len() != len(raw) || out.Len() != 0 || strings.Contains(stderr.String(), "PRIVATE") {
			t.Fatal("invalid invocation read data or echoed arguments")
		}
	}
	for _, argv := range [][]string{{"variables", "--help"}, {"variables", "plan-local", "-h"}} {
		var help bytes.Buffer
		if run(context.Background(), argv, &help, io.Discard) != 0 || !strings.Contains(help.String(), "synthetic names") {
			t.Fatal("missing native help")
		}
	}
	exact := append(slices.Clone(raw), bytes.Repeat([]byte(" "), reviewLimit-len(raw))...)
	variableProbe(t, exact, "", 0)
	variableProbe(t, append(exact, ' '), "", 1)
	src := bytes.NewReader(bytes.Repeat([]byte(" "), reviewLimit+19))
	if runVariables(context.Background(), args, src, io.Discard, io.Discard) != 1 || src.Len() != 18 {
		t.Fatal("stdin not bounded to the cap and one lookahead byte")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	src = bytes.NewReader(raw)
	if runVariables(ctx, args, src, io.Discard, io.Discard) != 1 || src.Len() != len(raw) {
		t.Fatal("cancelled command consumed input")
	}
	if runVariables(context.Background(), args, src, shortReviewWriter{}, io.Discard) != 1 {
		t.Fatal("short output marked successful")
	}
}
