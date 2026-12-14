// SPDX-License-Identifier: AGPL-3.0-or-later

// Package deliveryworker composes the existing paired fixture queue and
// release lifecycle behind owner-operated, private foreground stdio.
package deliveryworker

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"

	"github.com/salman0ansari/noust-go/internal/release"
)

const frameBytes = 512
const receiptBytes = 512

var jobID = regexp.MustCompile(`^[0-9a-f]{8}$`)

var (
	errBoundary   = errors.New("expected an ordinary owner, private delivery lab and separate owned anonymous pipes")
	errProtocol   = errors.New("invalid private delivery command or receipt transport")
	errInitReport = errors.New("private delivery pair initialized but receipt unavailable")
	errUncertain  = errors.New("delivery outcome uncertain; close this worker and use explicit local recovery")
)

type command struct {
	Seq    uint64  `json:"seq"`
	Op     string  `json:"op"`
	Job    string  `json:"job,omitempty"`
	Stage  string  `json:"stage,omitempty"`
	Expect *string `json:"expect,omitempty"`
	Tree   string  `json:"sha256,omitempty"`
	Index  string  `json:"index_sha256,omitempty"`
}

func parseCommand(line []byte) (command, bool) {
	var q command
	if len(line) < 2 || len(line) > frameBytes || line[0] != '{' || line[len(line)-1] != '\n' ||
		json.Unmarshal(line[:len(line)-1], &q) != nil || q.Seq == 0 {
		return command{}, false
	}
	encoded, err := json.Marshal(q)
	if err != nil || !bytes.Equal(encoded, line[:len(line)-1]) {
		return command{}, false
	}
	pins := q.Stage != "" || q.Expect != nil || q.Tree != "" || q.Index != ""
	switch q.Op {
	case "status", "quit":
		if pins || q.Job != "" {
			return command{}, false
		}
	case "submit", "get", "cancel":
		if pins || !jobID.MatchString(q.Job) {
			return command{}, false
		}
	case "approve":
		if !jobID.MatchString(q.Job) || q.Expect == nil || !release.ValidCheckPins(q.Stage, q.Tree, q.Index) ||
			(*q.Expect != "" && !release.ValidCheckPins(*q.Expect, q.Tree, q.Index)) {
			return command{}, false
		}
	default:
		return command{}, false
	}
	return q, true
}

// Receipts expose no release seal, token, timestamps, paths, bodies or
// owner metadata. Durable job state is distinct from worker lifecycle state.
type receipt struct {
	Seq             uint64  `json:"seq"`
	Op              string  `json:"op"`
	Result          string  `json:"result"`
	LocalOnly       bool    `json:"local_only"`
	Mode            string  `json:"mode,omitempty"`
	State           string  `json:"state,omitempty"`
	Reason          string  `json:"reason,omitempty"`
	Stage           string  `json:"stage,omitempty"`
	Current         *string `json:"current,omitempty"`
	Tree            string  `json:"sha256,omitempty"`
	Index           string  `json:"index_sha256,omitempty"`
	Job             string  `json:"job,omitempty"`
	Kind            string  `json:"kind,omitempty"`
	ReleaseID       string  `json:"release_id,omitempty"`
	Interrupted     *bool   `json:"interrupted,omitempty"`
	CancelRequested *bool   `json:"cancel_requested,omitempty"`
	Activating      *bool   `json:"activating,omitempty"`
}
