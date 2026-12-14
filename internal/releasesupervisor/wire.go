// SPDX-License-Identifier: AGPL-3.0-or-later

// Package releasesupervisor manages one owned foreground Go child for a
// pinned disposable release. Its private pipe protocol grants no release edit
// authority or network credentials.
package releasesupervisor

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/netip"
)

type Approval struct {
	Root, Current, Tree, Index string
}

var (
	ErrBoundary = errors.New("expected an ordinary user, separate private anonymous pipes and a verified release")
	ErrProtocol = errors.New("invalid private supervisor frame or receipt transport")
	ErrStop     = errors.New("the owned service did not stop cleanly")
)

const (
	commandSize = 128
	receiptSize = 512
)

type command struct {
	Seq uint64 `json:"seq"`
	Op  string `json:"op"`
}

func parseCommand(line []byte) (command, bool) {
	var q command
	if len(line) > commandSize || !decodeCanonical(line, &q) {
		return command{}, false
	}
	switch q.Op {
	case "start", "status", "stop", "restart", "quit":
		return q, true
	default:
		return command{}, false
	}
}

type readiness struct {
	Status     string `json:"status"`
	LocalOnly  bool   `json:"local_only"`
	Endpoint   string `json:"endpoint"`
	Current    string `json:"current"`
	Tree       string `json:"sha256"`
	Index      string `json:"index_sha256"`
	IndexBytes int64  `json:"index_bytes"`
	Generation uint64 `json:"generation"`
}

func decodeCanonical(line []byte, target any) bool {
	if len(line) < 2 || line[0] != '{' || line[len(line)-1] != '\n' ||
		json.Unmarshal(line[:len(line)-1], target) != nil {
		return false
	}
	encoded, err := json.Marshal(target)
	return err == nil && bytes.Equal(encoded, line[:len(line)-1])
}

func parseReady(line []byte, approved Approval, bytes int64) (readiness, bool) {
	var r readiness
	if len(line) > receiptSize || !decodeCanonical(line, &r) ||
		r.Status != "ready" || !r.LocalOnly || r.Generation != 0 ||
		r.Current != approved.Current || r.Tree != approved.Tree ||
		r.Index != approved.Index || bytes < 1 || bytes > 1<<20 || r.IndexBytes != bytes {
		return readiness{}, false
	}
	endpoint, err := netip.ParseAddrPort(r.Endpoint)
	if err != nil || endpoint.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) ||
		endpoint.Port() == 0 || endpoint.String() != r.Endpoint {
		return readiness{}, false
	}
	return r, true
}

type recoveryStatus struct {
	State string `json:"state"`
	Used  int    `json:"used"`
	Max   int    `json:"max"`
}

// This acknowledgement contains diagnostics, never an access capability.
type receipt struct {
	Seq        uint64          `json:"seq"`
	Op         string          `json:"op"`
	Result     string          `json:"result"`
	State      string          `json:"state"`
	LocalOnly  bool            `json:"local_only"`
	Instance   uint64          `json:"instance"`
	Reason     string          `json:"reason,omitempty"`
	ChildPID   int             `json:"child_pid,omitempty"`
	Endpoint   string          `json:"endpoint,omitempty"`
	Current    string          `json:"current,omitempty"`
	Tree       string          `json:"sha256,omitempty"`
	Index      string          `json:"index_sha256,omitempty"`
	IndexBytes int64           `json:"index_bytes,omitempty"`
	Recovery   *recoveryStatus `json:"recovery,omitempty"`
}
