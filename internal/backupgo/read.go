// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package backupgo

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// PreflightStatic only considers an explicitly empty target. It consumes a
// single bounded gzip stream, without opening a destination. A zero Plan is
// returned on every failure, including a bad trailer, digest or trailing data.
func PreflightStatic(ctx context.Context, src io.Reader, want Expectation) (Plan, error) {
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	if want.Target != EmptyTarget {
		return Plan{}, ErrTarget
	}
	root, err := appRoot(want.Domain, want.ID)
	if err != nil {
		return Plan{}, err
	}
	pin := want.Artifact
	if pin.SizeBytes < 1 || pin.SizeBytes > MaxArchiveBytes {
		return Plan{}, ErrLimit
	}
	if len(pin.Checksum) != sha256.Size*2 || strings.ToLower(pin.Checksum) != pin.Checksum {
		return Plan{}, ErrIntegrity
	}
	digest, err := hex.DecodeString(pin.Checksum)
	if err != nil {
		return Plan{}, ErrIntegrity
	}
	if src == nil {
		return Plan{}, ErrIO
	}

	// gzip's single-stream mode can leave unread bytes in a buffered reader.
	// Keep that reader so a second member, even an empty one, is not ignored.
	in := &input{ctx: ctx, reader: src}
	limited := &io.LimitedReader{R: in, N: pin.SizeBytes + 1}
	hash := sha256.New()
	wire := bufio.NewReader(io.TeeReader(limited, hash))
	gz, err := gzip.NewReader(wire)
	if err != nil {
		if ctx.Err() != nil {
			return Plan{}, ctx.Err()
		}
		if in.failed {
			return Plan{}, ErrIO
		}
		return Plan{}, ErrFormat
	}
	defer gz.Close()
	gz.Multistream(false)
	plan, err := inspectBody(gz, root, want, maxTarBytes)
	if ctx.Err() != nil {
		return Plan{}, ctx.Err()
	}
	if in.failed {
		return Plan{}, ErrIO
	}
	if err != nil {
		return Plan{}, err
	}
	_, err = wire.ReadByte()
	if ctx.Err() != nil {
		return Plan{}, ctx.Err()
	}
	if in.failed {
		return Plan{}, ErrIO
	}
	if err != io.EOF || limited.N != 1 || !bytes.Equal(hash.Sum(nil), digest) {
		return Plan{}, ErrIntegrity
	}
	return plan, nil
}

func inspectBody(src io.Reader, root string, want Expectation, limit int64) (Plan, error) {
	body := &io.LimitedReader{R: src, N: limit + 1}
	plan, err := scan(body, root, want, limit)
	if body.N == 0 {
		return Plan{}, ErrLimit
	}
	return plan, err
}

const block = 512

var zero [block]byte
var pythonMTime = regexp.MustCompile(`^[0-9]{1,11}(\.[0-9]{1,9})?$`)

// archive/tar.Reader accepts a missing end marker and skips extension headers
// internally. Frame one member at a time so omitted trailers and hidden
// extensions cannot silently pass. The standard reader still decodes and
// checksums the headers, and only sees a maximum of three blocks at once.
func readHeader(r io.Reader) (*tar.Header, error) {
	var frame [3 * block]byte
	raw := frame[:block]
	if _, err := io.ReadFull(r, raw); err != nil {
		return nil, ErrFormat
	}
	if bytes.Equal(raw, zero[:]) {
		if _, err := io.ReadFull(r, raw); err != nil || !bytes.Equal(raw, zero[:]) {
			return nil, ErrFormat
		}
		return nil, io.EOF
	}
	n := block
	mtime := ""
	if raw[156] == tar.TypeXHeader {
		// Python tarfile emits one PAX mtime record for fractional mtimes.
		// No name overrides, global keys, sparse data or chained extensions.
		if string(bytes.TrimRight(raw[:100], "\x00")) != "././@PaxHeader" || string(raw[257:265]) != "ustar\x0000" || !bytes.Equal(raw[345:500], zero[:155]) {
			return nil, ErrFormat
		}
		if _, err := io.ReadFull(r, frame[block:]); err != nil {
			return nil, ErrFormat
		}
		pax := bytes.TrimRight(frame[block:2*block], "\x00")
		length, value, ok := strings.Cut(string(pax), " mtime=")
		mtime = strings.TrimSuffix(value, "\n")
		if !ok || length != strconv.Itoa(len(pax)) || !strings.HasSuffix(value, "\n") || !pythonMTime.MatchString(mtime) {
			return nil, ErrFormat
		}
		n = 3 * block
		raw = frame[2*block:]
	}
	if raw[156] != tar.TypeReg && raw[156] != tar.TypeDir {
		return nil, ErrMember
	}
	if string(raw[257:265]) != "ustar\x0000" || !bytes.Equal(raw[345:500], zero[:155]) || !bytes.Equal(raw[157:257], zero[:100]) {
		return nil, ErrFormat
	}
	h, err := tar.NewReader(bytes.NewReader(frame[:n])).Next()
	if err != nil || h.Name != string(bytes.TrimRight(raw[:100], "\x00")) || h.PAXRecords["mtime"] != mtime {
		return nil, ErrFormat
	}
	if h.Size < 0 || h.Mode < 0 || h.Mode > 0777 || h.Mode&0022 != 0 {
		return nil, ErrMember
	}
	if h.Typeflag == tar.TypeDir {
		if !strings.HasSuffix(h.Name, "/") || h.Size != 0 {
			return nil, ErrMember
		}
		h.Name = strings.TrimSuffix(h.Name, "/")
	} else if h.Mode&0111 != 0 {
		return nil, ErrMember
	}
	return h, nil
}

