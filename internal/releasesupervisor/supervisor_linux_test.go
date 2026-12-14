// SPDX-License-Identifier: AGPL-3.0-or-later

package releasesupervisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSupervisorCanonicalCommands(t *testing.T) {
	for _, op := range []string{"start", "stop", "status", "restart", "quit"} {
		line := []byte(`{"seq":4,"op":"` + op + "\"}\n")
		cmd, ok := parseCommand(line)
		if !ok || cmd != (command{4, op}) {
			t.Fatalf("valid operation refused: %s", op)
		}
	}
	for _, invalid := range []string{
		"", "{}", "{\"seq\":1,\"op\":\"start\"}", "{\"seq\":1,\"op\":\"start\"}\r\n",
		"{\"seq\":1, \"op\":\"start\"}\n", "{\"op\":\"start\",\"seq\":1}\n",
		"{\"seq\":1,\"seq\":2,\"op\":\"start\"}\n", "{\"seq\":1,\"op\":\"start\",\"pid\":9}\n",
		"{\"seq\":1,\"op\":\"arbitrary\"}\n", "{\"seq\":-1,\"op\":\"stop\"}\n",
		"{\"seq\":18446744073709551616,\"op\":\"stop\"}\n", strings.Repeat("z", commandSize+1),
	} {
		if _, ok := parseCommand([]byte(invalid)); ok {
			t.Fatal("noncanonical, unbounded or unsupported command accepted")
		}
	}
}

