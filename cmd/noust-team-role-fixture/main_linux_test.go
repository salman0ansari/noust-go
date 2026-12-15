// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/teamrolefixture"
)

func roleCommand[T any](t *testing.T, want int, input string, argv ...string) T {
	t.Helper()
	var out, stderr bytes.Buffer
	if got := run(context.Background(), argv, strings.NewReader(input), &out, &stderr); got != want {
		t.Fatalf("status=%d want=%d: %s", got, want, stderr.String())
	}
	var v T
	if want == 0 {
		if stderr.Len() != 0 || strings.Contains(out.String(), "/tmp/") || json.Unmarshal(out.Bytes(), &v) != nil {
			t.Fatal("private path or malformed result")
		}
	} else if out.Len() != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), "/tmp/") {
		t.Fatal("refusal emitted a path or partial admission")
	}
	return v
}

func TestTeamRoleFixtureCLI(t *testing.T) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("ordinary synthetic fixture owner required")
	}
	root, err := os.MkdirTemp("/tmp", "noust-role-cli-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	name := filepath.Join(root, "noust-team-role-fixture-cli")
	first := roleCommand[teamrolefixture.Revision](t, 0, "", "init", "--root", name)
	change := `{"actor_id":1,"team_id":1,"account_id":2,"operation":"set","role":"operator"}`
	plan := []string{"plan", "--root", name, "--expect", first.SHA256, "--input", "-"}
	duplicate := strings.Replace(change, `"actor_id":1`, `"actor_id":99,"actor_id":1`, 1)
	roleCommand[teamrolefixture.Decision](t, 2, duplicate, plan...)
	d := roleCommand[teamrolefixture.Decision](t, 0, change, plan...)
	if d.Next == nil || !d.Allowed {
		t.Fatal("expected current reviewed admission")
	}
	flags := []string{"apply", "--root", name, "--expect", first.SHA256, "--review", d.SHA256, "--input", "-"}
	roleCommand[teamrolefixture.Applied](t, 2, change, flags...)
	flags = append(flags, "--fixture-change")
	after := roleCommand[teamrolefixture.Applied](t, 0, change, flags...)
	inspect := []string{"inspect", "--root", name, "--account", "2", "--team", "1", "--expect"}
	i := roleCommand[teamrolefixture.Inspection](t, 0, "", append(inspect, d.Next.SHA256)...)
	roleCommand[teamrolefixture.Inspection](t, 1, "", append(inspect, first.SHA256)...)
	if after.Revision != *d.Next || i.Revision != after.Revision || !i.Access.AppDeploy || i.Access.MachineAdmin {
		t.Fatal("durable scoped effect was not reflected in independent readback")
	}
}
