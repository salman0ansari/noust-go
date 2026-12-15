// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestStaticPreviewReference(t *testing.T) {
	data, err := os.ReadFile("testdata/static_plans.json")
	if err != nil {
		t.Fatal(err)
	}
	var ref struct {
		Source   string
		Teams    map[string]bool
		Projects map[string][]string
		Cases    []struct {
			Name, YAML string
			Document   json.RawMessage
			Recorded   []StaticApp
			Plan       Plan
		}
	}
	if err := json.Unmarshal(data, &ref); err != nil {
		t.Fatal(err)
	}
	// Counts are Go's stricter classification, not fields in Python's Plan.
	cases := []struct {
		name                         string
		matched, missing, wrongOwner int
		complete                     bool
	}{
		{"missing", 0, 1, 0, false},
		{"registered", 1, 0, 0, true},
		{"wrong-team", 0, 0, 1, false},
		{"wrong-project", 0, 0, 1, false},
		{"wrong-environment", 0, 0, 1, false},
		{"unknown-team", 0, 1, 0, false},
		{"new-owners", 0, 2, 0, false},
		{"mixed", 1, 1, 2, false},
	}
	if ref.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || len(ref.Cases) != len(cases) {
		t.Fatal("wrong reference")
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := ref.Cases[i]
			in := StaticInventory{Teams: ref.Teams, Projects: ref.Projects, Applications: c.Recorded}
			before, _ := json.Marshal(in)
			yaml, err := ParseYAML([]byte(c.YAML))
			if err != nil || c.Name != tc.name {
				t.Fatalf("unexpected fixture: %v", err)
			}
			for _, doc := range []*Document{yaml, read(t, string(c.Document))} {
				if !doc.StaticAppsOnly() || doc.ProjectsOnly() {
					t.Fatal("incorrect comparison mode")
				}
				report, err := doc.PreviewStatic(in)
				if err != nil || !reflect.DeepEqual(report.Plan, c.Plan) {
					t.Fatalf("different from pinned v1 plan: %v %+v", err, report.Plan)
				}
				if report.Matched+report.Missing+report.WrongOwner != doc.Summary().Applications {
					t.Fatal("not every declared app was classified")
				}
				want := fmt.Sprintf(`{"matched":%d,"missing":%d,"wrong_owner":%d,"complete":%t}`,
					tc.matched, tc.missing, tc.wrongOwner, tc.complete)
				if got, err := json.Marshal(report); err != nil || string(got) != want {
					t.Fatalf("unexpected public report %s: %v", got, err)
				}
			}
			if after, _ := json.Marshal(in); !bytes.Equal(before, after) {
				t.Fatal("mutated inventory")
			}
		})
	}
}

const staticRow = `{"domain":"shop.test","team":"east","project":"shop","environment":"production","type":"static"}`

func staticDoc(rows ...string) string {
	return `{"version":1,"applications":[` + strings.Join(rows, ",") + `]}`
}

func staticInventory() StaticInventory {
	return StaticInventory{
		Teams:        map[string]bool{"east": true},
		Projects:     map[string][]string{"east/shop": {"production"}},
		Applications: []StaticApp{{"shop.test", "east", "shop", "production"}},
	}
}