func TestSupervisorReadinessAndChildArgs(t *testing.T) {
	a := Approval{Root: "/absolute/local release", Current: strings.Repeat("a", 24),
		Tree: strings.Repeat("b", 64), Index: strings.Repeat("c", 64)}
	r := readiness{
		Status: "ready", LocalOnly: true, Endpoint: "127.0.0.1:12345",
		Current: a.Current, Tree: a.Tree, Index: a.Index, IndexBytes: 19,
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	wire := string(raw) + "\n"
	if ready, ok := parseReady([]byte(wire), a, 19); !ok || ready != r {
		t.Fatal("rejected valid held READY")
	}
	for _, invalid := range []string{
		strings.Replace(wire, "127.0.0.1:12345", "127.0.0.1:0", 1),
		strings.Replace(wire, "127.0.0.1:12345", "0.0.0.0:12345", 1),
		strings.Replace(wire, "127.0.0.1:12345", "[::ffff:127.0.0.1]:12345", 1),
		strings.Replace(wire, a.Tree, strings.Repeat("e", 64), 1),
		strings.Replace(wire, a.Index, strings.Repeat("e", 64), 1),
		strings.Replace(wire, `"index_bytes":19`, `"index_bytes":18`, 1),
		strings.Replace(wire, `,"generation":0`, "", 1),
		strings.Replace(wire, `"generation":0`, `"generation":1`, 1),
		strings.Replace(wire, `"generation":0`, `"generation":0,"unexpected":"not a receipt"`, 1),
	} {
		if _, ok := parseReady([]byte(invalid), a, 19); ok {
			t.Fatal("accepted changed, nonlocal or incomplete readiness")
		}
	}
	want := []string{"release", "serve-reload-local", "--root", a.Root, "--current", a.Current,
		"--sha256", a.Tree, "--index-sha256", a.Index, "--bind", "127.0.0.1:0", "--cap-fd", "3"}
	if !reflect.DeepEqual(childArgs(a), want) {
		t.Fatal("unexpected process invocation")
	}
}

func TestSupervisorCapabilityIsOnePrivateLine(t *testing.T) {
	key := strings.Repeat("a", 64) + "\n"
	for i, sample := range []string{key, key + "x", strings.Repeat("A", 64) + "\n", key[:63], key[:64]} {
		in, out, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, err = out.Write([]byte(sample))
		_ = out.Close()
		if err != nil {
			in.Close()
			t.Fatal(err)
		}
		got := consumeCapability(in, time.Now().Add(time.Second))
		in.Close()
		if got != (i == 0) {
			t.Fatalf("private frame case %d acceptance=%v", i, got)
		}
	}
}

type testWorker struct {
	pid                 int
	live, clean, reaped bool
	events              *[]string
}

func (c *testWorker) alive() bool { return c.live }
func (c *testWorker) wait(time.Duration) (bool, bool) {
	return c.clean && c.reaped, !c.live && c.reaped
}
func (c *testWorker) status() childStatus {
	return childStatus{c.pid, readiness{Endpoint: "127.0.0.1:12345", Current: "proof", IndexBytes: 19}}
}
func (c *testWorker) stop() (bool, bool) {
	*c.events = append(*c.events, "stop:"+strconv.Itoa(c.pid))
	if c.reaped {
		c.live = false
	}
	return c.clean && c.reaped, c.reaped
}

func TestSupervisorFencesStaleRestartAndReapsBeforeStarting(t *testing.T) {
	ctx := context.Background()
	var events []string
	stale, failStart := false, false
	serial := 100
	a := actor{
		check: func(context.Context) (int64, error) {
			events = append(events, "verify")
			if stale {
				return 0, ErrBoundary
			}
			return 19, nil
		},
		start: func(_ context.Context, n int64) (worker, error) {
			if n != 19 {
				t.Fatal("invalid index size in process launch")
			}
			serial++
			events = append(events, "start:"+strconv.Itoa(serial))
			if failStart {
				return nil, errStartup
			}
			return &testWorker{pid: serial, live: true, clean: true, reaped: true, events: &events}, nil
		},
	}
	expect := func(seq uint64, op, result, state, reason string, instance uint64, pid int, quit bool, want ...string) {
		t.Helper()
		events = nil
		got, done, err := a.step(ctx, command{seq, op})
		if err != nil || got.Result != result || got.State != state || got.Reason != reason ||
			got.Instance != instance || got.ChildPID != pid || done != quit || !got.LocalOnly || got.Seq != seq || got.Op != op ||
			!reflect.DeepEqual(events, want) {
			t.Fatalf("command %d %s got %+v, quit=%v, errors=%v, events=%v", seq, op, got, done, err, events)
		}
		if state == "stopped" {
			wire, _ := json.Marshal(got)
			if strings.Contains(string(wire), "child_pid") || strings.Contains(string(wire), "endpoint") ||
				strings.Contains(string(wire), "sha256") {
				t.Fatal("stopped receipt retained diagnostics from an old child")
			}
		}
	}
	expect(1, "status", "status", "stopped", "", 0, 0, false)
	expect(2, "start", "started", "running", "", 1, 101, false, "verify", "start:101", "verify")
	expect(2, "restart", "refused", "running", "sequence", 1, 101, false)
	expect(4, "stop", "refused", "running", "sequence", 1, 101, false)
	expect(3, "start", "refused", "running", "already-running", 1, 101, false)
	expect(4, "status", "status", "running", "", 1, 101, false)
	stale = true
	expect(5, "restart", "refused", "running", "stale-pin", 1, 101, false, "verify")
	stale = false
	expect(6, "restart", "restarted", "running", "", 2, 102, false, "verify", "stop:101", "verify", "start:102", "verify")
	failStart = true
	expect(7, "restart", "failed", "stopped", "startup", 2, 0, false, "verify", "stop:102", "verify", "start:103")
	expect(8, "stop", "already-stopped", "stopped", "", 2, 0, false)
	failStart = false
	expect(9, "restart", "started", "running", "", 3, 104, false, "verify", "start:104", "verify")
	expect(10, "quit", "quit", "stopped", "", 3, 0, true, "stop:104")
}

func TestSupervisorDoesNotReplaceForcedOrUnconfirmedChild(t *testing.T) {
	for _, reaped := range []bool{true, false} {
		var events []string
		a := actor{
			check: func(context.Context) (int64, error) { return 19, nil },
			start: func(context.Context, int64) (worker, error) {
				t.Fatal("attempted a new child after a failed stop")
				return nil, nil
			},
			child:    &testWorker{pid: 101, live: true, clean: false, reaped: reaped, events: &events},
			instance: 1,
		}
		got, _, err := a.step(context.Background(), command{1, "restart"})
		if reaped {
			if err != nil || got.Result != "failed" || got.Reason != "stop" || got.State != "stopped" ||
				got.Instance != 1 || got.ChildPID != 0 {
				t.Fatalf("confirmed forced stop reported incorrectly: %+v %v", got, err)
			}
		} else if !errors.Is(err, ErrStop) || got != (receipt{}) || !a.unconfirmed {
			t.Fatal("unconfirmed stop emitted an acknowledgement")
		}
		if !reflect.DeepEqual(events, []string{"stop:101"}) {
			t.Fatal("owned child was stopped more than once or not stopped")
		}
	}
}

func TestSupervisorRefusesReadyChildWhenBootAnchorDiverges(t *testing.T) {
	attempts := 0
	var events []string
	a := actor{
		check: func(context.Context) (int64, error) {
			attempts++
			if attempts == 2 {
				return 0, ErrBoundary
			}
			return 19, nil
		},
		start: func(context.Context, int64) (worker, error) {
			return &testWorker{pid: 101, live: true, clean: true, reaped: true, events: &events}, nil
		},
	}
	got, _, err := a.step(context.Background(), command{1, "start"})
	if err != nil || got.State != "stopped" || got.Result != "failed" || got.Reason != "stale-pin" ||
		got.Instance != 0 || got.ChildPID != 0 || !reflect.DeepEqual(events, []string{"stop:101"}) {
		t.Fatalf("a READY child on an unanchored root was adopted: %+v %v", got, err)
	}
}

func TestSupervisorRechecksBeforeStartingAfterCleanStop(t *testing.T) {
	checks := 0
	var events []string
	a := actor{
		check: func(context.Context) (int64, error) {
			checks++
			if checks > 1 {
				return 0, ErrBoundary
			}
			return 19, nil
		},
		start: func(context.Context, int64) (worker, error) {
			t.Fatal("started a replacement after the workspace changed during the stop")
			return nil, nil
		},
		child:    &testWorker{pid: 101, live: true, clean: true, reaped: true, events: &events},
		instance: 1,
	}
	got, _, err := a.step(context.Background(), command{1, "restart"})
	if err != nil || got.Result != "failed" || got.Reason != "stale-pin" || got.State != "stopped" ||
		got.Instance != 1 || got.ChildPID != 0 || checks != 2 || !reflect.DeepEqual(events, []string{"stop:101"}) {
		t.Fatalf("restart after anchored workspace drift: %+v %v", got, err)
	}
}

func TestSupervisorStatusReapsAnExitedChildWithoutRestarting(t *testing.T) {
	var events []string
	a := actor{
		child:    &testWorker{pid: 101, live: false, clean: false, reaped: true, events: &events},
		instance: 1,
	}
	got, _, err := a.step(context.Background(), command{1, "status"})
	if err != nil || got.Result != "status" || got.State != "stopped" || got.Instance != 1 ||
		got.ChildPID != 0 || len(events) != 0 || a.child != nil {
		t.Fatalf("exited child not reflected in status: %+v %v", got, err)
	}
}
