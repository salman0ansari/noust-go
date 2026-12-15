// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocalWorkflowCLI(t *testing.T) {
	f := newFixture(t)
	call := func(want int, in []byte, args ...string) []byte {
		t.Helper()
		var out, stderr bytes.Buffer
		reader := bytes.NewReader(in)
		code := runWithInput(context.Background(), append([]string{args[0], "--root", f.root}, args[1:]...), reader, &out, &stderr)
		if code != want || (code == 0) != json.Valid(out.Bytes()) || (code == 0) != (stderr.Len() == 0) ||
			(code != 0 && out.Len() != 0) || (code == 2 && reader.Len() != len(in)) {
			t.Fatalf("unexpected streams, stdin read or exit %d for %s, want %d", code, args[0], want)
		}
		for _, secret := range []string{f.root, f.source, "PRIVATE", "hello"} {
			if strings.Contains(out.String()+stderr.String(), secret) {
				t.Fatal("local workflow echoed path or content")
			}
		}
		return out.Bytes()
	}
	var empty localProof
	must(t, json.Unmarshal(call(0, nil, "inspect-local"), &empty))
	if !empty.LocalOnly || empty.Proof != (Proof{}) {
		t.Fatal("empty workspace")
	}
	review := func(current string) (localReview, []byte) {
		t.Helper()
		raw := call(0, nil, "review-local", "--source", f.source, "--commit", "123abcd")
		var r localReview
		must(t, json.Unmarshal(raw, &r))
		if !r.LocalOnly || r.ExpectedCurrent != current || !digestRE.MatchString(r.Seal) || r.SHA256 != f.plan(t).SHA256 ||
			!digestRE.MatchString(r.IndexSHA256) || len(raw) > reviewLimit {
			t.Fatal("review pins missing")
		}
		return r, raw
	}
	publish := func(want int, r localReview, raw []byte) localProof {
		t.Helper()
		out := call(want, raw, "publish-local", "--source", f.source, "--commit", "123abcd", "--review", "-", "--sha256", r.SHA256)
		var p localProof
		if want == 0 {
			must(t, json.Unmarshal(out, &p))
			if !p.LocalOnly || !p.Changed || p.Previous != r.ExpectedCurrent || p.SHA256 != r.SHA256 ||
				p.IndexSHA256 != r.IndexSHA256 || !validID(p.Current) || !strings.Contains(p.Current, "-123abcd") ||
				p.IndexBytes <= 0 || p.Bytes <= p.IndexBytes || bytes.Contains(out, []byte("seal")) {
				t.Fatal("missing or excessive proof")
			}
			f.active(t, p.Current)
		}
		return p
	}
	first, raw := review("")
	f.active(t, "")
	for _, bad := range [][]byte{
		nil, []byte("PRIVATE"), append(bytes.Clone(raw), raw...),
		bytes.Replace(raw, []byte("{"), []byte(`{"local_only":true,`), 1),
		bytes.Replace(raw, []byte("{"), []byte(`{"PRIVATE":1,`), 1),
		bytes.Replace(raw, []byte("true"), []byte("false"), 1),
		bytes.Replace(raw, []byte("index_sha256"), []byte("INDEX_SHA256"), 1),
		append(bytes.Clone(raw), bytes.Repeat([]byte{' '}, reviewLimit)...),
		bytes.Replace(raw, []byte(first.Seal), bytes.Repeat([]byte{'0'}, 64), 1),
	} {
		publish(1, first, bad)
	}
	for _, args := range [][]string{
		{"review-local"}, {"review-local", "--source", f.source, "--review", "-"},
		{"publish-local", "--source", f.source, "--sha256", first.SHA256},
		{"publish-local", "--review", "-", "--sha256", first.SHA256},
		{"publish-local", "--source", f.source, "--review", "-"},
		{"publish-local", "--source", f.source, "--review", "PRIVATE", "--sha256", first.SHA256},
		{"publish-local", "--source", f.source, "--review", "-", "--review", "-", "--sha256", first.SHA256},
		{"inspect-local", "--id", "PRIVATE"}, {"rollback-local"}, {"rollback-local", "--expect", "20260102-030405-nogit"},
		{"rollback-local", "--id", "20260102-030405-nogit"},
		{"rollback-local", "--expect", "20260102-030405-nogit", "--id", "20260102-030405-nogit"},
	} {
		call(2, raw, args...)
	}
	call(1, raw, "publish-local", "--source", f.source, "--review", "-", "--sha256", first.SHA256) // omitted commit
	wrong := first
	wrong.SHA256 = strings.Repeat("0", 64)
	publish(1, wrong, raw)
	f.page(t, "PRIVATE")
	publish(1, first, raw)
	if len(f.status(t).Releases) != 0 {
		t.Fatal("bad review created a stage")
	}
	f.page(t, "hello")
	one := publish(0, first, raw)
	publish(1, first, raw)
	f.page(t, "PRIVATE")
	second, raw := review(one.Current)
	two := publish(0, second, bytes.TrimSuffix(raw, []byte("\n")))
	var checked localProof
	must(t, json.Unmarshal(call(0, nil, "inspect-local"), &checked))
	if !checked.LocalOnly || checked.Changed || checked.Current != two.Current || checked.SHA256 != two.SHA256 {
		t.Fatal("inspect drift")
	}
	call(1, nil, "rollback-local", "--expect", one.Current, "--id", two.Current)
	f.active(t, two.Current)
	var restored localProof
	must(t, json.Unmarshal(call(0, nil, "rollback-local", "--expect", two.Current, "--id", one.Current), &restored))
	if !restored.LocalOnly || !restored.Changed || restored.Previous != two.Current || restored.Current != one.Current ||
		restored.IndexSHA256 != one.IndexSHA256 || restored.SHA256 != one.SHA256 {
		t.Fatal("wrong rollback proof")
	}
	call(1, nil, "rollback-local", "--expect", one.Current, "--id", two.Current) // cannot roll forward
	publish(1, second, raw)                                                      // current back to original, but other staged receipts exist
	f.active(t, one.Current)
	must(t, os.WriteFile(filepath.Join(f.root, "releases", one.Current, "index.html"), []byte("other"), 0600))
	call(1, nil, "inspect-local")
}

func TestLocalReviewCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	result := make(chan error, 1)
	go func() { _, err := readReview(ctx, r, ""); result <- err }()
	_, err := w.Write([]byte("{"))
	must(t, err)
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("expected canceled input")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked reading a canceled local review")
	}
	if _, err := readReview(ctx, strings.NewReader(""), ""); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored canceled context")
	}
}
