// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/salman0ansari/noust-go/internal/freezeschedule"
	"github.com/salman0ansari/noust-go/internal/jobqueue"
)

const (
	schema     = "noust-deploy-fixture/v1"
	domain     = "deployment.fixture.test"
	maxInput   = 32 << 10
	maxWindows = 32
	maxSteps   = 12
)

var (
	errScenario = errors.New("invalid fixture input: use the exact bounded v1 JSON schema and explicit UTC times")
	utcClock    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?Z$`)
)

type step struct {
	artifact                string
	review, submit, execute time.Time
}

type scenario struct {
	start  time.Time
	policy jobqueue.TimedSnapshot
	steps  []step
}

func readScenario(in io.Reader) (scenario, error) {
	if in == nil {
		return scenario{}, errScenario
	}
	raw, err := io.ReadAll(io.LimitReader(in, maxInput+1))
	if err != nil || len(raw) > maxInput || !utf8.Valid(raw) {
		return scenario{}, errScenario
	}
	f, err := object(raw, "schema", "start", "rollout", "windows", "steps")
	if err != nil || stringValue(f["schema"]) != schema {
		return scenario{}, errScenario
	}
	s := scenario{
		start: jsonTime(f["start"]),
		policy: jobqueue.TimedSnapshot{Domain: domain, Target: jobqueue.PrimarySite,
			Trigger: jobqueue.AutomaticTrigger, Rollout: jobqueue.RolloutState(stringValue(f["rollout"]))},
	}
	windows, err := array(f["windows"], maxWindows)
	if err != nil || s.start.IsZero() {
		return scenario{}, errScenario
	}
	s.policy.Rows = make([]freezeschedule.Row, 0, len(windows))
	for _, raw := range windows {
		r, err := window(raw)
		if err != nil {
			return scenario{}, errScenario
		}
		s.policy.Rows = append(s.policy.Rows, r)
	}
	if err := s.policy.Validate(); err != nil {
		return scenario{}, errScenario
	}
	items, err := array(f["steps"], maxSteps)
	if err != nil || len(items) == 0 {
		return scenario{}, errScenario
	}
	previous := s.start
	for _, raw := range items {
		f, err := object(raw, "artifact", "review_at", "submit_at", "run_at")
		if err != nil {
			return scenario{}, errScenario
		}
		w := step{artifact: stringValue(f["artifact"]), review: jsonTime(f["review_at"]),
			submit: jsonTime(f["submit_at"]), execute: jsonTime(f["run_at"])}
		if _, ok := samples[w.artifact]; !ok || w.review.Before(previous) ||
			w.submit.Before(w.review) || w.execute.Before(w.submit) {
			return scenario{}, errScenario
		}
		s.steps = append(s.steps, w)
		previous = w.execute
	}
	return s, nil
}

func window(raw json.RawMessage) (freezeschedule.Row, error) {
	f, err := object(raw, "id", "scope", "starts_at", "ends_at")
	if err != nil {
		return freezeschedule.Row{}, errScenario
	}
	var r freezeschedule.Row
	if err := json.Unmarshal(f["id"], &r.ID); err != nil || r.ID <= 0 {
		return freezeschedule.Row{}, errScenario
	}
	switch stringValue(f["scope"]) {
	case "app":
		root := domain
		r.Domain = &root
	case "server":
	default:
		return freezeschedule.Row{}, errScenario
	}
	r.StartsAt = jsonTime(f["starts_at"])
	if r.StartsAt.IsZero() {
		return freezeschedule.Row{}, errScenario
	}
	if !bytes.Equal(bytes.TrimSpace(f["ends_at"]), []byte("null")) {
		end := jsonTime(f["ends_at"])
		if end.IsZero() || end.Before(r.StartsAt) {
			return freezeschedule.Row{}, errScenario
		}
		r.EndsAt = &end
	}
	return r, nil
}

func parseTime(s string) time.Time {
	if !utcClock.MatchString(s) {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.UnixMicro() <= 0 {
		return time.Time{}
	}
	return t.UTC()
}

func jsonTime(raw json.RawMessage) time.Time { return parseTime(stringValue(raw)) }

func stringValue(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// Use the exact key set rather than encoding/json's case-insensitive struct
// matching or last-key-wins map handling. Every nested object is separately
// checked. A required null timestamp is not the same as an omitted key.
func object(raw []byte, keys ...string) (map[string]json.RawMessage, error) {
	m := make(map[string]json.RawMessage, len(keys))
	for _, k := range keys {
		m[k] = nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, errScenario
	}
	count := 0
	for d.More() {
		t, err := d.Token()
		k, ok := t.(string)
		if err != nil || !ok {
			return nil, errScenario
		}
		existing, expected := m[k]
		if !expected || existing != nil {
			return nil, errScenario
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, errScenario
		}
		count++
		m[k] = v
	}
	t, err = d.Token()
	if err != nil || t != json.Delim('}') || count != len(keys) {
		return nil, errScenario
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errScenario
	}
	return m, nil
}

func array(raw json.RawMessage, max int) ([]json.RawMessage, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || items == nil || len(items) > max {
		return nil, errScenario
	}
	return items, nil
}
