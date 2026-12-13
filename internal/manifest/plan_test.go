// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestCommitmentsAndInventory(t *testing.T) {
	in := EmptyInventory()
	empty := planFor(t, `{"version":1}`, in)
	if empty.Digest != "4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945" || !empty.Empty {
		t.Fatal("empty digest")
	}
	d := read(t, basic)
	for _, scope := range []Inventory{{}, {Local: &Group{}}, {Local: &Group{Teams: map[string]bool{}, Applications: map[string]App{}}}} {
		if _, err := d.Preview(scope); err == nil {
			t.Fatal("accepted incomplete inventory")
		}
	}
	if _, err := new(Document).Preview(in); err == nil {
		t.Fatal("accepted unparsed document")
	}
	first := planFor(t, basic, in)
	second := planFor(t, strings.Replace(basic, "SAMPLE_VALUE", "TOTAL_VARIATION", 1), in)
	if !reflect.DeepEqual(first, second) {
		t.Fatal("changing a value changed a displayed decision")
	}
	if first.Digest == planFor(t, strings.Replace(basic, `"main"`, `"next"`, 1), in).Digest {
		t.Fatal("branch change must change digest")
	}
}

func TestCompareExistingAndRedact(t *testing.T) {
	in := inventoryExample()
	a := in.Local.Applications["shop.example.test"]
	a.Source = "https://user:SECRET123@example.test/repo"
	a.Health = Health{Path: "/health", Timeout: intPtr(30)}
	a.Limits = Limits{MemoryMB: intPtr(512)}
	a.Backups = &Backups{Schedule: "daily", RetentionCount: intPtr(7), RetentionDays: intPtr(30), IncludeDatabases: true}
	a.Databases = append(a.Databases, Database{Engine: "redis", Name: "cache"})
	in.Local.Applications["shop.example.test"] = a
	in.Local.Projects["acme/web"] = []string{"production", "staging"}
	result := planFor(t, basic, in)
	if len(result.Actions) != 1 || result.Actions[0].Kind != "app.env" || !result.Actions[0].Unverified || !result.Actions[0].Elevated || len(result.Warnings) != 1 {
		t.Fatal(result)
	}
	changed := planFor(t, strings.Replace(basic, `"schedule":"daily"`, `"schedule":"daily","retention_days":null`, 1), in)
	if changed.Counts["app.backups"] != 1 {
		t.Fatal("explicit null lost")
	}
	for _, source := range []string{"https://user:SECRET123@example.test/repo", "https://example.test/repo?token=SECRET123", "/private/SECRET123", "note #SECRET123"} {
		fresh := planFor(t, strings.Replace(basic, "https://example.test/shop.git", source, 1), EmptyInventory())
		output, _ := json.Marshal([]Plan{result, fresh})
		for _, needle := range []string{"SECRET123", "SAMPLE_VALUE", "NEVER_OPEN_THIS", "DO_NOT_READ"} {
			if bytes.Contains(output, []byte(needle)) {
				t.Fatal("unsafe plan")
			}
		}
	}
	for _, raw := range []string{`{"version":1,"name":"SECRET123`, `{"version":1,"name":"a","name":"SECRET123"}`, `{"version":1,"applications":[{"domain":"x","env":{"X":{"from_file":"\nSECRET123"}}}]}`} {
		_, err := ParseJSON([]byte(raw))
		if err == nil || strings.Contains(err.Error(), "SECRET123") {
			t.Fatal("unsafe error")
		}
	}
}
func TestFleetAvailability(t *testing.T) {
	src := `{"version":1,"servers":[{"name":"node-1","labels":{"env":"prod"}}],
    "applications":[{"domain":"shop.example.test"}],
    "cron":[{"name":"update","command":"NO_COMMAND"}],
    "placements":[{"domain":"shop.example.test","servers":["node-1","node-1"],"serial":"25%","max_failures":0}]}`
	in := inventoryExample()
	in.Placements["shop.example.test"] = Placement{Nodes: []string{"node-1"}, Serial: "25%", MaxFailures: intPtr(0), RollbackOnFailure: true}
	in.Local.Jobs = nil
	result := planFor(t, src, in)
	if !result.Empty || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "cron jobs cannot be read") {
		t.Fatal(result)
	}
	in.Placements = nil
	result = planFor(t, src, in)
	if !result.Empty || len(result.Warnings) != 2 || !strings.Contains(result.Warnings[0], "placements cannot be read") {
		t.Fatal(result)
	}
	in.Nodes = nil
	result = planFor(t, src, in)
	if !result.Empty || len(result.Warnings) != 2 || !strings.Contains(result.Warnings[0], "fleet cannot be read") {
		t.Fatal(result)
	}
	node := planFor(t, `{"version":1,"applications":[{"domain":"x","recipe":"api","server":"offline"}]}`, in)
	if !node.Empty || len(node.Warnings) != 1 || !strings.HasPrefix(node.Warnings[0], "offline: ") {
		t.Fatal(node)
	}
}
func TestCronWords(t *testing.T) {
	for _, pair := range [][2]string{
		{`check "two words"`, `check 'two words'`},
		{`check 'two words'`, `check two\ words`},
		{`run '' "a\b"`, `run "" 'a\b'`},
		{`report "ab"'cd'`, `report abcd`},
		{`"oops`, `'"oops'`},
	} {
		if CommandFingerprint(pair[0]) != CommandFingerprint(pair[1]) {
			t.Fatalf("not equivalent: %v", pair)
		}
	}
	if CommandFingerprint("a b") == CommandFingerprint("'a b'") || CommandFingerprint("a") == CommandFingerprint("a ''") {
		t.Fatal("word boundaries lost")
	}
	result := planFor(t, `{"version":1,"cron":[{"name":"newsletter","command":"SECRET_CRON","enabled":false}]}`, inventoryExample())
	data, _ := json.Marshal(result)
	if bytes.Contains(data, []byte("SECRET_CRON")) || result.Counts["cron.set"] != 1 || result.Counts["cron.state"] != 1 {
		t.Fatal("unsafe cron plan")
	}
}
func FuzzParseAndPreview(f *testing.F) {
	for _, s := range []string{basic, `{"version":1}`, `{"version":1,"cron":[{"command":false}]}`, `{}`, `{"version":null}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		d, err := ParseJSON([]byte(src))
		if err != nil {
			if d != nil {
				t.Fatal("partial document")
			}
			return
		}
		in := inventoryExample()
		one, err := d.Preview(in)
		if err != nil {
			t.Fatal(err)
		}
		two, err := d.Preview(in)
		if err != nil || !reflect.DeepEqual(one, two) {
			t.Fatal("unstable preview")
		}
	})
}

func TestSensitiveInputsStayOutOfPreview(t *testing.T) {
	const marker = "DO_NOT_ECHO_4149"
	valid := `{"version":1,"applications":[{"domain":"sample.test","source":"https://example.test/app?token=DO_NOT_ECHO_4149","env":{"A":{"from_env":"DO_NOT_ECHO_4149"},"B":{"from_file":"/private/DO_NOT_ECHO_4149"},"C":"DO_NOT_ECHO_4149"}}],"cron":[{"name":"daily","command":"DO_NOT_ECHO_4149","working_directory":"/offline"}]}`
	doc := read(t, valid)
	if doc.Summary().References != 2 {
		t.Fatal("references not validated")
	}
	for _, in := range []Inventory{EmptyInventory(), inventoryExample()} {
		p, err := doc.Preview(in)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal([]any{p, doc.Summary(), doc})
		if bytes.Contains(b, []byte(marker)) || bytes.Contains(b, []byte("/private/")) {
			t.Fatal("sensitive input in preview")
		}
	}
	for _, input := range []string{
		`{"version":1,"DO_NOT_ECHO_4149":"not a field"}`,
		`{"version":1,"applications":[{"domain":"x","env":{"DO_NOT_ECHO_4149":{"from_env":""}}}]}`,
		`{"version":1,"applications":[{"domain":"x","env":{"KEY":{"from_file":"/private/DO_NOT_ECHO_4149","from_env":"DO_NOT_ECHO_4149"}}}]}`,
		`{"version":1,"applications":[{"domain":"x","env":{"KEY":{"DO_NOT_ECHO_4149":"file"}}}]}`,
		`{"version":1,"cron":[{"name":"a","command":"DO_NOT_ECHO_4149\n"}]}`,
		`{"version":1,"cron":[{"name":"a","command":"DO_NOT_ECHO_4149","command":"duplicate"}]}`,
	} {
		_, err := ParseJSON([]byte(input))
		if err == nil {
			t.Fatal("invalid document was accepted")
		}
		b, _ := json.Marshal(err)
		if bytes.Contains(b, []byte(marker)) || strings.Contains(err.Error(), marker) {
			t.Fatal("user-controlled key/value in error")
		}
	}
}

func TestNoActionForEqualNonDisplaySource(t *testing.T) {
	in := EmptyInventory()
	in.Local.Applications["x.test"] = App{Source: "/offline/example"}
	p := planFor(t, `{"version":1,"applications":[{"domain":"x.test","source":"/offline/example"}]}`, in)
	if !p.Empty || len(p.Warnings) != 0 {
		t.Fatal("equal sources appeared different")
	}
	p = planFor(t, `{"version":1,"applications":[{"domain":"x.test","source":"/other/example"}]}`, in)
	if !p.Empty || len(p.Warnings) != 1 || strings.Contains(p.Warnings[0], "example") {
		t.Fatal("private source warning")
	}
}

func TestShopPreview(t *testing.T) {
	p := planFor(t, `{
  "version": 1,
  "applications": [{
    "domain": "shop.example.test",
    "source": "https://example.test/shop.git",
    "env": {"API_KEY": {"from_env": "SHOP_KEY"}},
    "backups": {"schedule": "daily"}
  }]
}`, EmptyInventory())
	if len(p.Actions) != 2 || p.Actions[0].Kind != "app.create" || !p.Actions[0].Unverified ||
		p.Actions[1].Kind != "app.backups" || len(p.Warnings) != 0 {
		t.Fatal("documented preview mismatch")
	}
}
