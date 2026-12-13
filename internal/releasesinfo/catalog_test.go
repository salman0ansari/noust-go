// SPDX-License-Identifier: AGPL-3.0-or-later

package releasesinfo

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	noustgo "github.com/salman0ansari/noust-go"
)

func TestPackagedUpstream(t *testing.T) {
	data := noustgo.Changelog()
	data[0] = 0
	c, err := decode(noustgo.Changelog())
	if err != nil || len(c) != 40 || c[0].Version != upstreamVersion || c[len(c)-1].Version != "1.6.0" {
		t.Fatal("expected the 40 packaged upstream releases")
	}
	for i, e := range c {
		if i > 0 && compare(c[i-1].key, e.key) <= 0 {
			t.Fatal("not in strict newest-first order")
		}
		n := c.release(e.Version)
		if !n.Available || n.Entry != &c[i] || n.Reason != "" || n.URL != "" {
			t.Fatalf("missing bundled notes at index %d", i)
		}
	}
}

func TestNumericOrderingAndItems(t *testing.T) {
	c, err := decode([]byte(`{"entries":[
		{"version":"1.2.9","action_required":true,"items":[{"text":"","action_required":true}]},
		{"version":"1.2.10","date":"2026-04-14","items":[{"text":"<plain text>"},{"text":"line 2","action_required":true}]},
		{"version":"1.3.0","items":[]},
		{"version":"1.2.2","items":[]}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"1.2.9", "001.02.009", "١.٢.٩"} {
		since, ok := parseVersion(s)
		if !ok {
			t.Fatal(s)
		}
		rows := c.list(&since, 60).Entries
		if len(rows) != 2 || rows[0].Version != "1.3.0" || rows[1].Version != "1.2.10" {
			t.Fatal(s)
		}
		if len(c.list(&since, 1).Entries) != 1 {
			t.Fatal("ignored limit")
		}
	}
	second := c[1]
	if !second.ActionRequired || second.Date != "2026-04-14" || !reflect.DeepEqual(second.Items, []item{{Text: "<plain text>"}, {Text: "line 2", ActionRequired: true}}) {
		t.Fatal("changed lines or flags")
	}
	if b, err := json.Marshal(second); err != nil || bytes.Contains(b, []byte("<plain text>")) {
		t.Fatal("notes must be plain JSON data")
	}
	if c[2].ActionRequired || c[2].Items == nil || len(c[2].Items) != 0 || c.release("1.2.9").Available {
		t.Fatal("empty lines must neither mark an action nor provide notes")
	}
	if c.release("1.02.10").Available {
		t.Fatal("nonexistent tag resolved by numeric comparison")
	}
	future, ok := parseVersion(strings.Repeat("9", 96) + ".0.0")
	if !ok || len(c.list(&future, 60).Entries) != 0 {
		t.Fatal("oversized version wrapped")
	}
}

func TestEmptyAndMalformedBundle(t *testing.T) {
	for _, raw := range []string{`{}`, `{"entries":[]}`} {
		c, err := decode([]byte(raw))
		if err != nil || c == nil || len(c.list(nil, 10).Entries) != 0 || c.release("4.3.0").Available {
			t.Fatal("invalid empty bundle result")
		}
	}
	for _, raw := range []string{`{`, `{"entries":[{"version":"latest"}]}`, `{"entries":"bad"}`} {
		if _, err := decode([]byte(raw)); err == nil {
			t.Fatal("malformed bundle accepted")
		}
	}
}