func TestStaticScopeRefusals(t *testing.T) {
	// All are valid in ordinary v1. Never silently ignore unrelated intent,
	// infer missing scope or fold a non-ASCII lookalike into a valid selector.
	docs := []string{
		`{"version":1}`, staticDoc(), `{"version":1,"applications":null}`,
		`{"version":1,"projects":[{"team":"east","project":"shop"}]}`,
		staticDoc(`{"domain":"shop.test"}`),
	}
	for _, extra := range []string{`"name":"unused"`, `"projects":[]`, `"placements":null`, `"cron":[]`, `"servers":[]`} {
		docs = append(docs, strings.Replace(staticDoc(staticRow), "{", "{"+extra+",", 1))
	}
	for _, pair := range []string{`"team":"east",`, `"project":"shop",`, `"environment":"production",`, `,"type":"static"`} {
		docs = append(docs, staticDoc(strings.Replace(staticRow, pair, "", 1)))
	}
	for _, extra := range []string{
		`"source":null`, `"source":"/PRIVATE"`, `"branch":"PRIVATE"`, `"recipe":"PRIVATE"`, `"port":443`,
		`"ssl":false`, `"ssl":true`, `"env":{}`, `"env":{"KEY":{"from_file":"PRIVATE"}}`, `"domains":["shop.test"]`,
		`"limits":{}`, `"health":null`, `"databases":[]`, `"backups":null`, `"server":"PRIVATE"`,
	} {
		docs = append(docs, staticDoc(strings.Replace(staticRow, "{", "{"+extra+",", 1)))
	}
	for _, pair := range [][2]string{
		{"shop.test", "shop.example.com"}, {"shop.test", "test"}, {"shop.test", "aK.test"},
		{"east", "eastK"}, {"production", "production\u00a0"}, {"static", "auto"}, {"static", "STATIC"},
		{"static", " static "}, {`"east"`, "null"}, {`"shop"`, "null"}, {`"production"`, "null"},
	} {
		docs = append(docs, staticDoc(strings.Replace(staticRow, pair[0], pair[1], 1)))
	}
	docs = append(docs, staticDoc(staticRow, `{"domain":"second.test"}`))
	assertRefused := func(doc *Document) {
		t.Helper()
		got, err := doc.PreviewStatic(staticInventory())
		if doc.StaticAppsOnly() || err == nil || strings.Contains(err.Error(), "PRIVATE") || !reflect.DeepEqual(got, StaticPlan{}) {
			t.Fatal("non-static declaration admitted or partial preview returned")
		}
	}
	assertRefused(nil)
	assertRefused(&Document{})
	for _, src := range docs {
		assertRefused(read(t, src))
		yaml, err := ParseYAML([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		assertRefused(yaml)
	}
	for _, parse := range []func([]byte) (*Document, error){ParseJSON, ParseYAML} {
		dup := staticDoc(staticRow, strings.Replace(staticRow, "shop.test", " SHOP.TEST ", 1))
		if doc, err := parse([]byte(dup)); doc != nil || err == nil {
			t.Fatal("duplicate normalized domain")
		}
	}
}

func TestStaticInventoryRefusals(t *testing.T) {
	doc := read(t, staticDoc(staticRow))
	refuse := func(in StaticInventory) {
		t.Helper()
		result, err := doc.PreviewStatic(in)
		if err == nil || err.Error() != "inventory: expected a complete static application inventory" ||
			!reflect.DeepEqual(result, StaticPlan{}) {
			t.Fatal("expected a fixed error with no partial plan")
		}
	}
	for _, change := range []func(*StaticInventory){
		func(i *StaticInventory) { i.Teams = nil },
		func(i *StaticInventory) { i.Projects = nil },
		func(i *StaticInventory) { i.Applications = nil },
		func(i *StaticInventory) { i.Teams["other"] = false },
		func(i *StaticInventory) { i.Teams["PRIVATE"] = true },
		func(i *StaticInventory) { delete(i.Teams, "east") },
		func(i *StaticInventory) { delete(i.Projects, "east/shop") },
		func(i *StaticInventory) { i.Projects["shop"] = []string{"production"} },
		func(i *StaticInventory) { i.Projects["east/shop/other"] = []string{"production"} },
		func(i *StaticInventory) { i.Projects["east/shop"] = []string{"staging"} },
		func(i *StaticInventory) { i.Projects["east/shop"] = []string{"production", "production"} },
		func(i *StaticInventory) { i.Projects["east/shop"] = []string{"production", "PRIVATE"} },
		func(i *StaticInventory) { i.Applications = append(i.Applications, i.Applications[0]) },
		func(i *StaticInventory) { i.Applications[0].Environment = "qa" },
		func(i *StaticInventory) { i.Applications[0].Team = "default" },
		func(i *StaticInventory) { i.Applications[0].Project = "other" },
		func(i *StaticInventory) {
			i.Applications = append(i.Applications, StaticApp{"unlisted.test", "east", "other", "production"})
		},
	} {
		in := staticInventory()
		change(&in)
		refuse(in)
	}
	for _, domain := range []string{"a.com", ".test", "a..test", "a-.test", "SHOP.test", strings.Repeat("ab.", 84) + "test"} {
		in := staticInventory()
		in.Applications[0].Domain = domain
		refuse(in)
	}
	// The accepted boundary is inclusive, with a total cap across all
	// projects for environments (not 200 per project).
	in := StaticInventory{Teams: map[string]bool{}, Projects: map[string][]string{}, Applications: []StaticApp{}}
	var rows []string
	for n := 0; n < MaxEntries; n++ {
		slug := fmt.Sprintf("x%d", n)
		in.Teams[slug] = true
		in.Projects[slug+"/shop"] = []string{"production"}
		in.Applications = append(in.Applications, StaticApp{slug + ".test", slug, "shop", "production"})
		rows = append(rows, strings.NewReplacer("shop.test", slug+".test", "east", slug).Replace(staticRow))
	}
	all := read(t, staticDoc(rows...))
	if p, err := all.PreviewStatic(in); err != nil || !p.Complete || p.Matched != MaxEntries {
		t.Fatal("valid boundary refused")
	}
	in.Projects["x0/shop"] = []string{"production", "qa"}
	refuse(in)
	in.Projects["x0/shop"] = []string{"production"}
	in.Applications = append(in.Applications, StaticApp{"extra.test", "x0", "shop", "production"})
	refuse(in)
	in.Applications = in.Applications[:MaxEntries]
	in.Teams["extra"] = true
	refuse(in)
	delete(in.Teams, "extra")
	in.Projects["x0/extra"] = []string{"production"}
	refuse(in)
}
