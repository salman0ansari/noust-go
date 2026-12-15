// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package dbplan_test

import (
	"encoding/json"
	"math"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	db "github.com/salman0ansari/noust-go/internal/dbplan"
)

const (
	domain    = "shop.example.test"
	source    = "shop_example_test_db"
	account   = "shop_example_test_user"
	candidate = "shop_example_test_db_restored_20240229"
)

func clean() (db.Request, db.Inventory) {
	owner := db.Owner{ProjectID: 7, EnvironmentID: 11, AppID: 43}
	q := db.Request{Domain: domain, Owner: owner, Version: "17"}
	inv := db.Inventory{
		Administrator: true, Complete: true, Owner: owner, Domain: domain,
		Engine: db.PostgreSQL, Installed: true, Running: true, Version: "17.2",
		Roles: []db.Role{}, Records: []db.Record{}, Databases: []db.Database{},
	}
	return q, inv
}

func ready() (db.Request, db.Inventory, db.Dump) {
	q, i := clean()
	i.Roles = []db.Role{{Scope: q.Owner, Name: account, Exists: true, MaterialRecorded: true, OwnerRecorded: true, OwnerDomain: domain}}
	i.Records = []db.Record{{Owner: q.Owner, Name: source, Username: account}}
	i.Databases = []db.Database{{Name: source, OwnerRole: account}}
	d := db.Dump{
		ID: 5, Owner: q.Owner, Domain: domain, Database: source, Engine: i.Engine, Version: i.Version,
		Stamp: "20240229_235959", Verified: true, RestoreTested: true, Bytes: 128, ObservedBytes: 128,
		SHA256: strings.Repeat("1a", 32), ObservedSHA256: strings.Repeat("1a", 32),
		ExpandedBytes: 512, ScratchFreeBytes: 513 + db.ScratchHeadroom, NamesComplete: true, Occupied: []string{},
	}
	return q, i, d
}

func refused(t *testing.T, p db.Plan, err error) {
	t.Helper()
	if !reflect.DeepEqual(p, db.Plan{}) {
		t.Fatalf("a refusal returned a partial plan: %+v", p)
	}
	switch err {
	case db.ErrInvalid, db.ErrOwnership, db.ErrUnavailable, db.ErrVersion, db.ErrInventory,
		db.ErrDump, db.ErrCapacity, db.ErrOccupied:
	default:
		t.Fatalf("expected non-echoing refusal, got %v", err)
	}
}

func TestPinnedIdentifiers(t *testing.T) {
	raw, err := os.ReadFile("testdata/postgres.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Pin                         string
		Examples                    [][5]string
		Upload, Expansion, Headroom int64
	}
	if err = json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if f.Pin != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || len(f.Examples) != 11 ||
		f.Upload != db.MaxDumpBytes || f.Expansion != db.MaxExpandedBytes || f.Headroom != db.ScratchHeadroom {
		t.Fatal("reference pin or size policy changed")
	}
	for _, v := range f.Examples {
		q, i, d := ready()
		q.Domain, i.Domain, d.Domain, i.Roles[0].OwnerDomain = v[0], v[0], v[0], v[0]
		d.Database, i.Records[0].Name, i.Databases[0].Name = v[1], v[1], v[1]
		i.Roles[0].Name, i.Records[0].Username, i.Databases[0].OwnerRole = v[2], v[2], v[2]
		p, err := db.PreviewProvision(q, i)
		if err != nil || p.Database != v[1] || p.Username != v[2] || p.Domain != v[0] || p.Engine != "postgresql" ||
			!slices.Equal(p.EnvVars, []string{"DATABASE_URL"}) || len(p.Database) > 63 || len(p.Username) > 63 {
			t.Fatalf("%q: %+v %v", v[0], p, err)
		}
		for _, want := range v[3:] {
			r, err := db.PreviewRestoreCopy(q, i, d)
			if err != nil || r.Copy == nil || r.Copy.Name != want || len(r.Copy.Name) > 63 {
				t.Fatalf("%q: %+v %v", want, r, err)
			}
			d.Occupied = append(d.Occupied, want)
		}
	}
}

