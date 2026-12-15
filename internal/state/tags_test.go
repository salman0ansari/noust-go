// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"sort"
	"testing"
)

func TestTagsMatchInventory(t *testing.T) {
	s := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		// Duplicate a tag across apps, include one untagged app, and make
		// inventory order deliberately different from domain order.
		if _, err := db.Exec(`
           UPDATE apps SET created_at='2026-03-01' WHERE id=1;
           INSERT INTO apps(id,domain,app_type,app_path) VALUES (3,'empty.example.test','static','/srv/empty');
           INSERT INTO app_tags VALUES(1,'web'),(1,'a.b'),(99,'orphan'),
              (2,null),(2,null),(1,cast(x'ff' AS text));`); err != nil {
			t.Fatal(err)
		}
	}))
	ctx := context.Background()
	apps, err := s.ListApps(ctx, AppFilter{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{}
	for _, app := range apps.Apps {
		name, tags, err := s.GetAppTags(ctx, " "+app.Domain+" ")
		if err != nil || name != app.Domain || tags == nil || !reflect.DeepEqual(tags, app.Tags) {
			t.Fatalf("detail %q: %+v %v", name, tags, err)
		}
		for _, tag := range tags {
			want[tag] = append(want[tag], name)
		}
	}
	for _, domains := range want {
		sort.Strings(domains)
	}
	got, err := s.ListTagGroups(ctx)
	if err != nil || len(got) != len(want) {
		t.Fatalf("groups: %+v %v", got, err)
	}
	for i, g := range got {
		if (i > 0 && got[i-1].Tag >= g.Tag) || !reflect.DeepEqual(g.Applications, want[g.Tag]) {
			t.Fatalf("order or inventory mismatch: %+v", got)
		}
	}
	if _, _, err := s.GetAppTags(ctx, "bad/path"); !errors.Is(err, ErrInvalidFilter) {
		t.Fatal(err)
	}
	if _, _, err := s.GetAppTags(ctx, "missing.example.test"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := s.GetAppTags(cancelled, "app.example.test"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.ListTagGroups(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestTagsEmptyAndMalformed(t *testing.T) {
	ctx := context.Background()
	empty := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec("DELETE FROM app_tags; UPDATE apps SET port='not-a-port'"); err != nil {
			t.Fatal(err)
		}
	}))
	groups, err := empty.ListTagGroups(ctx)
	if err != nil || groups == nil || len(groups) != 0 {
		t.Fatalf("empty: %+v %v", groups, err)
	}
	name, tags, err := empty.GetAppTags(ctx, "APP.EXAMPLE.TEST")
	if err != nil || name != "app.example.test" || tags == nil || len(tags) != 0 {
		t.Fatalf("empty detail: %+v %v", tags, err)
	}
	bad := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec("INSERT INTO app_tags VALUES(2,x'ff')"); err != nil {
			t.Fatal(err)
		}
	}))
	if _, err := bad.ListTagGroups(ctx); !errors.Is(err, ErrRead) {
		t.Fatal(err)
	}
	if _, _, err := bad.GetAppTags(ctx, "app.example.test"); !errors.Is(err, ErrRead) {
		t.Fatal(err)
	}
}
