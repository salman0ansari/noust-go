// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/salman0ansari/noust-go/internal/upgrade"
)

// Deliberately separate from edit/rollback: no workspace, SQLite path,
// output copy or option to install a migration. Use the same stable,
// descriptor-checked stream as import, but send it to RAM only.
func readRehearsal(ctx context.Context, source, pin string) (upgrade.Report, error) {
	empty := upgrade.Report{}
	dir := filepath.Dir(source)
	if privateDir(dir, false) != nil || !noSidecars(source) {
		return empty, errPath
	}
	fi, err := os.Lstat(source)
	if err != nil || (fi.Mode() != 0400 && fi.Mode() != 0600) || fi.Size() < 1 || fi.Size() > upgrade.MaxSnapshotBytes {
		return empty, errPath
	}
	if _, err = privateFile(source, fi.Mode()); err != nil {
		return empty, errPath
	}
	var data bytes.Buffer
	data.Grow(int(fi.Size()))
	defer func() { clear(data.Bytes()) }()
	got, err := stream(ctx, source, fi.Mode(), &data)
	if err != nil {
		return empty, err
	}
	if got != pin {
		return empty, errPin
	}
	after, err := privateFile(source, fi.Mode())
	if err != nil || !same(fi, after) || privateDir(dir, false) != nil || !noSidecars(source) {
		return empty, errPath
	}
	return upgrade.Rehearse(ctx, data.Bytes())
}

func rehearsal(ctx context.Context, source, pin string, out, stderr io.Writer) int {
	result, err := readRehearsal(ctx, source, pin)
	switch err {
	case nil:
		if ctx.Err() == nil && json.NewEncoder(out).Encode(result) == nil {
			return 0
		}
		fmt.Fprintln(stderr, "Could not finish the schema rehearsal report.")
	case errPin:
		fmt.Fprintln(stderr, "The copy does not match the supplied SHA-256.")
	case errPath, upgrade.ErrSchema, upgrade.ErrNewer, upgrade.ErrSnapshot, context.Canceled, context.DeadlineExceeded:
		fmt.Fprintln(stderr, err)
	default:
		fmt.Fprintln(stderr, "Schema rehearsal failed. The input has not been modified.")
	}
	return 1
}