func TestProvisionRetries(t *testing.T) {
	q, i := clean()
	expect := func(steps ...db.Mutation) {
		t.Helper()
		p, err := db.PreviewProvision(q, i)
		if err != nil || !p.PreviewOnly || p.Owner != q.Owner || p.Copy != nil ||
			p.RoleExists != (len(i.Roles) > 0 && i.Roles[0].Exists) || p.DatabaseExists != (len(i.Databases) > 0) ||
			!slices.Equal(p.Writes, steps) {
			t.Fatalf("expected %v, got %+v %v", steps, p, err)
		}
		// Plan slices belong to the caller. No mutation may affect the next attempt.
		p.Writes[0] = "changed"
		p.EnvVars[0] = "changed"
		again, err := db.PreviewProvision(q, i)
		if err != nil || !slices.Equal(again.Writes, steps) || again.EnvVars[0] != "DATABASE_URL" {
			t.Fatal("shared plan")
		}
	}
	expect(db.StageRoleMaterial, db.RecordRoleOwner, db.TrackDatabase, db.CreateRole, db.CreateOwnedDatabase, db.GrantAccess)
	i.Roles = []db.Role{{Scope: q.Owner, Name: account, MaterialRecorded: true, OwnerRecorded: true, OwnerDomain: domain}}
	expect(db.RestageRoleMaterial, db.TrackDatabase, db.CreateRole, db.CreateOwnedDatabase, db.GrantAccess)
	i.Records = []db.Record{{Name: source, Username: account, Owner: q.Owner}}
	expect(db.RestageRoleMaterial, db.CreateRole, db.CreateOwnedDatabase, db.GrantAccess)
	i.Roles[0].Exists = true
	expect(db.CreateOwnedDatabase, db.GrantAccess)
	i.Databases = []db.Database{{Name: source, OwnerRole: account}}
	expect(db.GrantAccess)
	i.Records[0].Owner.AppID = 0
	expect(db.AttachRecord, db.GrantAccess)
	i.Records[0].Owner = q.Owner
	i.Roles[0].OwnerRecorded = false
	i.Roles[0].OwnerDomain = ""
	expect(db.RecordRoleOwner, db.GrantAccess)
}

func TestRequestAndVersion(t *testing.T) {
	for _, name := range []string{"", "test", "shop..test", "x.com", "*.test", "domain.TEST", "pg.test", "pg-x.test",
		"$test.test", "x/../y.test", "é.test", "x.test:5432", "evil.test\n", "x.test\x00", "\xff.test",
		strings.Repeat("a", 64) + ".test", strings.Repeat("a.", 125) + "test"} {
		q, i := clean()
		q.Domain, i.Domain = name, name
		p, err := db.PreviewProvision(q, i)
		refused(t, p, err)
	}
	for _, v := range []string{"", "17", "17.2", "17.2.0", "17.21", "1", "017", "17.02", " 17", "17\n", "17.2.3.4", "17.2-dev", "17.-1", "18", "0", "17.２"} {
		q, i := clean()
		q.Version = v
		p, err := db.PreviewProvision(q, i)
		if v == "" || v == "17" || v == "17.2" {
			if err != nil || p.Version != v || p.RunningVersion != "17.2" {
				t.Fatalf("%q rejected", v)
			}
		} else {
			refused(t, p, err)
			if err != db.ErrVersion {
				t.Errorf("%q: %v", v, err)
			}
		}
	}
	// Different domains can map to the same app name. A matching identifier
	// does not prove who owns a role.
	q, i, d := ready()
	q.Domain, i.Domain, d.Domain = "shop-example.test", "shop-example.test", "shop-example.test"
	p, err := db.PreviewProvision(q, i)
	refused(t, p, err)
	p, err = db.PreviewRestoreCopy(q, i, d)
	refused(t, p, err)
}

