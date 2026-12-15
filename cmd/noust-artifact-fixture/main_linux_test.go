// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package main

import (
	"context"
	"strings"
	"testing"
)

const explicitFixtureJSON = `{"schema":"noust-artifact-fixture/v1","start":"2026-12-15T00:00:00Z","rollout":"enabled","server_freeze":null,"steps":[{"fixture":"/tmp/sample/noust-static-reuse-1","bundle":"/tmp/sample/noust-static-artifact-1","build_review_sha256":"pin","reuse_review_sha256":"another","review_at":"2026-12-15T00:00:00Z","submit_at":"2026-12-15T00:00:00Z","run_at":"2026-12-15T00:00:00Z"}]}`

func TestArtifactCommandExactInputAndPermits(t *testing.T) {
	ctx := context.Background()
	if _, err := readExercise(ctx, strings.NewReader("\n"+explicitFixtureJSON+"\n")); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(explicitFixtureJSON, `"server_freeze":null,`, "", 1),
		strings.Replace(explicitFixtureJSON, `"fixture":`, `"Fixture":`, 1),
		strings.Replace(explicitFixtureJSON, `"rollout":`, `"rollout":"paused","rollout":`, 1),
		strings.Replace(explicitFixtureJSON, `"server_freeze":null`, `"server_freeze":{"ends_at":null,"starts_at":"2026-12-15T00:00:00Z"}`, 1),
		explicitFixtureJSON + "{}", strings.Repeat(" ", 24<<10) + explicitFixtureJSON,
	} {
		if _, err := readExercise(ctx, strings.NewReader(invalid)); err == nil {
			t.Fatal("ambiguous, incomplete or oversized invocation was admitted")
		}
	}
	a := []string{"run", "--root", "/tmp/sample/noust-artifact-fixture-test", "--input", "-", "--expect", strings.Repeat("a", 64)}
	for _, x := range [][]string{a, append(append([]string(nil), a...), "--admit"), append(append([]string(nil), a...), "--rehearse-selection"),
		append(append([]string(nil), a...), "--admit", "--admit", "--rehearse-selection"),
		append(append([]string(nil), a...), "--admit", "--rehearse-selection=false"),
	} {
		if _, err := arguments(x); err == nil {
			t.Fatal("run did not require two separate, exact current decisions")
		}
	}
	if _, err := arguments(append(a, "--admit", "--rehearse-selection")); err != nil {
		t.Fatal(err)
	}
}
