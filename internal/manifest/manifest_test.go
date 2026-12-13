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
	"slices"
	"strings"
	"testing"
)

func read(t *testing.T, source string) *Document {
	t.Helper()
	d, err := ParseJSON([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func planFor(t *testing.T, source string, in Inventory) Plan {
	t.Helper()
	plan, err := read(t, source).Preview(in)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func intPtr(n int) *int { return &n }

const basic = `{
  "version":1,"name":"Shop preview",
  "projects":[{"team":"ACME","project":"web","environments":["Production","staging","staging"]}],
  "applications":[{"domain":" Shop.EXAMPLE.TEST ","source":"https://example.test/shop.git","branch":"main",
    "port":3000,"team":"acme","project":"web","environment":"production",
    "env":{"KEY":{"from_file":"NEVER_OPEN_THIS"},"API_URL":"SAMPLE_VALUE","ON":true,"N":1.5,"REF":{"from_env":"DO_NOT_READ"}},
    "domains":["www.shop.example.test","SHOP.EXAMPLE.TEST","www.shop.example.test"],
    "limits":{"memory_max_mb":512},"health":{"path":"/health","timeout":30},
    "databases":[{"engine":"pg","name":"inventory"},{"engine":"valkey"}],
    "backups":{"schedule":"daily"}}]
}`

func TestValidationAndNormalization(t *testing.T) {
	d := read(t, basic)
	if got := d.Summary(); got != (Summary{Version: 1, Projects: 1, Applications: 1, Variables: 5, References: 2}) {
		t.Fatal(got)
	}
	a := d.apps[0]
	if a.domain != "shop.example.test" || a.appType != "auto" || !slices.Equal(a.aliases, []string{"www.shop.example.test"}) ||
		!slices.Equal(d.projects[0].environments, []string{"production", "staging"}) ||
		!slices.Equal(a.names, []string{"API_URL", "KEY", "N", "ON", "REF"}) ||
		*a.port != 3000 || a.limits.CPUPercent != nil || *a.limits.MemoryMB != 512 ||
		*a.backups.RetentionCount != 7 || *a.backups.RetentionDays != 30 || !a.backups.IncludeDatabases {
		t.Fatal("normalization mismatch")
	}
	in := EmptyInventory()
	in.Local.Teams["acme"] = true
	result, err := d.Preview(in)
	if err != nil {
		t.Fatal(err)
	}
	kinds := []string{}
	for _, a := range result.Actions {
		kinds = append(kinds, a.Kind)
	}
	if !slices.Equal(kinds, []string{"project.create", "environment.create", "app.create", "app.domain", "app.database", "app.backups"}) ||
		!result.Actions[2].Unverified || result.Actions[4].Summary != "create a redis database for it" {
		t.Fatalf("bad action order: %v", result)
	}
	for _, needle := range []string{"SAMPLE_VALUE", "NEVER_OPEN_THIS", "DO_NOT_READ"} {
		if strings.Contains(fmt.Sprintf("%#v %#v", d, result), needle) {
			t.Fatal("retained variable value")
		}
	}
	if len(in.Local.Projects) != 0 || len(in.Local.Applications) != 0 {
		t.Fatal("modified inventory")
	}
}

func TestFormAndBounds(t *testing.T) {
	cases := []struct{ input, field string }{
		{`{}`, "version"}, {`{"version":2}`, "version"}, {`{"version":true}`, "version"},
		{`{"version":1,"unknown":null}`, "unknown"},
		{`{"version":1,"Version":1}`, "Version"},
		{`{"version":1,"applications":[{}]}`, "applications[0].domain"},
		{`{"version":1,"applications":[{"domain":"bad name"}]}`, "applications[0].domain"},
		{`{"version":1,"applications":[{"domain":"a.test","domains":["a-.test"]}]}`, "applications[0].domains[0]"},
		{`{"version":1,"applications":[{"domain":"a.test","domains":["*.test"]}]}`, "applications[0].domains[0]"},
		{`{"version":1,"applications":[{"domain":"a.test","port":true}]}`, "applications[0].port"},
		{`{"version":1,"applications":[{"domain":"a.test","port":1.5}]}`, "applications[0].port"},
		{`{"version":1,"applications":[{"domain":"a.test","health":{"timeout":601}}]}`, "applications[0].health.timeout"},
		{`{"version":1,"applications":[{"domain":"a.test","limits":{"tasks_max":15}}]}`, "applications[0].limits.tasks_max"},
		{`{"version":1,"applications":[{"domain":"a.test","limits":{"memory_mb":5}}]}`, "applications[0].limits.memory_mb"},
		{`{"version":1,"applications":[{"domain":"a.test","limits":{"memory_max_mb":63}}]}`, "applications[0].limits.memory_max_mb"},
		{`{"version":1,"applications":[{"domain":"a.test","limits":{"cpu_quota_percent":6401}}]}`, "applications[0].limits.cpu_quota_percent"},
		{`{"version":1,"applications":[{"domain":"a.test","ssl":null}]}`, "applications[0].ssl"},
		{`{"version":1,"applications":[{"domain":"a.test","source":"x","recipe":"y"}]}`, "applications[0]"},
		{`{"version":1,"applications":[{"domain":"a.test","env":{"KEY":null}}]}`, "applications[0].env.KEY"},
		{`{"version":1,"applications":[{"domain":"a.test","env":{"KEY":{"from_env":"x","from_file":"y"}}}]}`, "applications[0].env.KEY"},
		{`{"version":1,"applications":[{"domain":"a.test","env":{"bad name":"value"}}]}`, "applications[0].env"},
		{`{"version":1,"applications":[{"domain":"a.test","backups":{"schedule":"daily","retention_days":3651}}]}`, "applications[0].backups.retention_days"},
		{`{"version":1,"applications":[{"domain":"a.test","databases":[{"name":"db"}]}]}`, "applications[0].databases[0].engine"},
		{`{"version":1,"applications":[{"domain":"a.test"},{"domain":"A.test"}]}`, "applications[1].domain"},
		{`{"version":1,"projects":[{"team":"bad name","project":"abc"}]}`, "projects[0].team"},
		{`{"version":1,"cron":[{"name":"test"}]}`, "cron[0].command"},
		{`{"version":1,"cron":[{"name":"daily","command":"x","schedule":"daily;" }]}`, "cron[0].schedule"},
		{`{"version":1,"cron":[{"name":"a","command":"x","working_directory":"relative"}]}`, "cron[0].working_directory"},
		{`{"version":1,"cron":[{"name":"a","command":"x","timeout":0}]}`, "cron[0].timeout"},
		{`{"version":1,"cron":[{"name":"a","command":"x"},{"name":"A","command":"x"}]}`, "cron[1].name"},
		{`{"version":1,"servers":[{"name":"a","labels":{"Upper":"x"}}]}`, "servers[0].labels"},
		{`{"version":1,"servers":[{"name":"a"},{"name":"a"}]}`, "servers[1].name"},
		{`{"version":1,"placements":[{"domain":"a","serial":"101%"}]}`, "placements[0].serial"},
		{`{"version":1,"placements":[{"domain":"a","serial":1001}]}`, "placements[0].serial"},
		{`{"version":1,"placements":[{"domain":"a","servers":[1]}]}`, "placements[0].servers[0]"},
		{`{"version":1,"placements":[{"domain":"a","rollback_on_failure":1}]}`, "placements[0].rollback_on_failure"},
		{`{"version":1,"placements":[{"domain":"a"},{"domain":"A"}]}`, "placements[1].domain"},
		{`{"version":1,"ver\u0073ion":1}`, "manifest"},
		{`{"version":1} []`, "manifest"},
		{`{"version":1,"name":"\ud800"}`, "manifest"},
		{`{"version":1,"name":"\udfff"}`, "manifest"},
		{`{"version":1,"name":"\u2028"}`, "name"},
		{strings.Repeat("[", 20) + strings.Repeat("]", 20), "manifest"},
		{string([]byte{0xff}), "manifest"}, {`null`, "manifest"}, {"version: 1", "manifest"},
	}
	for i, tc := range cases {
		d, err := ParseJSON([]byte(tc.input))
		var field *FieldError
		if d != nil || !errors.As(err, &field) || field.Field != tc.field {
			t.Errorf("case %d: expected failure at %q; got %v", i, tc.field, err)
		}
	}
	read(t, `{"version":1,"name":"\ud83d\ude00","applications":[{"domain":"A","port":65535,"limits":{"memory_max_mb":64,"cpu_quota_percent":1,"tasks_max":10000000}}]}`)
	read(t, `{"version":1,"applications":[{"domain":"x"},{"domain":"X","server":"one"}],"cron":[{"name":"x","command":"note"},{"name":"x","command":"note","server":"one"}]}`)
	b := []byte(`{"version":1}`)
	b = append(b, bytes.Repeat([]byte{' '}, MaxBytes-len(b))...)
	if _, err := ParseJSON(b); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseJSON(append(b, ' ')); err == nil {
		t.Fatal("oversize accepted")
	}
}

func TestSectionLimits(t *testing.T) {
	for _, key := range []string{"applications", "cron", "servers", "placements", "env", "labels"} {
		rows := []any{}
		fields := map[string]any{}
		n := 200
		if key == "labels" {
			n = 16
		}
		for i := 0; i <= n; i++ {
			name := fmt.Sprintf("x%d", i)
			fields[name] = "value"
			switch key {
			case "applications", "placements":
				rows = append(rows, map[string]any{"domain": name})
			case "servers":
				rows = append(rows, map[string]any{"name": name})
			case "cron":
				rows = append(rows, map[string]any{"name": name, "command": "x"})
			}
			if i < n-1 {
				continue
			}
			document := map[string]any{"version": 1}
			switch key {
			case "env":
				document["applications"] = []any{map[string]any{"domain": "x", "env": fields}}
			case "labels":
				document["servers"] = []any{map[string]any{"name": "x", "labels": fields}}
			default:
				document[key] = rows
			}
			b, _ := json.Marshal(document)
			_, err := ParseJSON(b)
			if (i < n) != (err == nil) {
				t.Fatalf("section %s size %d: %v", key, i+1, err)
			}
		}
	}
}

// TestReferencePlans uses static expected plans evaluated by the pinned
// Python implementation with an offline transport and RefusingResolver.
func TestReferencePlans(t *testing.T) {
	b, err := os.ReadFile("testdata/plans.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name     string
		Document json.RawMessage
		Plan     Plan
	}
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) < 4 {
		t.Fatal("expected independent cases")
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			got := planFor(t, string(row.Document), inventoryExample())
			if !reflect.DeepEqual(got, row.Plan) {
				t.Fatalf("got %+v\nwant %+v", got, row.Plan)
			}
		})
	}
}

func inventoryExample() Inventory {
	in := EmptyInventory()
	in.Local.Teams["acme"] = true
	in.Local.Projects["acme/web"] = []string{"production"}
	in.Local.Applications["shop.example.test"] = App{
		Source: "https://example.test/shop.git", Type: "nodejs", Branch: "main", Port: intPtr(3000),
		Team: "acme", Project: "web", Environment: "production",
		Aliases: []string{"www.shop.example.test"}, Databases: []Database{{"postgresql", "inventory"}},
	}
	in.Local.Jobs["newsletter"] = Job{Calendar: "*-*-* 00:00:00", Command: CommandFingerprint("report 'two words'"), Enabled: true}
	in.Nodes = map[string]Node{"node-1": {Labels: map[string]string{"env": "prod"}}}
	in.Placements = map[string]Placement{}
	in.Remotes = map[string]*Group{"node-1": {Teams: map[string]bool{"acme": true}, Projects: map[string][]string{"acme/web": {"production"}}, Applications: map[string]App{}, Jobs: map[string]Job{}}}
	return in
}
