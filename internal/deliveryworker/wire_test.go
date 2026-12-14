// SPDX-License-Identifier: AGPL-3.0-or-later

package deliveryworker

import (
	"strings"
	"testing"
)

func TestDeliveryWireCanonicalAndClosed(t *testing.T) {
	d := strings.Repeat("a", 64)
	valid := []string{
		"{\"seq\":1,\"op\":\"status\"}\n",
		"{\"seq\":2,\"op\":\"submit\",\"job\":\"abcd1234\"}\n",
		"{\"seq\":3,\"op\":\"approve\",\"job\":\"abcd1234\",\"stage\":\"20261214-130000-nogit\",\"expect\":\"\",\"sha256\":\"" + d + "\",\"index_sha256\":\"" + d + "\"}\n",
		"{\"seq\":4,\"op\":\"get\",\"job\":\"abcd1234\"}\n",
		"{\"seq\":5,\"op\":\"quit\"}\n",
	}
	for _, s := range valid {
		if _, ok := parseCommand([]byte(s)); !ok {
			t.Fatal("valid closed frame refused", s)
		}
	}
	for _, s := range []string{
		"{\"seq\":1, \"op\":\"status\"}\n",
		"{\"op\":\"status\",\"seq\":1}\n",
		"{\"seq\":1,\"seq\":1,\"op\":\"status\"}\n",
		"{\"seq\":0,\"op\":\"status\"}\n",
		"{\"seq\":1,\"op\":\"status\",\"command\":\"none\"}\n",
		"{\"seq\":1,\"op\":\"read\"}\n",
		"{\"seq\":1,\"op\":\"quit\",\"job\":\"abcd1234\"}\n",
		"{\"seq\":1,\"op\":\"submit\",\"job\":\"../x\"}\n",
		"{\"seq\":1,\"op\":\"get\",\"job\":\"ABCD1234\"}\n",
		"{\"seq\":1,\"op\":\"get\",\"job\":\"abcd1234\"}",
		strings.Replace(valid[2], ",\"expect\":\"\"", "", 1),
		strings.Replace(valid[2], ",\"expect\":\"\"", ",\"expect\":null", 1),
		strings.Repeat("x", frameBytes+1),
	} {
		if _, ok := parseCommand([]byte(s)); ok {
			t.Fatal("unexpected command admitted", s)
		}
	}
}

func TestDeliveryArgvBoundaries(t *testing.T) {
	base := []string{"--lab", "/tmp/noust-delivery-Abcd12", "--domain", "worker.example.test", "--project-id", "1", "--environment-id", "2"}
	input := append(append([]string{"work-local"}, base...), "--expect", "-", "--sha256", strings.Repeat("a", 64), "--index-sha256", strings.Repeat("b", 64))
	c, ok := parseArgs(input)
	if !ok || c.expect != "" || c.project != 1 || c.environment != 2 {
		t.Fatal("unexpected boot arguments")
	}
	for _, a := range [][]string{append([]string{"init-local"}, base...), append([]string{"recover-local"}, base...)} {
		if _, ok := parseArgs(a); !ok {
			t.Fatal("valid readonly/init argv refused")
		}
	}
	for _, a := range [][]string{
		append([]string{"recover-local"}, input[1:]...),
		append(append([]string(nil), input...), "--domain", "other.test"),
		append([]string{"work-local"}, base...),
	} {
		if _, ok := parseArgs(a); ok {
			t.Fatal("out-of-mode argv admitted")
		}
	}
}
