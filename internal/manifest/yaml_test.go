// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestYAMLReferencePlans(t *testing.T) {
	// Each marked example was parsed and planned separately by the reference
	// Python parser. The file as a whole MUST fail the single-document check.
	raw, err := os.ReadFile("testdata/manifests.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseYAML(raw); err == nil {
		t.Fatal("accepted multiple examples")
	}
	expected, err := os.ReadFile("testdata/plans.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name     string
		Document json.RawMessage
		Plan     Plan
	}
	if err := json.Unmarshal(expected, &rows); err != nil {
		t.Fatal(err)
	}
	cases := strings.Split(strings.TrimPrefix(string(raw), "--- # "), "\n--- # ")
	if len(cases) != len(rows) {
		t.Fatal("fixture count mismatch")
	}
	for i, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			name, _, found := strings.Cut(cases[i], "\n")
			if !found || name != row.Name {
				t.Fatal("fixture name mismatch")
			}
			d, err := ParseYAML([]byte("--- # " + cases[i]))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(d, read(t, string(row.Document))) {
				t.Fatal("normalization differs from JSON")
			}
			got, err := d.Preview(inventoryExample())
			if err != nil || !reflect.DeepEqual(got, row.Plan) {
				t.Fatal("preview differs from Python")
			}
		})
	}
}

const yamlExample = `version: 1
applications:
  - domain: shop.example.test
    source: https://example.test/shop.git
    env:
      API_KEY: {from_env: SHOP_KEY}
    backups: {schedule: daily}
`

