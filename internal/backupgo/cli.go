// SPDX-License-Identifier: AGPL-3.0-or-later

package backupgo

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const Usage = `  noust-go backup inspect-local - --domain APP.test --id ID --size BYTES --sha256 DIGEST
  noust-go backup stage-local - --domain APP.test --id ID --size BYTES --sha256 DIGEST --empty --output DEST
`

const help = Usage + `
Read exactly one unsigned, unsealed static 2.0.0 test archive on stdin.
Supply its expected domain, backup ID, compressed byte count and lowercase
SHA-256 from a trusted source. Matching a digest is not authentication.
inspect-local reports counts; no files are written. stage-local writes a new
site only under /tmp/.../noust-restore-<nonce>/site in a fresh, empty, owned
0700 parent. Nothing is activated, served or executed. Linux amd64/arm64
staging only. Use synthetic .test inputs, never a production backup.

For recorded domain history, see 'noust-go backup drills --help'.
That separate command never opens an archive or runs a drill.
`

type cliRequest struct {
	op       string
	expected Expectation
	output   string
}

func parseCLI(args []string) (cliRequest, bool) {
	var r cliRequest
	if len(args) < 2 || (args[0] != "inspect-local" && args[0] != "stage-local") || args[1] != "-" {
		return r, false
	}
	r.op = args[0]
	stage := r.op == "stage-local"
	opts := map[string]string{}
	for i := 2; i < len(args); i++ {
		k := args[i]
		if _, duplicate := opts[k]; duplicate {
			return r, false
		}
		switch k {
		case "--empty":
			if !stage {
				return r, false
			}
			opts[k] = "yes"
			continue
		case "--output":
			if !stage {
				return r, false
			}
		case "--domain", "--id", "--size", "--sha256":
		default:
			return r, false
		}
		i++
		if i >= len(args) || args[i] == "" || strings.HasPrefix(args[i], "--") {
			return r, false
		}
		opts[k] = args[i]
	}
	if stage {
		r.output = opts["--output"]
		if opts["--empty"] == "" || !filepath.IsAbs(r.output) || filepath.Clean(r.output) != r.output || filepath.Base(r.output) != "site" {
			return r, false
		}
	}
	domain, id := opts["--domain"], opts["--id"]
	if _, err := appRoot(domain, id); err != nil || !strings.HasSuffix(domain, ".test") {
		return r, false
	}
	size, err := strconv.ParseInt(opts["--size"], 10, 64)
	if err != nil || size < 1 || size > MaxArchiveBytes || strconv.FormatInt(size, 10) != opts["--size"] {
		return r, false
	}
	sum := opts["--sha256"]
	if len(sum) != 64 || strings.ToLower(sum) != sum {
		return r, false
	}
	if _, err := hex.DecodeString(sum); err != nil {
		return r, false
	}
	r.expected = Expectation{Domain: domain, ID: id, Artifact: Artifact{SizeBytes: size, Checksum: sum}, Target: EmptyTarget}
	return r, true
}

// Pump only stdin, not the operation, on a disposable one-shot goroutine.
// The first Read starts the pump after argument and target checks. Context
// cancellation unblocks the verifier even if the producer has stopped. No
// background goroutine can commit a stage after this CLI returns.
type archiveInput struct {
	ctx  context.Context
	src  io.Reader
	max  int64
	pipe *io.PipeReader
	stop func() bool
}

func (a *archiveInput) Read(buf []byte) (int, error) {
	if err := a.ctx.Err(); err != nil {
		return 0, err
	}
	if a.pipe == nil {
		reader, writer := io.Pipe()
		a.pipe = reader
		a.stop = context.AfterFunc(a.ctx, func() { _ = reader.CloseWithError(a.ctx.Err()) })
		limited := io.LimitReader(a.src, a.max+1)
		go func() {
			_, err := io.Copy(writer, limited)
			_ = writer.CloseWithError(err)
		}()
	}
	return a.pipe.Read(buf)
}

func (a *archiveInput) close() {
	if a.stop != nil {
		a.stop()
		_ = a.pipe.Close()
	}
}

type archiveReport struct {
	Operation string `json:"operation"`
	LocalOnly bool   `json:"local_only"`
	Activated bool   `json:"activated"`
	Plan
	ReleaseSHA256 string `json:"release_sha256,omitempty"`
	IndexBytes    int64  `json:"index_bytes,omitempty"`
}

// Run is exclusively for the unprivileged local CLI. No catalogue, path,
// command or target is taken from the archive. Failures omit input values.
func Run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(out, help)
		return 0
	}
	req, ok := parseCLI(args)
	if !ok {
		fmt.Fprintln(stderr, "Invalid local backup arguments. See 'noust-go backup --help'.")
		return 2
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() == 0 || os.Getgid() != os.Getegid() {
		fmt.Fprintln(stderr, "Local backup checks require an ordinary unprivileged account.")
		return 1
	}
	if in == nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Local backup input unavailable.")
		return 1
	}
	source := &archiveInput{ctx: ctx, src: in, max: req.expected.Artifact.SizeBytes}
	defer source.close()
	report := archiveReport{LocalOnly: true, Operation: req.op}
	var err error
	if req.op == "inspect-local" {
		report.Plan, err = PreflightStatic(ctx, source, req.expected)
	} else {
		var staged StageReceipt
		staged, err = StageStatic(ctx, source, req.expected, req.output)
		report.Plan, report.ReleaseSHA256, report.IndexBytes = staged.Plan, staged.ReleaseSHA256, staged.IndexBytes
	}
	if err != nil {
		// A committed rename with uncertain crash durability is not a clean
		// refusal. Never suggest retrying a write without inspecting first.
		switch {
		case errors.Is(err, ErrLimit):
			fmt.Fprintln(stderr, "Archive exceeds the local size or member limits.")
		case errors.Is(err, ErrIntegrity):
			fmt.Fprintln(stderr, "Archive does not match its expected byte count and SHA-256.")
		case errors.Is(err, ErrStageSync):
			fmt.Fprintln(stderr, "Stage created, but parent sync failed. Inspect the directory; do not retry in place.")
		case errors.Is(err, ErrStageCleanup):
			fmt.Fprintln(stderr, "Unpublished stage may remain. Inspect the private directory; do not retry in place.")
		case errors.Is(err, ErrStageConflict), errors.Is(err, ErrStageUnsupported):
			fmt.Fprintln(stderr, "Staging needs a new, empty, private Linux fixture with atomic no-replace support.")
		default:
			fmt.Fprintln(stderr, "Local backup check failed. Verify the independent pins and supported static archive profile.")
		}
		return 1
	}
	if err := json.NewEncoder(out).Encode(report); err != nil {
		if req.op == "stage-local" {
			fmt.Fprintln(stderr, "Stage created but report unavailable. Inspect the directory; do not retry in place.")
		} else {
			fmt.Fprintln(stderr, "Could not write the backup inspection report.")
		}
		return 1
	}
	return 0
}