func TestIdentityPrecision(t *testing.T) {
	q, i, d := ready()
	max := int64((1 << 53) - 1)
	q.Owner = db.Owner{ProjectID: max, EnvironmentID: max, AppID: max}
	i.Owner, i.Records[0].Owner, i.Roles[0].Scope, d.Owner, d.ID = q.Owner, q.Owner, q.Owner, q.Owner, max
	if _, err := db.PreviewRestoreCopy(q, i, d); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []db.Owner{{ProjectID: max + 1, EnvironmentID: 1, AppID: 1}, {ProjectID: 1, EnvironmentID: max + 1, AppID: 1}, {ProjectID: 1, EnvironmentID: 1, AppID: max + 1}} {
		q, i := clean()
		q.Owner, i.Owner = bad, bad
		p, err := db.PreviewProvision(q, i)
		refused(t, p, err)
	}
}

func TestFailClosedInventory(t *testing.T) {
	mutations := []func(*db.Request, *db.Inventory){
		func(q *db.Request, i *db.Inventory) { q.Owner.AppID = 0; i.Owner = q.Owner },
		func(q *db.Request, i *db.Inventory) { q.Owner.ProjectID = -1; i.Owner = q.Owner },
		func(q *db.Request, i *db.Inventory) { q.Owner.EnvironmentID = 0; i.Owner = q.Owner },
		func(_ *db.Request, i *db.Inventory) { i.Administrator = false },
		func(_ *db.Request, i *db.Inventory) { i.Complete = false },
		func(_ *db.Request, i *db.Inventory) { i.Domain = "other.test" },
		func(_ *db.Request, i *db.Inventory) { i.Owner.AppID++ },
		func(_ *db.Request, i *db.Inventory) { i.Engine = "mysql" },
		func(_ *db.Request, i *db.Inventory) { i.Running = false },
		func(_ *db.Request, i *db.Inventory) { i.Installed = false },
		func(_ *db.Request, i *db.Inventory) { i.Version = "17" },
		func(_ *db.Request, i *db.Inventory) { i.Version = "" },
		func(_ *db.Request, i *db.Inventory) { i.Version = "17.2-private" },
		func(_ *db.Request, i *db.Inventory) { i.Roles = nil },
		func(_ *db.Request, i *db.Inventory) { i.Databases = nil },
		func(_ *db.Request, i *db.Inventory) { i.Records = nil },
		func(_ *db.Request, i *db.Inventory) { i.Roles = append(i.Roles, i.Roles[0]) },
		func(_ *db.Request, i *db.Inventory) { i.Databases = append(i.Databases, i.Databases[0]) },
		func(_ *db.Request, i *db.Inventory) { i.Records = append(i.Records, i.Records[0]) },
		func(_ *db.Request, i *db.Inventory) { i.Roles = []db.Role{} },
		func(_ *db.Request, i *db.Inventory) { i.Records = []db.Record{} },
		func(_ *db.Request, i *db.Inventory) { i.Roles[0].Scope.ProjectID++ },
		func(_ *db.Request, i *db.Inventory) { i.Roles[0].Scope.EnvironmentID++ },
		func(_ *db.Request, i *db.Inventory) { i.Roles[0].Scope.AppID++ },
		func(_ *db.Request, i *db.Inventory) { i.Roles[0].Elevated = true },
		func(_ *db.Request, i *db.Inventory) { i.Roles[0].LinkedElsewhere = true },
		func(_ *db.Request, i *db.Inventory) { i.Roles[0].Name = "PRIVATE" },
		func(_ *db.Request, i *db.Inventory) { i.Roles[0].Exists = false },
		func(_ *db.Request, i *db.Inventory) { i.Roles[0].OwnerDomain = "other.test" },
		func(_ *db.Request, i *db.Inventory) { i.Roles[0].OwnerDomain = "" },
		func(_ *db.Request, i *db.Inventory) { i.Roles[0].OwnerRecorded = false },
		func(_ *db.Request, i *db.Inventory) { i.Roles[0].MaterialRecorded = false },
		func(_ *db.Request, i *db.Inventory) { i.Records[0].Name = "PRIVATE" },
		func(_ *db.Request, i *db.Inventory) { i.Records[0].Username = "other_test_user" },
		func(_ *db.Request, i *db.Inventory) { i.Records[0].Owner.AppID++ },
		func(_ *db.Request, i *db.Inventory) { i.Records[0].Owner.ProjectID++ },
		func(_ *db.Request, i *db.Inventory) { i.Records[0].Owner.EnvironmentID++ },
		func(_ *db.Request, i *db.Inventory) { i.Databases[0].Name = "PRIVATE" },
		func(_ *db.Request, i *db.Inventory) { i.Databases[0].OwnerRole = "other_test_user" },
	}
	for j, change := range mutations {
		t.Run(strconv.Itoa(j), func(t *testing.T) {
			q, i, d := ready()
			change(&q, &i)
			p, err := db.PreviewProvision(q, i)
			refused(t, p, err)
			p, err = db.PreviewRestoreCopy(q, i, d)
			refused(t, p, err)
		})
	}
	q, i := clean()
	i.Roles = []db.Role{{Scope: q.Owner, Name: account, Exists: true, MaterialRecorded: true}}
	p, err := db.PreviewProvision(q, i)
	refused(t, p, err) // A live role proves nothing without a record.
	i.Roles[0].Exists = false
	p, err = db.PreviewProvision(q, i)
	refused(t, p, err) // Interrupted before any ownership evidence.
}

