// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCLI(t *testing.T) {
	var out, stderr bytes.Buffer
	if run([]string{"--help"}, &out, &stderr) != 0 || !strings.Contains(out.String(), "rollback") {
		t.Fatal("usage")
	}
	for _, args := range [][]string{
		{"upgrade", "--prefix", "/unused", "--binary", "/unused", "--sha256", "x"},
		{"verify", "--prefix", "/unused", "--sha256", "x", "--binary", "/unused"},
		{"rollback", "--expect", "x", "--sha256", "x", "--prefix", "/unused", "extra"},
		{"install", "--binary", "x", "--sha256", "x", "--prefix", "x"},
		{"uninstall"},
	} {
		out.Reset()
		stderr.Reset()
		if run(args, &out, &stderr) == 0 || out.Len() != 0 || stderr.Len() == 0 {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestStrictFlags(t *testing.T) {
	for _, args := range [][]string{
		{"verify", "--prefix", "x", "--prefix", "y", "--sha256", "p"},
		{"verify", "--prefix", "x", "--sha256", "p", "--sha256", "q"},
		{"verify", "--prefix=", "--sha256", "p"},
		{"verify", "--prefix", "x", "--sha256", ""},
	} {
		var out, stderr bytes.Buffer
		if run(args, &out, &stderr) != 2 || out.Len() != 0 || stderr.Len() == 0 {
			t.Errorf("did not reject at parse: %v", args)
		}
	}
}
