// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build cgo

package freshschema

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/salman0ansari/noust-go/internal/appshape"
)

func TestTrialPythonReference(t *testing.T) {
	raw, err := os.ReadFile("testdata/trial/reference.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Source string
		Cases  []struct {
			Team, Project, Environment, Domain, Outcome string
			Record                                      map[string]any
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fixture); err != nil || fixture.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" {
		t.Fatal("invalid pinned trial fixture")
	}
	seen := map[string]int{}
	for i, tc := range fixture.Cases {
		req := appshape.Creation{Team: tc.Team, Project: tc.Project, Environment: tc.Environment, Domain: tc.Domain}
		if !req.Valid() {
			t.Fatalf("case %d must reach the DML boundary", i)
		}
		trial, err := CheckedTrial(context.Background(), req)
		seen[tc.Outcome]++
		switch tc.Outcome {
		case "created":
			if err != nil || trial.SchemaVersion != 18 || trial.ApplicationTables != 183 {
				t.Fatalf("case %d failed on full fresh schema", i)
			}
			// Match the *serialized* projection, including every null,
			// false and zero. A missing field cannot compare as a Go zero.
			encoded, e := json.Marshal(trial.Record)
			var got map[string]any
			if e != nil || json.Unmarshal(encoded, &got) != nil || len(got) != 12 || !reflect.DeepEqual(got, tc.Record) {
				t.Fatalf("case %d record differs from Python", i)
			}
		case "missing", "duplicate":
			if err != ErrCheck || trial != (Trial{}) || tc.Record != nil {
				t.Fatalf("case %d must fail without partial output", i)
			}
		default:
			t.Fatalf("unknown case %d", i)
		}
	}
	if seen["created"] < 4 || seen["missing"] < 1 || seen["duplicate"] < 1 {
		t.Fatal("incomplete reference cases")
	}
}

func TestTrialIsolation(t *testing.T) {
	req := appshape.Creation{Team: "default", Project: "isolated", Environment: "one", Domain: "one.example.test"}
	ctx := context.Background()
	if r, err := CheckedTrial(ctx, appshape.Creation{}); r != (Trial{}) || err != ErrCheck {
		t.Fatal("empty request")
	}
	if r, err := CheckedTrial(nil, req); r != (Trial{}) || err != ErrCheck {
		t.Fatal("nil context")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if r, err := CheckedTrial(canceled, req); r != (Trial{}) || err != context.Canceled {
		t.Fatal("canceled result")
	}

	// Fail closed on a callback that returns with a transaction in flight
	// or if the caller cancels after work completed but before release.
	report, err := checkedMemory(ctx, func(c *sql.Conn) error {
		if _, e := c.ExecContext(ctx, "BEGIN IMMEDIATE"); e != nil {
			t.Fatal(e)
		}
		return nil
	})
	if report != (Report{}) || err != ErrCheck {
		t.Fatal("open transaction leaked into report")
	}
	late, stop := context.WithCancel(ctx)
	defer stop()
	report, err = checkedMemory(late, func(c *sql.Conn) error {
		if _, e := trialStore(late, c, req); e != nil {
			t.Fatal(e)
		}
		stop()
		return nil
	})
	if report != (Report{}) || err != context.Canceled {
		t.Fatal("late cancellation returned a report")
	}

	// Reuse names in separate, simultaneous connections. There can be no
	// collision, cross-request sequence or carry-over to a fresh Check.
	const count = 4
	results := make(chan Trial, count)
	for i := 0; i < count; i++ {
		go func() {
			result, e := CheckedTrial(ctx, req)
			if e != nil {
				result = Trial{}
			}
			results <- result
		}()
	}
	first := <-results
	if first.Record.AppID != 1 || first.Record.PrimaryID != 1 {
		t.Error("unexpected first sequence")
	}
	for i := 1; i < count; i++ {
		if <-results != first {
			t.Error("concurrent trials diverged")
		}
	}
	if r, e := Check(ctx); e != nil || r.Accounts != 0 || r.Grants != 0 || r.Fingerprint != structureSHA256 {
		t.Fatal("bootstrap after trial")
	}
}