func TestRestoreCopy(t *testing.T) {
	q, i, d := ready()
	target := candidate + "_2"
	d.Occupied = []string{candidate + "_3", candidate}
	p, err := db.PreviewRestoreCopy(q, i, d)
	if err != nil || p.Copy == nil || p.Copy.Name != target || !p.PreviewOnly || p.Owner != q.Owner || p.Database != source || p.Username != account ||
		p.Copy.ProjectID != q.Owner.ProjectID || p.Copy.EnvironmentID != q.Owner.EnvironmentID || !p.Copy.Isolated || !p.Copy.Detached ||
		!p.Copy.DiscardNewOnLoadFailure || p.Copy.DumpID != d.ID || p.Copy.Stamp != d.Stamp || p.Copy.Bytes != d.Bytes ||
		p.Copy.ExpandedBytes != d.ExpandedBytes || len(p.EnvVars) != 0 ||
		!slices.Equal(p.Writes, []db.Mutation{db.CreateCopy, db.LoadIsolated, db.TrackDetachedCopy}) {
		t.Fatalf("%+v %v", p, err)
	}
	if d.Occupied[0] != candidate+"_3" {
		t.Fatal("mutated reservations")
	}
	slices.Reverse(d.Occupied)
	other, err := db.PreviewRestoreCopy(q, i, d)
	if err != nil || !reflect.DeepEqual(other, p) {
		t.Fatal("reservation order changed plan")
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"password", "address", "localhost", "://", "port", "secret", "occupied", "sha256", d.SHA256, "DATABASE_URL", "sql_text"} {
		if strings.Contains(string(data), s) {
			t.Errorf("unexpected %q in plan", s)
		}
	}
	d.Occupied = []string{}
	for n := 1; n <= 99; n++ {
		want := candidate
		if n > 1 {
			want += "_" + strconv.Itoa(n)
		}
		next, err := db.PreviewRestoreCopy(q, i, d)
		if err != nil || next.Copy == nil || next.Copy.Name != want || next.Copy.Name == next.Database {
			t.Fatalf("attempt %d: %+v %v", n, next, err)
		}
		d.Occupied = append(d.Occupied, want)
	}
	denied, err := db.PreviewRestoreCopy(q, i, d)
	refused(t, denied, err)
	if err != db.ErrOccupied {
		t.Fatal(err)
	}
	d.Occupied = append(d.Occupied, candidate+"_100")
	denied, err = db.PreviewRestoreCopy(q, i, d)
	refused(t, denied, err)
	if err != db.ErrInventory {
		t.Fatal(err)
	}
}

