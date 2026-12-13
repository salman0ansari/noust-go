// SPDX-License-Identifier: AGPL-3.0-or-later

// Package releasepreview runs one authenticated HTTP check against an
// operator-approved local static release. It never exposes a serving URL.
package releasepreview

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/salman0ansari/noust-go/internal/staticserve"
)

type Method uint8

const (
	Get Method = iota + 1
	Head
)

// Data contains untrusted bytes, never rendered HTML. HEAD omits it. Only
// the receipt may be printed or included in a user-facing status report.
type Result struct {
	Current     string `json:"current"`
	SHA256      string `json:"sha256"`
	IndexSHA256 string `json:"index_sha256"`
	IndexBytes  int64  `json:"index_bytes"`
	Data        []byte `json:"-"`
}

func (Result) String() string     { return "[private release check]" }
func (r Result) GoString() string { return r.String() }

var (
	ErrRequest      = errors.New("expected unprivileged local GET or HEAD on 127.0.0.1:0")
	ErrBusy         = errors.New("a local release check is already in progress")
	ErrLoopback     = errors.New("private loopback exchange unavailable")
	ErrVerification = errors.New("could not verify the approved static selection and response")
	checking        sync.Mutex
)

const (
	loopback   = "127.0.0.1:0"
	lifetime   = 10 * time.Second
	handshake  = 2 * time.Second
	maxHeaders = 4096
	maxIndex   = 16 << 20
)

// Fetch checks the exact reviewed selection via the existing staticserve
// handler. bind must be the literal 127.0.0.1:0. No address, credential,
// request, response or live socket escapes the exchange. There is no retry.
func Fetch(parent context.Context, approved staticserve.Approval, bind netip.AddrPort, method Method) (Result, error) {
	if err := parent.Err(); err != nil {
		return Result{}, err
	}
	if bind != netip.MustParseAddrPort(loopback) || (method != Get && method != Head) ||
		os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		return Result{}, ErrRequest
	}
	// Each operation can rehash an entire tree and hold two bounded copies
	// of the index. Do not queue callers or multiply that cost concurrently.
	if !checking.TryLock() {
		return Result{}, ErrBusy
	}
	defer checking.Unlock()

	// Inherit cancellation but not user-provided HTTP tracing hooks or values.
	ctx, cancel := context.WithTimeout(context.Background(), lifetime)
	defer cancel()
	stop := context.AfterFunc(parent, cancel)
	defer stop()

	r, err := exchange(ctx, approved, method)
	if parent.Err() != nil {
		return Result{}, parent.Err()
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	return r, err
}

// Check the actual HTTP representation, not a second filesystem read.
// Bound the status line + header read before allowing any payload allocation.
func verify(src io.Reader, req *http.Request, a staticserve.Approval) (Result, error) {
	limited := &io.LimitedReader{R: src, N: maxHeaders}
	wire := bufio.NewReader(limited)
	resp, err := http.ReadResponse(wire, req)
	if err != nil {
		return Result{}, ErrVerification
	}
	defer resp.Body.Close()
	digest, err := hex.DecodeString(a.IndexSHA256)
	if err != nil || len(digest) != sha256.Size || resp.StatusCode != http.StatusOK ||
		!resp.Close || resp.ProtoMajor != 1 || resp.ProtoMinor != 1 ||
		resp.ContentLength < 1 || resp.ContentLength > maxIndex ||
		len(resp.TransferEncoding) != 0 || len(resp.Trailer) != 0 {
		return Result{}, ErrVerification
	}
	for name, want := range map[string]string{
		"Content-Type":           "application/octet-stream",
		"Content-Disposition":    `attachment; filename="index.bin"`,
		"X-Content-Type-Options": "nosniff",
		"Cache-Control":          "no-store",
		"Repr-Digest":            "sha-256=:" + base64.StdEncoding.EncodeToString(digest) + ":",
		"X-Noust-Tree-SHA256":    a.SHA256,
	} {
		if v := resp.Header.Values(name); len(v) != 1 || v[0] != want {
			return Result{}, ErrVerification
		}
	}
	for _, name := range []string{"Authorization", "Content-Encoding", "Location", "Set-Cookie", "Access-Control-Allow-Origin"} {
		if resp.Header.Values(name) != nil {
			return Result{}, ErrVerification
		}
	}

	r := Result{Current: a.Current, SHA256: a.SHA256, IndexSHA256: a.IndexSHA256, IndexBytes: resp.ContentLength}
	limited.N += 1 // detect trailing data, including a body on HEAD
	if req.Method == http.MethodGet {
		limited.N += r.IndexBytes
		data := make([]byte, r.IndexBytes)
		if _, err := io.ReadFull(resp.Body, data); err != nil {
			return Result{}, ErrVerification
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != r.IndexSHA256 {
			return Result{}, ErrVerification
		}
		r.Data = data
	}
	if _, err := wire.ReadByte(); err != io.EOF {
		return Result{}, ErrVerification
	}
	return r, nil
}
