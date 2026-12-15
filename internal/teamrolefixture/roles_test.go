// SPDX-License-Identifier: AGPL-3.0-or-later

package teamrolefixture

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
)

func TestPinnedPythonMembershipAndScope(t *testing.T) {
	var fixtures []struct {
		Name  string
		Steps []struct {
			Request Change
			Strict  string `json:"stricter_go_reason"`
			Python  struct {
				Allowed       bool
				Reason        string
				Before, After *AccessObservation
			}
		}
	}
	b, err := os.ReadFile("testdata/cases.json")
	if err != nil || json.Unmarshal(b, &fixtures) != nil || len(fixtures) != 12 {
		t.Fatal("pinned membership decision data unavailable")
	}
	total, strict := 0, 0
	for _, trial := range fixtures {
		t.Run(trial.Name, func(t *testing.T) {
			r := seededRoster()
			for _, x := range trial.Steps {
				total++
				p, err := decision(r, Revision{}, x.Request)
				if x.Python.Reason == "invalid_input" {
					if !errors.Is(err, ErrInput) {
						t.Fatal("unknown role was treated as valid")
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				if x.Strict != "" {
					strict++
					if !x.Python.Allowed || p.Allowed || p.Reason != x.Strict || p.Before != nil || p.After != nil {
						t.Fatalf("incorrect explicit tightening: %+v against %+v", p, x.Python)
					}
					continue
				}
				if p.Allowed != x.Python.Allowed || p.Reason != x.Python.Reason ||
					!reflect.DeepEqual(p.Before, x.Python.Before) || !reflect.DeepEqual(p.After, x.Python.After) {
					t.Fatalf("different decision or exact permissions: %+v versus %+v", p, x.Python)
				}
				if p.Changed {
					at, err := evaluate(r, p.Request)
					if err != nil || !at.allow || !at.change {
						t.Fatal("the admitted transition was not reproducible")
					}
					r = at.after
				}
			}
		})
	}
	if total != 42 || strict != 3 {
		t.Fatalf("wrong reference coverage: common=%d stricter=%d", total-strict, strict)
	}
}

func TestExactRoleNamesAndRequestedShape(t *testing.T) {
	for _, s := range []string{"admİn", "ａｄｍｉｎ", "admin\x00", "owner-impersonator"} {
		if _, err := (Change{Actor: 1, Team: 1, Account: 2, Operation: Set, Role: s}).normalized(); !errors.Is(err, ErrInput) {
			t.Fatal("unknown or ambiguous role name became a grant")
		}
	}
	n, err := (Change{Actor: 1, Team: 1, Account: 2, Operation: Set, Role: "\x1e ADMIN\x1f"}).normalized()
	if err != nil || n.Role != "admin" {
		t.Fatal("did not match ordinary Python role normalization")
	}
}
