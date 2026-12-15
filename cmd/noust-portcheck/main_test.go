// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const header = "path\tmethod\tgo_mode\tlimitations\n"
const upstreamFixture = `{"paths":{"/api/apps":{"get":{},"post":{},"parameters":[]},"/health":{"get":{}}}}`

func TestRunSnapshotDoesNotPassFullGate(t *testing.T) {
	dir := t.TempDir()
	paths := []string{
		filepath.Join(dir, "upstream.json"),
		filepath.Join(dir, "go.json"),
		filepath.Join(dir, "ledger.tsv"),
	}
	inputs := []string{
		upstreamFixture,
		`{"paths":{"/api/apps":{"get":{"x-noust-go-mode":"snapshot-opt-in"}}}}`,
		header + "/api/apps\tGET\tsnapshot-opt-in\tCaptured app data\n" +
			"/api/apps\tPOST\tunsupported\tNo changes\n/health\tGET\tunsupported\tNot started\n",
	}
	for i, name := range paths {
		if err := os.WriteFile(name, []byte(inputs[i]), 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"--upstream", paths[0], "--go-schema", paths[1], "--ledger", paths[2]}
	var out, errout bytes.Buffer
	if code := run(args, &out, &errout); code != 0 || errout.Len() > 0 {
		t.Fatalf("code %d: %s", code, &errout)
	}
	for _, want := range []string{`"exposed_operations": 1`, `"declared_full_parity": 0`, `"unsupported_operations": 2`, `"snapshot-opt-in": 1`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s in %s", want, &out)
		}
	}
	out.Reset()
	if code := run(append(args, "--require-full"), &out, &errout); code != 1 ||
		!strings.Contains(errout.String(), "3 of 3 operations") || out.Len() == 0 {
		t.Fatalf("full parity guard: code %d, out %s, error %s", code, &out, &errout)
	}
}

func TestRejectsMismatchesAndCountsProperParity(t *testing.T) {
	a := operationKey{"GET", "/api/apps"}
	b := operationKey{"POST", "/api/apps"}
	c := operationKey{"GET", "/health"}
	d := operationKey{"GET", "/missing"}
	upstream := map[operationKey]operation{a: {}, b: {}, c: {}}
	exposed := map[operationKey]operation{a: {"snapshot"}, b: {"parity"}, d: {"snapshot"}}
	ledger := map[operationKey]ledgerRow{
		a: {"viewer", "Wrong mode"}, b: {"unsupported", "Not implemented"}, d: {"snapshot", "No upstream"},
	}
	_, err := reconcile(upstream, exposed, ledger)
	if err == nil {
		t.Fatal("accepted inconsistent contracts")
	}
	for _, want := range []string{"modes differ", "unsupported operation exposed", "missing ledger operation", "Go schema has no upstream", "ledger has no upstream"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	delete(exposed, d)
	delete(ledger, d)
	exposed[a] = operation{"parity"}
	exposed[c] = operation{"parity"}
	for k := range exposed {
		ledger[k] = ledgerRow{"parity", "Evidence checked separately"}
	}
	got, err := reconcile(upstream, exposed, ledger)
	if err != nil || got.Full != 3 || got.Partial != 0 || got.Unsupported != 0 || got.Upstream != 3 {
		t.Fatalf("unexpected report: %+v, %v", got, err)
	}
}

func TestRejectsAliasesMalformedContractsAndDuplicateLedgerRows(t *testing.T) {
	for _, data := range []string{
		`{"paths":{"/api/v1/apps":{"get":{}}}}`,
		`{"paths":{"/api/apps":{"GET":{}}}}`,
		`{"paths":{"/api/apps":{"get":null}}}`,
		`{"paths":{"/api/apps":{"get":{}}}} {}`,
		`{"paths":{"/api/apps":{"parameters":[]}}}`,
	} {
		if _, err := parseAPI(strings.NewReader(data)); err == nil {
			t.Errorf("accepted malformed OpenAPI %s", data)
		}
	}
	for _, body := range []string{
		"/api/apps\tGET\tunknown\tNote\n",
		"/api/apps\tget\tsnapshot\tNote\n",
		"/api/apps\tGET\tsnapshot\t\n",
		strings.Repeat("/api/apps\tGET\tsnapshot\tNote\n", 2),
	} {
		if _, err := parseLedger(strings.NewReader(header + body)); err == nil {
			t.Errorf("accepted malformed ledger %s", body)
		}
	}
}
