// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package backupgo

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"sort"
	"strings"
)

type output struct {
	ctx  context.Context
	dst  io.Writer
	hash hash.Hash
	n    int64
}

func (out *output) Write(p []byte) (int, error) {
	if err := out.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(p)) > MaxArchiveBytes-out.n {
		return 0, ErrLimit
	}
	n, err := out.dst.Write(p)
	if err != nil || n != len(p) {
		return 0, ErrIO
	}
	out.n += int64(n)
	return out.hash.Write(p)
}

func prepare(root string, files []File) ([]member, error) {
	if len(files) == 0 {
		return nil, ErrMember
	}
	if len(files) > MaxFiles {
		return nil, ErrLimit
	}
	t := newTree(root)
	for _, f := range files {
		if len(f.Name) > maxPath || f.Contents == nil {
			return nil, ErrMember
		}
		for i := 0; i < len(f.Name); i++ {
			if f.Name[i] != '/' {
				continue
			}
			parent := f.Name[:i]
			if m, ok := t.seen[strings.ToLower(parent)]; ok {
				if !m.dir || m.name != parent {
					return nil, ErrMember
				}
				continue
			}
			if err := t.add(member{name: parent, dir: true}); err != nil {
				return nil, err
			}
		}
		if err := t.add(member{name: f.Name, file: f}); err != nil {
			return nil, err
		}
	}
	if !t.static() {
		return nil, ErrMember
	}
	members := make([]member, 0, len(t.seen))
	for _, m := range t.seen {
		members = append(members, m)
	}
	sort.Slice(members, func(i, j int) bool { return members[i].before(members[j]) })
	return members, nil
}

func header(w *tar.Writer, name string, dir bool, size int64) error {
	h := &tar.Header{Name: name, Format: tar.FormatUSTAR, Typeflag: tar.TypeReg, Mode: 0600, Size: size}
	if dir {
		h.Name += "/"
		h.Mode = 0700
		h.Typeflag = tar.TypeDir
	}
	return w.WriteHeader(h)
}

// WriteStatic writes a portable *unsealed* gzip tar stream, NOT a signed or
// encrypted backup. No filesystem paths are accepted. The caller must discard
// partial bytes on any error; this function never closes the supplied writer.
func WriteStatic(ctx context.Context, dst io.Writer, app Identity, files []File) (Artifact, error) {
	if err := ctx.Err(); err != nil {
		return Artifact{}, err
	}
	if dst == nil {
		return Artifact{}, ErrIO
	}
	root, err := appRoot(app.Domain, app.ID)
	if err != nil {
		return Artifact{}, err
	}
	data, err := manifest(root, app)
	if err != nil {
		return Artifact{}, err
	}
	members, err := prepare(root, files)
	if err != nil {
		return Artifact{}, err
	}
	out := &output{ctx: ctx, dst: dst, hash: sha256.New()}
	gw, err := gzip.NewWriterLevel(out, 6)
	if err != nil {
		return Artifact{}, ErrIO
	}
	tw := tar.NewWriter(gw)
	if err = writeTree(ctx, tw, root, data, members); err == nil {
		err = tw.Close()
	}
	if err == nil {
		err = gw.Close()
	}
	if ctx.Err() != nil {
		return Artifact{}, ctx.Err()
	}
	if err != nil {
		if err == ErrLimit || err == ErrMember {
			return Artifact{}, err
		}
		return Artifact{}, ErrIO
	}
	return Artifact{SizeBytes: out.n, Checksum: hex.EncodeToString(out.hash.Sum(nil))}, nil
}

func writeTree(ctx context.Context, tw *tar.Writer, root string, data []byte, members []member) error {
	if err := header(tw, root, true, 0); err != nil {
		return err
	}
	buf := make([]byte, 32<<10)
	for _, m := range members {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := header(tw, root+"/"+m.name, m.dir, m.file.Size); err != nil {
			return err
		}
		if m.dir {
			continue
		}
		src := &input{ctx: ctx, reader: m.file.Contents}
		n, err := io.CopyBuffer(tw, io.LimitReader(src, m.file.Size), buf)
		if err != nil {
			return err
		}
		if n != m.file.Size {
			return ErrMember
		}
		nExtra, err := src.Read(buf[:1])
		if src.failed {
			return ErrIO
		}
		if nExtra != 0 || err != io.EOF {
			return ErrMember
		}
	}
	if err := header(tw, payload, true, 0); err != nil {
		return err
	}
	if err := header(tw, manifestName, false, int64(len(data))); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}
