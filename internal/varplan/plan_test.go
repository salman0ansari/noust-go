// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package varplan_test

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	v "github.com/salman0ansari/noust-go/internal/varplan"
)

func fixture() v.Fixture {
	return v.Fixture{
		Subject:  v.Subject{Domain: "app.example.test", AppID: 3, TeamID: 5, ProjectID: 7, EnvironmentID: 9},
		Complete: true, Builds: true, FileNames: []string{}, Stored: []v.Stored{}, Shared: []v.Shared{}, Desired: []v.Declaration{},
	}
}

func literal() v.Source { return v.Source{Kind: v.Literal} }
func ref(scope v.Scope, name string) v.Source {
	return v.Source{Kind: v.Reference, Scope: scope, Name: name}
}
func node(scope v.Scope, owner int64, name string, src v.Source) v.Shared {
	return v.Shared{Scope: scope, Owner: owner, Name: name, Audience: v.Both, Source: src}
}

func plan(t *testing.T, f v.Fixture) v.Plan {
	t.Helper()
	p, err := v.Preview(f.Subject, f)
	if err != nil || !p.MetadataOnly {
		t.Fatalf("invalid preview: %+v %v", p, err)
	}
	return p
}

func fail(t *testing.T, f v.Fixture, want error) {
	t.Helper()
	p, err := v.Preview(f.Subject, f)
	if err != want || !reflect.DeepEqual(p, v.Plan{}) {
		t.Fatalf("want zero plan and %v; got %+v %v", want, p, err)
	}
}

