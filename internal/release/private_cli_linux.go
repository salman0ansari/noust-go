// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
)

// Review input is the exact, bounded JSON produced by review-local. Keep
// destination and source paths out of it, and never infer them from stdin.
type localReview struct {
	LocalOnly bool `json:"local_only"`
	Pin
}

type localProof struct {
	LocalOnly bool `json:"local_only"`
	Proof
}

const reviewLimit = 1024

var errReview = errors.New("expected unchanged review-local JSON on stdin and its exact tree digest")

func readReview(ctx context.Context, in io.Reader, digest string) (Pin, error) {
	if err := ctx.Err(); err != nil {
		return Pin{}, err
	}
	// Like manifest input, stdin can be a pipe that is never closed. This is
	// a one-shot CLI: exit on interruption without starting any transaction.
	type answer struct {
		pin Pin
		err error
	}
	done := make(chan answer, 1)
	go func() {
		raw, err := io.ReadAll(io.LimitReader(in, reviewLimit+1))
		defer clear(raw)
		if err != nil || len(raw) > reviewLimit {
			done <- answer{err: errReview}
			return
		}
		raw = bytes.TrimSuffix(raw, []byte("\n"))
		var r localReview
		if json.Unmarshal(raw, &r) != nil || !r.LocalOnly || r.SHA256 != digest {
			done <- answer{err: errReview}
			return
		}
		// Fail closed on extra, duplicate, aliased or missing fields. These
		// are all otherwise accepted when unmarshalling into a Go struct.
		canonical, err := json.Marshal(r)
		if err != nil || !bytes.Equal(canonical, raw) {
			done <- answer{err: errReview}
			return
		}
		done <- answer{pin: r.Pin}
	}()
	select {
	case <-ctx.Done():
		return Pin{}, ctx.Err()
	case a := <-done:
		return a.pin, a.err
	}
}

func executeLocal(ctx context.Context, q request, in io.Reader) (any, error) {
	w := PrivateWorkspace{Root: q.root}
	src := Source{Dir: q.source, Commit: q.commit}
	var proof Proof
	var err error
	switch q.op {
	case "recover-local":
		report, err := w.Recover(ctx)
		return struct {
			LocalOnly bool `json:"local_only"`
			Recovery
		}{true, report}, err
	case "review-local":
		pin, err := w.Plan(ctx, src)
		return localReview{true, pin}, err
	case "publish-local":
		pin, err := readReview(ctx, in, q.digest)
		if err != nil {
			return nil, err
		}
		published, err := w.Publish(ctx, src, pin)
		return localProof{true, published}, err
	case "inspect-local":
		proof, err = w.Inspect(ctx)
	case "rollback-local":
		proof, err = w.Rollback(ctx, q.expect, q.id)
	default:
		return nil, ErrWorkspace
	}
	return localProof{true, proof}, err
}
