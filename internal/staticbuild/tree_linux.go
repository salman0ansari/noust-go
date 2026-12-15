// SPDX-License-Identifier: AGPL-3.0-or-later

package staticbuild

import (
	"context"
	"crypto/sha256"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"sort"
	"strings"
)

const (
	maxEntries = 256
	maxFiles   = 128
	maxDepth   = 8
	maxBytes   = 8 << 20
	maxFile    = 2 << 20
)

type entry struct {
	name string
	dir  bool
	data []byte
}

type capture struct {
	artifact      Artifact
	fingerprint   hash.Hash
	entries       []entry
	omitBuildDocs bool
}

func take(ctx context.Context, dir *os.File, omitBuildDocs bool) (capture, error) {
	c := capture{fingerprint: sha256.New(), omitBuildDocs: omitBuildDocs}
	io.WriteString(c.fingerprint, "noust-static-v1\x00")
	if err := c.walk(ctx, dir, "", 0); err != nil {
		return capture{}, err
	}
	if c.artifact.IndexSHA256 == "" {
		return capture{}, ErrArtifact
	}
	c.artifact.TreeSHA256 = fmt.Sprintf("%x", c.fingerprint.Sum(nil))
	return c, ctx.Err()
}

func (c *capture) walk(ctx context.Context, dir *os.File, prefix string, depth int) error {
	if depth > maxDepth {
		return ErrArtifact
	}
	list, err := names(dir, maxEntries-len(c.entries))
	if err != nil {
		return ErrArtifact
	}
	sort.Strings(list)
	for _, name := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		// A repository-root output never publishes deployment metadata.
		// These exact two names alone are omitted; a verified bundle may
		// not contain them or any other hidden/configuration files.
		if c.omitBuildDocs && prefix == "" && (name == "noust.yaml" || name == ".noust.yaml") {
			continue
		}
		if len(c.entries) >= maxEntries || len(name) > 160 || strings.HasPrefix(name, ".") ||
			!pathPart.MatchString(name) {
			return ErrArtifact
		}
		rel := prefix + name
		info, err := os.Lstat(child(dir, name))
		if err != nil {
			return ErrArtifact
		}
		if info.IsDir() {
			if name == "node_modules" || name == "venv" {
				return ErrArtifact
			}
			d, err := leaf(dir, name, true, false)
			if err != nil {
				return ErrArtifact
			}
			fmt.Fprintf(c.fingerprint, "D%s\x00", rel)
			c.entries = append(c.entries, entry{name: rel, dir: true})
			err = c.walk(ctx, d, rel+"/", depth+1)
			d.Close()
			if err != nil {
				return err
			}
			continue
		}
		if c.artifact.Files >= maxFiles || !publicFile(name) {
			return ErrArtifact
		}
		b, err := readBound(dir, name, min(maxFile, maxBytes-c.artifact.Bytes), false)
		if err != nil {
			return ErrArtifact
		}
		fmt.Fprintf(c.fingerprint, "F%s\x00%d\x00", rel, len(b))
		c.fingerprint.Write(b)
		c.entries = append(c.entries, entry{name: rel, data: b})
		c.artifact.Files++
		c.artifact.Bytes += len(b)
		if rel == "index.html" {
			if len(b) == 0 {
				return ErrArtifact
			}
			c.artifact.IndexSHA256 = digest(b)
		}
	}
	return nil
}

func publicFile(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".html", ".htm", ".css", ".js", ".svg", ".png", ".webp", ".jpg", ".jpeg",
		".avif", ".gif", ".ico", ".woff", ".woff2", ".txt", ".json":
		return true
	}
	return false
}

func (c capture) materialize(ctx context.Context, target *os.File) error {
	// The exact independently checked capture is used, not a second read
	// of a mutable source pathname after accepting the plan.
	for _, e := range c.entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		d, err := descend(target, path.Dir(e.name))
		if err != nil {
			return ErrRoot
		}
		if e.dir {
			err = os.Mkdir(child(d, path.Base(e.name)), 0700)
		} else {
			err = writeNew(d, path.Base(e.name), e.data)
		}
		if err == nil {
			err = d.Sync()
		}
		d.Close()
		if err != nil {
			return ErrRoot
		}
	}
	return nil
}