func TestRefuseUnsafeRestore(t *testing.T) {
	for j, change := range []func(*db.Dump){
		func(d *db.Dump) { d.Owner.AppID++ },
		func(d *db.Dump) { d.Owner.EnvironmentID++ },
		func(d *db.Dump) { d.Owner.ProjectID++ },
		func(d *db.Dump) { d.Domain = "foreign.test" },
		func(d *db.Dump) { d.Database = "other_test_db" },
		func(d *db.Dump) { d.Engine = "mysql" },
		func(d *db.Dump) { d.Version = "17.1" },
		func(d *db.Dump) { d.ID = 0 },
		func(d *db.Dump) { d.ID = 1 << 53 },
		func(d *db.Dump) { d.Verified = false },
		func(d *db.Dump) { d.RestoreTested = false },
		func(d *db.Dump) { d.Stamp = "20230229_000000" },
		func(d *db.Dump) { d.Stamp = "00000101_000000" },
		func(d *db.Dump) { d.Stamp = "20240229_235960" },
		func(d *db.Dump) { d.Stamp = "20240229_235959\n" },
		func(d *db.Dump) { d.Stamp = "/private/SECRET" },
		func(d *db.Dump) { d.SHA256 = "" },
		func(d *db.Dump) { d.SHA256 = strings.Repeat("z", 64); d.ObservedSHA256 = d.SHA256 },
		func(d *db.Dump) { d.SHA256 = strings.Repeat("0", 64); d.ObservedSHA256 = d.SHA256 },
		func(d *db.Dump) { d.ObservedSHA256 = strings.Repeat("b", 64) },
		func(d *db.Dump) { d.ObservedBytes++ },
		func(d *db.Dump) { d.Bytes = 0; d.ObservedBytes = 0 },
		func(d *db.Dump) {
			d.Bytes = db.MaxDumpBytes + 1
			d.ObservedBytes = d.Bytes
			d.ExpandedBytes = d.Bytes
			d.ScratchFreeBytes = math.MaxInt64
		},
		func(d *db.Dump) { d.ExpandedBytes = math.MaxInt64; d.ScratchFreeBytes = math.MaxInt64 },
		func(d *db.Dump) { d.ExpandedBytes = d.Bytes - 1 },
		func(d *db.Dump) { d.ScratchFreeBytes-- },
		func(d *db.Dump) { d.NamesComplete = false },
		func(d *db.Dump) { d.Occupied = nil },
		func(d *db.Dump) { d.Occupied = []string{candidate, candidate} },
		func(d *db.Dump) { d.Occupied = []string{candidate + "_01"} },
		func(d *db.Dump) { d.Occupied = []string{source} },
		func(d *db.Dump) { d.Occupied = []string{strings.Repeat("a", 64)} },
		func(d *db.Dump) { d.Occupied = []string{candidate + "_3", "PRIVATE"} },
	} {
		t.Run(strconv.Itoa(j), func(t *testing.T) {
			q, i, d := ready()
			change(&d)
			p, err := db.PreviewRestoreCopy(q, i, d)
			refused(t, p, err)
		})
	}
	q, i, d := ready()
	d.Bytes, d.ObservedBytes = db.MaxDumpBytes, db.MaxDumpBytes
	d.ExpandedBytes, d.ScratchFreeBytes = db.MaxExpandedBytes, db.MaxExpandedBytes+db.ScratchHeadroom+1
	if _, err := db.PreviewRestoreCopy(q, i, d); err != nil {
		t.Fatal(err)
	}
	i.Records[0].Owner.AppID = 0
	p, err := db.PreviewRestoreCopy(q, i, d)
	refused(t, p, err) // Provision may reattach this; restore cannot.
	i.Records[0].Owner = q.Owner
	i.Databases = []db.Database{}
	p, err = db.PreviewRestoreCopy(q, i, d)
	refused(t, p, err)
}
