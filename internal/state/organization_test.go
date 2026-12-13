// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
)

func TestOrganizationReadIsolation(t *testing.T) {
	db := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(`INSERT INTO teams (id,slug,name) VALUES(3,'other','Another');
        INSERT INTO projects (id,team_id,slug,name) VALUES(4,3,'shop','Other shop');
        INSERT INTO environments(id,project_id,slug,name) VALUES(5,4,'test','Testing');`); err != nil {
			t.Fatal(err)
		}
	}))
	ctx := context.Background()
	teams, err := db.ListTeams(ctx)
	if err != nil || len(teams) != 2 || teams[0].Slug != "other" || teams[0].Role != nil {
		t.Fatal("unexpected teams")
	}
	projects, err := db.ListProjects(ctx, " DEMO ")
	if err != nil || len(projects) != 1 || projects[0].TeamID != 1 || !reflect.DeepEqual(projects[0].Environments, []string{"production"}) {
		t.Fatal("projects cross teams")
	}
	envs, err := db.ListEnvironments(ctx, "", "SHOP")
	if err != nil || len(envs) != 2 || envs[0].ProjectID != 4 {
		t.Fatal("unexpected environments")
	}
	if _, err := db.RoleCatalog(ctx, nil, nil); !errors.Is(err, ErrSchema) {
		t.Fatal("invented missing role table")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.ListTeams(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := db.ListProjects(cancelled, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := db.ListEnvironments(cancelled, "", ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRoleMetadataIsNotAGrant(t *testing.T) {
	db := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(`CREATE TABLE roles (name TEXT,kind TEXT,permissions TEXT,edited INTEGER);
          INSERT INTO roles VALUES ('owner','protected','[]',0),('viewer','seeded','["test.operate"]',0),
          ('operator','seeded','[]',1),('edited','custom','["test.read","test.read","unknown"]',0),
          ('damaged','custom','broken',0);`); err != nil {
			t.Fatal(err)
		}
	}))
	expected := map[string][]string{"owner": {"test.operate", "test.read"}, "viewer": {"test.read"}, "operator": {}, "edited": {"test.read"}, "damaged": {}}
	catalog, err := db.RoleCatalog(context.Background(), map[string][]string{
		"owner": {"test.operate", "test.read"}, "viewer": {"test.read"}, "operator": {"test.operate"},
	}, map[string]string{"test.read": "read", "test.operate": "operate"})
	if err != nil || !reflect.DeepEqual(catalog, expected) {
		t.Fatalf("%v: %v", err, catalog)
	}
}
