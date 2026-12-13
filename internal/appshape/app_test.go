// SPDX-License-Identifier: AGPL-3.0-or-later

package appshape_test

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/appshape"
)

type sample struct {
	Args             []string
	Owner            appshape.Owner
	AppID            int64  `json:"app_id"`
	PrimaryID        int64  `json:"primary_id"`
	CreatedAt        string `json:"created_at"`
	PrimaryCreatedAt string `json:"primary_created_at"`
	Record           appshape.Record
}

type reference struct {
	Source           string
	Created          []sample
	Order, Conflicts []string
}

func oracle(t *testing.T) reference {
	t.Helper()
	data, err := os.ReadFile("testdata/reference.json")
	if err != nil {
		t.Fatal(err)
	}
	var ref reference
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ref); err != nil {
		t.Fatal(err)
	}
	if ref.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || len(ref.Created) != 3 || len(ref.Order) != 3 || len(ref.Conflicts) != 4 {
		t.Fatal("unexpected static inventory reference")
	}
	return ref
}

func TestStaticStoreReference(t *testing.T) {
	ref := oracle(t)
	for _, row := range ref.Created {
		before := slices.Clone(row.Args)
		c, err := appshape.Parse(row.Args)
		if err != nil || !slices.Equal(before, row.Args) {
			t.Fatal("valid explicit request refused or modified")
		}
		r, err := c.Bind(row.Owner)
		if err != nil || r != row.Record {
			t.Fatalf("record mismatch: %+v, %v", r, err)
		}
	}
	apps := []string{"root.test", "docs.example.test", "shop.example.test", "legacy.test"}
	domains := []string{"shop.example.test", "docs.example.test", "root.test", "old.test", "moved.test"}
	c := appshape.Creation{Team: "east", Project: "shop", Environment: "production", Domain: "new.test"}
	if err := c.CheckAvailable(apps, domains); err != nil {
		t.Fatal(err)
	}
	for _, name := range ref.Conflicts {
		c.Domain = name
		if err := c.CheckAvailable(apps, domains); err != appshape.ErrConflict {
			t.Fatal("claimed name accepted", err)
		}
	}
	if err := c.CheckAvailable([]string{"Legacy.test"}, nil); err != appshape.ErrInvalid {
		t.Fatal("noncanonical stored name accepted", err)
	}
}

func TestStaticBindingRequiresIntactChain(t *testing.T) {
	row := oracle(t).Created[0]
	c, err := appshape.Parse(row.Args)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*appshape.Owner){
		func(o *appshape.Owner) { o.ProjectTeamID = 1 },
		func(o *appshape.Owner) { o.EnvironmentProjectID = 11 },
		func(o *appshape.Owner) { o.TeamID = 0; o.ProjectTeamID = 0 },
		func(o *appshape.Owner) { o.ProjectID = -1; o.EnvironmentProjectID = -1 },
		func(o *appshape.Owner) { o.EnvironmentID = 0 },
		func(o *appshape.Owner) { o.Team = "default" },
		func(o *appshape.Owner) { o.Project = "default" },
		func(o *appshape.Owner) { o.Environment = "preview" },
		func(o *appshape.Owner) { o.Team = "EAST" },
	} {
		o := row.Owner
		change(&o)
		if got, err := c.Bind(o); err != appshape.ErrOwner || got != (appshape.Record{}) {
			t.Fatal("inconsistent owner accepted", err)
		}
	}
	forged := c
	forged.Domain = "OTHER.test"
	if r, err := forged.Bind(row.Owner); err != appshape.ErrInvalid || r != (appshape.Record{}) {
		t.Fatal("noncanonical direct creation accepted")
	}
	if err := forged.CheckAvailable(nil, nil); err != appshape.ErrInvalid {
		t.Fatal("invalid direct domain reached name check")
	}
}

func TestStaticSelectors(t *testing.T) {
	limit := strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("b", 56) + ".test"
	if len(limit) != 253 {
		t.Fatal("bad fixture")
	}
	base := []string{"app", "create", limit, "--type", "static", "--project", strings.Repeat("A", 40), "--environment", "X--1", "--team", "9"}
	c, err := appshape.Parse(base)
	if err != nil || c.Domain != limit || c.Environment != "x--1" || c.Team != "9" || c.Project != strings.Repeat("a", 40) {
		t.Fatal("maximal selector refused", err)
	}
	refuse := func(args []string) {
		t.Helper()
		if c, err := appshape.Parse(args); err != appshape.ErrInvalid || c != (appshape.Creation{}) {
			t.Fatal("unsafe request accepted or echoed")
		}
	}
	for i := 0; i < len(base); i++ {
		refuse(base[:i])
	}
	refuse(append(slices.Clone(base), "--source", "PRIVATE"))
	for i, values := range map[int][]string{
		0: {"create", "application", "APP"}, 1: {"deploy", "update", "CREATE"},
		2: {"", "test", ".test", "public.example", "badtest", "a.test.example", "example.test.", "*.test", "a..test",
			"xn.test:80", "user@shop.test", "https://shop.test", "a.test/b", "a.test?q", "a.test#x", "127.0.0.1",
			"_app.test", "-x.test", "x-.test", "k.K.test", "\xff.test", "x.test\n", "x\x00y.test", strings.Repeat("x", 64) + ".test",
			strings.Replace(limit, ".test", "x.test", 1)},
		3: {"--env", "--source", "--command", "--run-as", "--type=static", "--build", "--port", "--team", "--project", "--environment"},
		4: {"Static", "static ", "auto", "container", "php-fpm", "PRIVATE"},
		5: {"--type", "--team", "--environment"}, 7: {"--env", "--project", "--team"}, 9: {"--project", "--environment", "--team=default"},
	} {
		for _, v := range values {
			args := slices.Clone(base)
			args[i] = v
			refuse(args)
		}
	}
	for _, i := range []int{6, 8, 10} {
		for _, v := range []string{"", "  ", "foo/bar", "-a", "a-", "a b", "a_b", "a.b", "--flag", "İ", "K", "É", "a\n", "b\x00", "\tteam", strings.Repeat("a", 41)} {
			args := slices.Clone(base)
			args[i] = v
			refuse(args)
		}
	}
}