func TestYAMLFormats(t *testing.T) {
	if _, err := ParseJSON([]byte(yamlExample)); err == nil {
		t.Fatal("implicit YAML fallback")
	}
	for _, src := range []string{
		yamlExample, "\ufeff--- # one document\r\n" + strings.ReplaceAll(yamlExample, "\n", "\r\n") + "...\r\n",
		"{version: 1, applications: [{domain: shop.example.test, source: 'https://example.test/shop.git', env: {API_KEY: {from_env: SHOP_KEY}}, backups: {schedule: daily}}]}",
	} {
		d, err := ParseYAML([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if got := d.Summary(); got != (Summary{Version: 1, Applications: 1, Variables: 1, References: 1}) {
			t.Fatal("summary mismatch")
		}
		p, err := d.Preview(EmptyInventory())
		if err != nil || len(p.Actions) != 2 || p.Actions[0].Kind != "app.create" || !p.Actions[0].Unverified || p.Actions[1].Kind != "app.backups" {
			t.Fatal("preview mismatch")
		}
	}
	d, err := ParseYAML([]byte(`version: 1
applications:
- domain: shop.example.test
  env:
    'ON': On
    RATE: 1.5
    TEXT: |-
      PRIVATE_7719
      private
    REF: {from_file: /private/PRIVATE_7719}
  backups:
    schedule: weekly
    retention_count: ~
    retention_days: null
    include_databases: Yes
cron:
- name: report
  command: >-
    report
    PRIVATE_7719
  enabled: OFF
`))
	if err != nil {
		t.Fatal(err)
	}
	b := d.apps[0].backups
	if !b.IncludeDatabases || b.RetentionCount != nil || b.RetentionDays != nil || d.jobs[0].Enabled ||
		d.jobs[0].Command != CommandFingerprint("report PRIVATE_7719") {
		t.Fatal("YAML scalar mismatch")
	}
	p, err := d.Preview(inventoryExample())
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal([]any{d, d.Summary(), p})
	if err != nil || bytes.Contains(data, []byte("PRIVATE_7719")) || bytes.Contains(data, []byte("/private/")) {
		t.Fatal("leaked private input")
	}
}

func TestYAMLRejections(t *testing.T) {
	cases := []string{
		"", " ", "---\n...", "version: 1\n---", "version: 1\n---\nversion: 1", "version: 1\n...\ntrailing",
		"version: 1\nversion: 1", "version: 1\n\"v\\u0065rsion\": 1", "version: 1\n'PRIVATE_7719': abc",
		"version: true", "version: 1.0", "version: 01", "version: 0x1", "version: !!int 1", "version: ! 1",
		"version: 1\nname: 2026-01-02", "version: 1\nname: 1:25", "version: 1\nname: .nan",
		"version: 1\nname: 'PRIVATE_7719", "version: 1\nname: \"\\uD800\"", "version: 1\x00", "version: 1\xff",
		"version: 1\nname: &PRIVATE_7719 test", "version: 1\nname: *PRIVATE_7719",
		"version: 1\nname: !include /private/PRIVATE_7719", "version: 1\nname: !!str PRIVATE_7719",
		"version: 1\napplications: !!seq []", "!!map {version: 1}", "version: 1\n<<: {name: demo}",
		"%TAG !e! tag:example.org,2026:\n---\nversion: 1", "%YAML 1.1\n---\nversion: 1",
		"version: 1\nname: &a [*a, *a]", "version: 1\n---\na: &a [1]\nb: &b [*a,*a,*a]\nc: [*b,*b,*b]",
		"version: 1\n? [name, bad]\n: PRIVATE_7719", "version: 1\n42: bad",
		"version: 1\napplications: [{domain: a.test, env: {on: x}}]",
		"version: 1\napplications: [{domain: a.test, env: {A: PRIVATE_7719, 'A': 4}}]",
		"version: 1\napplications: [{domain: a.test, env: {A: {from_env: PRIVATE_7719, from_file: null}}}]",
		"version: 1\napplications: [{domain: a.test, env: {PRIVATE_7719: null}}]",
		"version: 1\napplications: [{domain: a.test, env: {A: {from_env: null}}}]",
		"version: 1\napplications: [{domain: a.test, env: {A: !!binary QQ==}}]",
		"version: 1\napplications: [{domain: a.test, env: {A: .Inf}}]",
		"version: 1\napplications: [{domain: a.test, ssl: null}]",
		"version: 1\napplications: [{domain: a.test, port: '80'}]",
		"version: 1\napplications: [{domain: a.test, limits: {tasks_max: 15}}]",
		"version: 1\napplications: [{domain: a.test, source: x, recipe: y}]",
		"version: 1\napplications: [{domain: x}, {domain: X}]",
		"version: 1\ncron: [{name: X, command: report}, {name: x, command: PRIVATE_7719}]",
		"version: 1\ncron: [{name: x, command: PRIVATE_7719, enabled: 'no'}]",
		"version: 1\nservers: [{name: node, labels: {key: a, key: b}}]",
		"version: 1\nplacements: [{domain: x, serial: 101%}]",
	}
	for i, data := range cases {
		d, err := ParseYAML([]byte(data))
		var field *FieldError
		if d != nil || !errors.As(err, &field) {
			t.Errorf("case %d: expected a closed failure", i)
			continue
		}
		b, marshalErr := json.Marshal(err)
		if marshalErr != nil || bytes.Contains(b, []byte("PRIVATE_7719")) || strings.Contains(err.Error(), "PRIVATE_7719") {
			t.Errorf("case %d: input in error", i)
		}
	}
}

func TestYAMLLimits(t *testing.T) {
	full := "version: 1 #" + strings.Repeat("x", MaxBytes-len("version: 1 #"))
	if _, err := ParseYAML([]byte(full)); err != nil {
		t.Fatal(err)
	}
	large := "version: 1\napplications: [{domain: x, env: {A: " + strings.Repeat("x", maxYAMLScalar) + "}}]"
	if _, err := ParseYAML([]byte(large)); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{
		full + " ", strings.Replace(large, "A: ", "A: x", 1),
		"version: 1 #" + strings.Repeat(",", maxYAMLSeparators+1),
		"version: 1\nname: " + strings.Repeat("[", 1000) + "x" + strings.Repeat("]", 1000),
		"version: 1\nname:\n" + strings.Repeat("- ", 1000) + "x",
	} {
		if _, err := ParseYAML([]byte(data)); err == nil {
			t.Fatal("missing limit")
		}
	}
	var b strings.Builder
	b.WriteString("version: 1\napplications:\n")
	for i := 0; i < MaxEntries; i++ {
		fmt.Fprintf(&b, "- domain: app%d.test\n", i)
	}
	if _, err := ParseYAML([]byte(b.String())); err != nil {
		t.Fatal(err)
	}
	b.WriteString("- domain: extra.test\n")
	if _, err := ParseYAML([]byte(b.String())); err == nil {
		t.Fatal("accepted oversized list")
	}
}

func FuzzParseYAML(f *testing.F) {
	for _, s := range []string{yamlExample, "version: 1", "version: true", "---\na: *b", "version: 1\n---\n", "version: 1\nname: !str x", "version: 1\napplications: [{domain: x}]"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		d, err := ParseYAML([]byte(src))
		if err != nil {
			if d != nil {
				t.Fatal("partial document")
			}
			return
		}
		p, err := d.Preview(inventoryExample())
		if err != nil {
			t.Fatal(err)
		}
		q, err := d.Preview(inventoryExample())
		if err != nil || !reflect.DeepEqual(p, q) {
			t.Fatal("unstable result")
		}
	})
}
