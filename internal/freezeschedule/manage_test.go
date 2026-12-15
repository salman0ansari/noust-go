// SPDX-License-Identifier: AGPL-3.0-or-later

package freezeschedule

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"
)

//go:embed testdata/manage_cases.json
var managedOracle []byte

func TestPinnedPythonFreezeManagement(t *testing.T) {
	var oracle struct {
		App       string   `json:"app"`
		Apps      []string `json:"apps"`
		Sequences []struct {
			Name  string `json:"name"`
			Steps []struct {
				Now      time.Time `json:"now"`
				Request  Change    `json:"request"`
				Error    string    `json:"error"`
				Created  *Freeze   `json:"created"`
				Lifted   []Freeze  `json:"lifted"`
				Calendar Calendar  `json:"calendar"`
				View     Decision  `json:"view"`
			} `json:"steps"`
		} `json:"sequences"`
	}
	if err := json.Unmarshal(managedOracle, &oracle); err != nil || len(oracle.Sequences) != 5 {
		t.Fatalf("no pinned management oracle: %v", err)
	}
	total := 0
	for _, sequence := range oracle.Sequences {
		t.Run(sequence.Name, func(t *testing.T) {
			before := Calendar{Apps: oracle.Apps, Rows: []Freeze{}}
			for i, step := range sequence.Steps {
				total++
				t.Run(fmt.Sprintf("%02d", i+1), func(t *testing.T) {
					input, _ := json.Marshal(before)
					p, err := before.PlanChange(step.Request, step.Now)
					afterInput, _ := json.Marshal(before)
					if string(afterInput) != string(input) {
						t.Fatal("planning changed the supplied catalog")
					}
					if step.Error != "" {
						got := ""
						var field *FieldError
						switch {
						case errors.As(err, &field):
							got = field.Field
						case errors.Is(err, ErrUnknownApp):
							got = "unknown-app"
						case errors.Is(err, ErrReplace):
							got = "replace"
						}
						if got != step.Error || !reflect.DeepEqual(p, Plan{}) {
							t.Fatalf("wanted error %s, got %v", step.Error, err)
						}
					} else {
						if err != nil || !reflect.DeepEqual(p.Created, step.Created) ||
							!reflect.DeepEqual(p.Lifted, step.Lifted) {
							t.Fatalf("wanted matching creation/lift results: %v", err)
						}
						before = p.Calendar
					}
					if !reflect.DeepEqual(before, step.Calendar) {
						t.Fatalf("calendar differs from pinned history at step %d", i+1)
					}
					v, err := before.View(oracle.App, step.Now)
					if err != nil || !reflect.DeepEqual(v, step.View) {
						t.Fatalf("history/active decision differs: %+v %v", v, err)
					}
				})
			}
		})
	}
	if total != 52 {
		t.Fatalf("expected 52 pinned management steps, got %d", total)
	}
}

func TestFreezePlanDetachedAndTyped(t *testing.T) {
	clock := time.Date(2026, 12, 15, 11, 30, 12, 345000, time.UTC)
	app, actor := "fixture.test", "creator"
	empty := Calendar{Apps: []string{app}, Rows: []Freeze{}}
	end := clock.Add(time.Hour)
	p, err := empty.PlanChange(Change{Create: &Creation{Domain: &app, By: &actor, Reason: "test", EndsAt: &end}}, clock)
	if err != nil || p.Calendar.Validate() != nil || !p.Changed() {
		t.Fatal("no detached initial plan", err)
	}
	*p.Created.Domain, *p.Created.CreatedBy = "other.test", "someone else"
	*p.Created.EndsAt = clock
	projection := p.Calendar.GateRows()
	*projection[0].Domain = "scope mutation"
	if f := p.Calendar.Rows[0]; *f.Domain != app || *f.CreatedBy != actor || f.EndsAt.Before(end.Truncate(time.Second)) {
		t.Fatal("the intent or gate projection aliased the calendar")
	}
	for _, h := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		r, err := empty.PlanChange(Change{Create: &Creation{Reason: "test", Hours: &h}}, clock)
		var field *FieldError
		if !errors.As(err, &field) || field.Field != "hours" || !reflect.DeepEqual(r, Plan{}) {
			t.Fatal("nonfinite hours did not fail closed")
		}
	}
	exhausted := Calendar{Apps: []string{}, Rows: []Freeze{}, LastID: math.MaxInt64}
	_, err = exhausted.PlanChange(Change{Create: &Creation{Reason: "test"}}, clock)
	if !errors.Is(err, ErrCapacity) {
		t.Fatal("reused an exhausted identifier")
	}
	if _, err := empty.PlanChange(Change{Create: &Creation{Reason: "x"}, Lift: &LiftRequest{}}, clock); !errors.Is(err, ErrChange) {
		t.Fatal("accepted an ambiguous change")
	}
}

func TestMalformedManagedCalendarIsNotADecision(t *testing.T) {
	clock := time.Date(2026, time.December, 15, 8, 0, 0, 0, time.UTC)
	app := "fixture.test"
	f := Freeze{Row: Row{ID: 1, Domain: &app, StartsAt: clock}, Reason: "fixture", CreatedAt: clock}
	ok := Calendar{Apps: []string{app}, LastID: 1, Rows: []Freeze{f}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*Calendar){
		func(c *Calendar) { c.Apps = nil },
		func(c *Calendar) { c.Rows = nil },
		func(c *Calendar) { c.LastID = 0 },
		func(c *Calendar) { c.Rows = append(c.Rows, f) },
		func(c *Calendar) { c.Apps = []string{} },
		func(c *Calendar) { c.Apps = append(c.Apps, app) },
		func(c *Calendar) { c.Rows[0].CreatedAt = clock.Add(time.Microsecond) },
		func(c *Calendar) { c.Rows[0].Reason = " untrimmed " },
		func(c *Calendar) { c.Rows[0].LiftedBy = &app },
	} {
		copy := ok.copy()
		edit(&copy)
		d, err := copy.View(app, clock)
		if !errors.Is(err, ErrSnapshot) || !reflect.DeepEqual(d, Decision{}) {
			t.Fatal("malformed calendar yielded a decision")
		}
	}
}
