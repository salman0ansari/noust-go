// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/metadata.sql
var metadataSQL string

// The metadata operation layer owns no on-disk connection. Use one isolated in-memory
// fixture per test and explicitly check the caller still owns the transaction.
func metadataDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:?_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(metadataSQL); err != nil {
		t.Fatal(err)
	}
	return db
}

func metadataTx(t *testing.T, db *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func editResult(t *testing.T, tx *sql.Tx, expected string, args ...string) {
	t.Helper()
	c, err := parseChange(args)
	if err != nil {
		t.Fatalf("parse %v: %v", args, err)
	}
	result, err := c.apply(context.Background(), tx)
	if err != nil {
		t.Fatalf("apply %v: %v", args, err)
	}
	got, err := json.Marshal(result)
	var a, b any
	if err != nil || strings.Contains(string(got), "PRIVATE") || json.Unmarshal(got, &a) != nil ||
		json.Unmarshal([]byte(expected), &b) != nil || !reflect.DeepEqual(a, b) {
		t.Fatalf("args %v: result %s, expected %s", args, got, expected)
	}
}

func assertMetadata(t *testing.T, tx *sql.Tx, query, want string) {
	t.Helper()
	var got string
	if err := tx.QueryRow(query).Scan(&got); err != nil || got != want {
		t.Fatalf("metadata mismatch, got %q, want %q, err=%v", got, want, err)
	}
}

func TestMetadataArguments(t *testing.T) {
	for _, args := range [][]string{
		nil, {"app", "tag", "set"}, {"app", "tag", "add", "x"}, {"app", "tag", "remove", "x"},
		{"app", "tag", "deploy", "x"}, {"app", "tag", "set", "https://shop.example.test"},
		{"app", "tag", "add", "bad..name", "prod"}, {"app", "tag", "add", "x", "a/b"},
		{"app", "tag", "set", "x", ""}, {"app", "tag", "add", "x", "bad-"},
		{"app", "tag", "set", "x", strings.Repeat("z", 33)}, {"app", "tag", "add", "x", "prod\n"},
		{"team", "new", "x", "East"}, {"project", "rename", "x", "  "},
		{"team", "rename", "x", "--help"}, {"team", "rename", "x", "East", "--team", "default"},
		{"project", "rename", "x", "East", "--team"}, {"project", "rename", "x", "Name", "--project", "shop"},
		{"environment", "rename", "x", "Name", "--team", "a", "--team", "b"},
		{"environment", "rename", "x", "Name", "--project", "a", "--project", "a"},
		{"environment", "rename", "x", "Name", "--team", ""}, {"environment", "rename", "x", "A", "--env", "prod"},
		{"environment", "rename", "x", "Name", "--team", "--project"}, {"service", "rename", "x", "Name"},
		{"team", "rename", "bad_slug", "A"}, {"team", "rename", "İ", "A"}, {"project", "rename", strings.Repeat("z", 41), "Name"},
		{"team", "rename", "default", strings.Repeat("日", 81)}, {"team", "rename", "default", "\x00X"},
		{"team", "rename", "default", "A\u202eB"}, {"team", "rename", "default", "A\x7fB"},
		{"team", "rename", "default", "\tA"}, {"team", "rename", "default", "\xff"},
	} {
		if _, err := parseChange(args); !errors.Is(err, errArguments) {
			t.Errorf("accepted malformed arguments %q", args)
		}
	}
}

func TestMetadataTags(t *testing.T) {
	db := metadataDB(t)
	tx := metadataTx(t, db)
	editResult(t, tx, `{"domain":"shop.example.test","tags":["eu","nightly","prod"]}`,
		"app", "tag", "add", " SHOP.EXAMPLE.TEST ", " Nightly ", "PROD", "nightly")
	var stamp string
	var count int
	err := tx.QueryRow("SELECT min(created_at),count(DISTINCT created_at) FROM app_tags WHERE app_id=1").Scan(&stamp, &count)
	if err != nil || count != 1 || !strings.HasSuffix(stamp, "+00:00") || len(stamp) != 25 {
		t.Fatalf("expected one UTC second stamp, got %q, count %d, error %v", stamp, count, err)
	}
	if _, err := time.Parse(time.RFC3339, stamp); err != nil {
		t.Fatal(err)
	}
	editResult(t, tx, `{"domain":"shop.example.test","tags":["nightly","prod"]}`,
		"app", "tag", "remove", "shop.example.test", "eu", "never-had")
	editResult(t, tx, `{"domain":"shop.example.test","tags":["a_1","b-2","c.d"]}`,
		"app", "tag", "set", "shop.example.test", "C.D", "b-2", "a_1", "B-2")
	editResult(t, tx, `{"domain":"shop.example.test","tags":[]}`, "app", "tag", "set", "shop.example.test")
	assertMetadata(t, tx, "SELECT count(*) FROM app_tags WHERE app_id=1", "0")
	assertMetadata(t, tx, "SELECT tag||':'||created_at FROM app_tags WHERE app_id=2", "prod:unchanged")
	assertMetadata(t, tx, "SELECT count(*) FROM apps WHERE env_vars='PRIVATE'", "2")
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	check := metadataTx(t, db)
	assertMetadata(t, check, "SELECT count(*) FROM app_tags WHERE app_id=1 AND created_at='old'", "2")
}

func TestMetadataLimitsBeforeWrite(t *testing.T) {
	tx := metadataTx(t, metadataDB(t))
	max := []string{"app", "tag", "set", "shop.example.test"}
	for i := 0; i < 16; i++ {
		max = append(max, fmt.Sprintf("n%d", i))
	}
	if _, err := parseChange(append(max, "extra")); !errors.Is(err, errArguments) {
		t.Fatal("accepted 17 unique input tags")
	}
	c, err := parseChange(append(max, "N0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.apply(context.Background(), tx); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec("UPDATE app_tags SET created_at='sentinel' WHERE app_id=1"); err != nil {
		t.Fatal(err)
	}
	add, err := parseChange([]string{"app", "tag", "add", "shop.example.test", "extra"})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := add.apply(context.Background(), tx); result != nil || !errors.Is(err, errArguments) {
		t.Fatal("accepted combined >16 tags")
	}
	assertMetadata(t, tx, "SELECT count(*) FROM app_tags WHERE app_id=1 AND created_at='sentinel'", "16")
}

func TestMetadataRenames(t *testing.T) {
	db := metadataDB(t)
	tx := metadataTx(t, db)
	editResult(t, tx, `{"team":{"id":2,"slug":"east","name":"नई दिल्ली","created_at":101.5},
	"message":"Team renamed: east is now नई दिल्ली"}`, "team", "rename", " East ", " नई दिल्ली ")
	editResult(t, tx, `{"project":{"id":11,"team":"default","team_id":1,"slug":"shop","name":"Shop A","created_at":111},
	"message":"Project renamed: default/shop is now Shop A"}`, "project", "rename", "shop", "Shop A")
	editResult(t, tx, `{"project":{"id":12,"team":"east","team_id":2,"slug":"shop","name":"Shop B","created_at":112},
	"message":"Project renamed: east/shop is now Shop B"}`, "project", "rename", "shop", "Shop B", "--team", "EAST")
	editResult(t, tx, `{"environment":{"id":22,"team":"east","project":"shop","project_id":12,
	"slug":"production","name":"Owner's stage","created_at":122},
	"message":"Environment renamed: east/shop/production is now Owner's stage"}`,
		"environment", "rename", "production", "Owner's stage", "--project", "shop", "--team", "east")
	editResult(t, tx, `{"environment":{"id":20,"team":"default","project":"default","project_id":10,
	"slug":"production","name":"Default Stage","created_at":120},
	"message":"Environment renamed: default/default/production is now Default Stage"}`,
		"environment", "rename", "production", "Default Stage")
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	check := metadataTx(t, db)
	assertMetadata(t, check, "SELECT name FROM teams WHERE id=2 AND slug='east' AND created_by='PRIVATE' AND created_at=101.5", "नई दिल्ली")
	assertMetadata(t, check, "SELECT name FROM projects WHERE id=11 AND slug='shop' AND team_id=1", "Shop A")
	assertMetadata(t, check, "SELECT name FROM projects WHERE id=12 AND slug='shop' AND team_id=2", "Shop B")
	assertMetadata(t, check, "SELECT name FROM environments WHERE id=21 AND slug='production'", "Main Production")
	assertMetadata(t, check, "SELECT name FROM environments WHERE id=22 AND slug='production' AND project_id=12", "Owner's stage")
	assertMetadata(t, check, "SELECT count(*) FROM app_tags WHERE created_at='old'", "2")
}

func TestMetadataMissingAndCancelled(t *testing.T) {
	tx := metadataTx(t, metadataDB(t))
	for _, cmd := range []string{"app tag set unknown.test", "team rename missing Test",
		"project rename shop Test --team missing", "environment rename production Test --project missing"} {
		c, err := parseChange(strings.Fields(cmd))
		if err != nil {
			t.Fatal(err)
		}
		if result, err := c.apply(context.Background(), tx); result != nil || !errors.Is(err, errMissing) {
			t.Fatalf("unexpected missing result for %s: %v %v", cmd, result, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c, err := parseChange([]string{"team", "rename", "east", "West"})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := c.apply(ctx, tx); result != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled operation: %v %v", result, err)
	}
	assertMetadata(t, tx, "SELECT name FROM teams WHERE id=2", "East")
}

func TestMetadataCallerRollsBackOnWriteFailure(t *testing.T) {
	db := metadataDB(t)
	// Synthetic constraint: fail the second insert after a delete, never
	// commit a partially rewritten set and never expose driver diagnostics.
	if _, err := db.Exec("CREATE UNIQUE INDEX synthetic_constraint ON app_tags(tag) WHERE tag='blocked'; INSERT INTO app_tags VALUES(2,'blocked','old')"); err != nil {
		t.Fatal(err)
	}
	tx := metadataTx(t, db)
	c, err := parseChange([]string{"app", "tag", "set", "shop.example.test", "new", "blocked"})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := c.apply(context.Background(), tx); result != nil || err != errMetadata {
		t.Fatalf("unexpected result %v err %v", result, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	check := metadataTx(t, db)
	assertMetadata(t, check, "SELECT count(*) FROM app_tags WHERE app_id=1 AND created_at='old'", "2")
}

func TestMetadataRejectMalformedRows(t *testing.T) {
	tx := metadataTx(t, metadataDB(t))
	if _, err := tx.Exec("UPDATE app_tags SET tag='PRIVATE' WHERE app_id=1 AND tag='prod'; UPDATE teams SET created_at='PRIVATE' WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"app tag add shop.example.test a", "team rename east West"} {
		c, err := parseChange(strings.Fields(cmd))
		if err != nil {
			t.Fatal(err)
		}
		if result, err := c.apply(context.Background(), tx); result != nil || err != errMetadata {
			t.Fatalf("malformed row: %v %v", result, err)
		}
	}
	assertMetadata(t, tx, "SELECT name FROM teams WHERE id=2", "East")
	assertMetadata(t, tx, "SELECT count(*) FROM app_tags WHERE app_id=1 AND created_at='old'", "2")
}