func TestPinnedPrecedence(t *testing.T) {
	var golden struct {
		Pin     string
		Fixture v.Fixture
		Plan    v.Plan
	}
	raw, err := os.ReadFile("testdata/precedence.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if golden.Pin != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" {
		t.Fatal("reference pin changed")
	}
	f := golden.Fixture
	before, _ := json.Marshal(f)
	p := plan(t, f)
	after, _ := json.Marshal(f)
	if string(before) != string(after) || !reflect.DeepEqual(p, golden.Plan) {
		t.Fatalf("precedence changed: %+v", p)
	}
	// A fresh result is independent of caller order or edits to the first one.
	p.Bindings[2].Trace[0].Name = "DEMO_CHANGED"
	p.Rows[0] = "DEMO_CHANGED"
	slices.Reverse(f.Desired)
	slices.Reverse(f.Shared)
	slices.Reverse(f.Stored)
	slices.Reverse(f.FileNames)
	if !reflect.DeepEqual(plan(t, f), golden.Plan) {
		t.Fatal("mutable or order-dependent result")
	}
}

func TestExplicitScopeOnly(t *testing.T) {
	scopes := []v.Scope{v.Server, v.Team, v.Project, v.Environment}
	owners := []int64{0, 5, 7, 9}
	const name = "DEMO_X"
	for mask := 0; mask < 16; mask++ {
		f := fixture()
		for i, scope := range scopes {
			if mask&(1<<i) != 0 {
				row := node(scope, owners[i], name, literal())
				row.Audience = v.Runtime
				f.Shared = append(f.Shared, row)
			}
		}
		if len(plan(t, f).Bindings) != 0 {
			t.Fatal("automatic injection")
		}
		for i, scope := range scopes {
			f.Desired = []v.Declaration{{Name: name, Source: ref(scope, name)}}
			if mask&(1<<i) == 0 {
				fail(t, f, v.ErrMissing)
				continue
			}
			b := plan(t, f).Bindings[0]
			want := []v.Origin{{Scope: scope, Owner: owners[i], Name: name}}
			if b.Audience != v.Both || !slices.Equal(b.Trace, want) {
				t.Fatalf("wrong origin for %s at %04b", scope, mask)
			}
		}
	}
}

func TestRetainAndOverride(t *testing.T) {
	f := fixture()
	f.FileNames = []string{"DEMO_A"}
	old := ref(v.Project, "DEMO_REMOVED")
	f.Stored = []v.Stored{{AppID: 3, Name: "DEMO_A", Audience: v.Build, BuildPresent: true, Source: old}}
	f.Desired = []v.Declaration{{Name: "DEMO_A", Source: v.Source{Kind: v.Retain}}}
	for _, a := range []v.Audience{"", v.Build, v.Runtime, v.Both} {
		f.Overrides = []v.Override{{Name: "DEMO_A", Audience: a}}
		b := plan(t, f).Bindings[0]
		if a == "" {
			a = v.Build
		}
		if !b.Retained || b.Source != old || len(b.Trace) != 0 || b.Audience != a {
			t.Fatal(b)
		}
	}
	f.Desired[0].Source = old
	fail(t, f, v.ErrMissing) // New reference traverses even though retention did not.
	f.Desired[0].Source = literal()
	if p := plan(t, f); len(p.Rows) != 0 || p.Bindings[0].Source != literal() {
		t.Fatal("literal retained a row or prior expression")
	}
	f.Stored[0].BuildPresent = false
	f.Overrides = nil
	f.Desired[0].Source = v.Source{Kind: v.Retain}
	b := plan(t, f).Bindings[0]
	if b.Source != literal() || b.Audience != v.Both {
		t.Fatal("absent build material displaced file metadata")
	}
	f.FileNames = []string{}
	fail(t, f, v.ErrMissing)
	f.Stored[0].BuildPresent = true
	f.Builds = false
	fail(t, f, v.ErrNoBuild)
	f.Desired = []v.Declaration{}
	if p := plan(t, f); !slices.Equal(p.Removed, []string{"DEMO_A"}) || len(p.Rows) > 0 {
		t.Fatal("full-set removal failed")
	}
}

func TestDepthAndFields(t *testing.T) {
	f := fixture()
	f.Desired = []v.Declaration{{Name: "DEMO_A", Source: ref(v.Server, "DEMO_0")}}
	for i := 0; i < 6; i++ {
		f.Shared = append(f.Shared, node(v.Server, 0, "DEMO_"+strconv.Itoa(i), ref(v.Server, "DEMO_"+strconv.Itoa(i+1))))
	}
	fail(t, f, v.ErrMissing)
	f.Shared = append(f.Shared, node(v.Server, 0, "DEMO_6", literal()))
	fail(t, f, v.ErrDepth)
	f.Shared[5].Source = ref(v.Server, "DEMO_0")
	fail(t, f, v.ErrCycle)
	f.Shared[5].Source = literal()
	if len(plan(t, f).Bindings[0].Trace) != 6 {
		t.Fatal("six links should be valid")
	}
	for _, field := range []string{"URL", "DOMAIN", "HOST", "BRANCH", "COMMIT", "RELEASE", "PORT", "PREVIEW_OF", "PR_NUMBER"} {
		f.Fields = v.Fields{}
		f.Shared[5].Source = ref(v.App, field)
		if field != "URL" && field != "DOMAIN" && field != "HOST" {
			fail(t, f, v.ErrMissing)
		}
		f.Fields = v.Fields{Branch: true, Commit: true, Release: true, Port: true, PreviewOf: true, PRNumber: true}
		path := plan(t, f).Bindings[0].Trace
		if len(path) != 7 || path[6] != (v.Origin{Scope: v.App, Owner: 3, Name: field}) {
			t.Fatal("wrong field source")
		}
	}
	f.Shared[5].Source = ref(v.App, "DEMO_UNKNOWN")
	fail(t, f, v.ErrInvalid)
}

func TestScopeBoundary(t *testing.T) {
	f := fixture()
	subject := f.Subject
	f.Subject.EnvironmentID++
	if p, err := v.Preview(subject, f); err != v.ErrScope || !reflect.DeepEqual(p, v.Plan{}) {
		t.Fatal("foreign context")
	}
	f.Subject = subject
	f.Shared = []v.Shared{node(v.Server, 7, "DEMO_UNUSED", literal())}
	fail(t, f, v.ErrScope)
	f.Shared[0] = node(v.Environment, 0, "DEMO_UNUSED", literal())
	fail(t, f, v.ErrScope)
	f.Shared[0] = node(v.Environment, 10, "DEMO_UNUSED", literal())
	fail(t, f, v.ErrScope)
	f.Shared[0] = node(v.App, 3, "DEMO_UNUSED", literal())
	fail(t, f, v.ErrScope)
	f.Shared[0] = node("preview", 3, "DEMO_UNUSED", literal())
	fail(t, f, v.ErrScope)
	f.Shared[0] = node(v.Server, 0, "DEMO_X", literal())
	f.Subject.TeamID, f.Subject.ProjectID, f.Subject.EnvironmentID = 0, 0, 0
	f.Desired = []v.Declaration{{Name: "DEMO_A", Source: ref(v.Project, "DEMO_X")}}
	fail(t, f, v.ErrScope)
	f.Desired[0].Source = ref(v.Server, "DEMO_X")
	plan(t, f)
	f.Subject.EnvironmentID = 9
	fail(t, f, v.ErrScope)
	f.Subject = subject
	f.Subject.AppID = 1 << 53
	fail(t, f, v.ErrScope)
	f.Subject = subject
	f.Subject.Domain = "outside.invalid"
	fail(t, f, v.ErrScope)
}

func TestMalformedAndDuplicate(t *testing.T) {
	f := fixture()
	f.FileNames = []string{"DEMO_A"}
	f.Stored = []v.Stored{{AppID: 3, Name: "DEMO_A", Source: literal(), Audience: v.Runtime}}
	f.Shared = []v.Shared{node(v.Environment, 9, "DEMO_X", literal())}
	f.Desired = []v.Declaration{{Name: "DEMO_A", Source: literal()}}
	f.Overrides = []v.Override{{Name: "DEMO_A", Audience: v.Build}}
	for _, bad := range []string{"", "0_NAME", "DEMO=BAD", "DEMO\n", "DEMO\x00", "DEMO-é", "DEMO.REF", strings.Repeat("A", 129),
		"NOUST_DOMAIN", "NOUST_URL", "NOUST_BRANCH", "NOUST_COMMIT", "NOUST_RELEASE", "NOUST_PREVIEW_OF", "NOUST_PR_NUMBER"} {
		g := f
		g.FileNames = []string{bad}
		fail(t, g, v.ErrInvalid)
	}
	for _, bad := range []v.Source{{}, {Kind: "template"}, {Kind: v.Literal, Name: "DEMO_X"}, ref("peer", "DEMO_X"), ref("secret", "DEMO_X"),
		ref("preview", "DEMO_X"), ref(v.Environment, "{{project.DEMO_X}}"), ref(v.Team, "BAD\n"), ref(v.App, "DEMO_A")} {
		g := f
		g.Desired = []v.Declaration{{Name: "DEMO_A", Source: literal()}, {Name: "DEMO_B", Source: bad}}
		fail(t, g, v.ErrInvalid)
	}
	g := f
	g.Shared = append(g.Shared, g.Shared[0])
	fail(t, g, v.ErrDuplicate)
	g = f
	g.Stored = append(g.Stored, g.Stored[0])
	fail(t, g, v.ErrDuplicate)
	g = f
	g.FileNames = append(g.FileNames, g.FileNames[0])
	fail(t, g, v.ErrDuplicate)
	g = f
	g.Desired = append(g.Desired, g.Desired[0])
	fail(t, g, v.ErrDuplicate)
	g = f
	g.Overrides = append(g.Overrides, g.Overrides[0])
	fail(t, g, v.ErrDuplicate)
	f.Overrides[0].Name = "DEMO_MISSING"
	fail(t, f, v.ErrAudience)
	f.Overrides[0] = v.Override{Name: "DEMO_A", Audience: "other"}
	fail(t, f, v.ErrAudience)
	f.Overrides = nil
	f.Shared[0].Source = v.Source{Kind: v.Retain}
	fail(t, f, v.ErrInvalid)
	f.Shared = []v.Shared{}
	f.Stored[0].BuildPresent = true
	fail(t, f, v.ErrInvalid)
	f.Stored[0].AppID++
	fail(t, f, v.ErrScope)
	f.Stored = nil
	fail(t, f, v.ErrInvalid)
}

func TestBoundedMetadata(t *testing.T) {
	f := fixture()
	for j := 0; j < 500; j++ {
		name := "DEMO_" + strconv.Itoa(j)
		f.Shared = append(f.Shared, node(v.Project, 7, name, literal()))
		f.Desired = append(f.Desired, v.Declaration{Name: name, Source: ref(v.Project, "DEMO_0")})
		f.FileNames = append(f.FileNames, name)
	}
	if p := plan(t, f); len(p.Bindings) != 500 || !slices.IsSorted(p.Runtime) {
		t.Fatal("unexpected upper boundary")
	}
	f.Shared = append(f.Shared, node(v.Project, 7, "DEMO_EXTRA", literal()))
	fail(t, f, v.ErrLimit)
	f.Shared = f.Shared[:500]
	f.Stored = []v.Stored{{Name: "DEMO_EXTRA", AppID: 3, Audience: v.Build, BuildPresent: true, Source: literal()}}
	fail(t, f, v.ErrLimit)
	f.Stored = []v.Stored{}
	f.Desired = append(f.Desired, v.Declaration{Name: "DEMO_EXTRA", Source: literal()})
	fail(t, f, v.ErrLimit)
}