func padding(r io.Reader, size int64) error {
	var buf [block]byte
	pad := (-size) & (block - 1)
	if _, err := io.ReadFull(r, buf[:pad]); err != nil || buf != zero {
		return ErrFormat
	}
	return nil
}

// Python pads to tarfile.RECORDSIZE (20 blocks); Go ends immediately after
// the two zero blocks. Require exact EOF and let gzip verify CRC and ISIZE.
func finish(r *io.LimitedReader, limit int64) error {
	const record = 20 * block
	consumed := limit + 1 - r.N
	allowed := (record - consumed%record) % record
	// io.ReadFull would conflate a short, clean final record with gzip's
	// own io.ErrUnexpectedEOF for a truncated CRC or length trailer.
	buf, err := io.ReadAll(io.LimitReader(r, allowed+1))
	if err != nil || (len(buf) != 0 && int64(len(buf)) != allowed) || len(bytes.Trim(buf, "\x00")) != 0 {
		return ErrFormat
	}
	return nil
}

func scan(r *io.LimitedReader, root string, want Expectation, limit int64) (Plan, error) {
	t := newTree(root)
	first, err := readHeader(r)
	if err != nil || first.Name != root || first.Typeflag != tar.TypeDir {
		return Plan{}, ErrFormat
	}
	var previous member
	for {
		h, err := readHeader(r)
		if err != nil {
			if err == io.EOF {
				return Plan{}, ErrManifest
			}
			return Plan{}, err
		}
		if h.Name == payload && h.Typeflag == tar.TypeDir {
			break
		}
		name, ok := strings.CutPrefix(h.Name, root+"/")
		if !ok {
			return Plan{}, ErrMember
		}
		m := member{name: name, dir: h.Typeflag == tar.TypeDir, file: File{Size: h.Size}}
		if err = t.add(m); err != nil {
			return Plan{}, err
		}
		if previous.name != "" && !previous.before(m) {
			return Plan{}, ErrMember
		}
		previous = m
		n, err := io.CopyN(io.Discard, r, h.Size)
		if err != nil || n != h.Size || padding(r, h.Size) != nil {
			return Plan{}, ErrFormat
		}
	}
	if !t.static() {
		return Plan{}, ErrMember
	}
	h, err := readHeader(r)
	if err != nil || h.Name != manifestName || h.Typeflag != tar.TypeReg || h.Size < 1 || h.Size > maxManifest {
		return Plan{}, ErrManifest
	}
	raw := make([]byte, h.Size)
	if _, err = io.ReadFull(r, raw); err != nil || padding(r, h.Size) != nil {
		return Plan{}, ErrFormat
	}
	if err = matchManifest(raw, root, want); err != nil {
		return Plan{}, err
	}
	if _, err = readHeader(r); err != io.EOF {
		return Plan{}, ErrFormat
	}
	if err = finish(r, limit); err != nil {
		return Plan{}, err
	}
	t.plan.Version = Version
	t.plan.Integrity = "unsigned-unsealed-sha256"
	return t.plan, nil
}
