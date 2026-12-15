// SPDX-License-Identifier: AGPL-3.0-or-later

package staticbuild

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

const provenance = "provenance.json"

var artifactRoot = regexp.MustCompile(`^noust-static-artifact-[a-z0-9][a-z0-9-]{0,39}$`)

// Inspect resolves the applicable configuration and fingerprints a local
// no-build sample, if eligible. It does not write to the tree.
func Inspect(ctx context.Context, source string, operator []byte) (Plan, error) {
	p, _, err := inspect(ctx, source, operator)
	return p, err
}

func inspect(ctx context.Context, source string, operator []byte) (Plan, capture, error) {
	if ctx == nil {
		return Plan{}, capture{}, ErrRoot
	}
	if err := ctx.Err(); err != nil {
		return Plan{}, capture{}, err
	}
	root, err := checkSource(source)
	if err != nil {
		return Plan{}, capture{}, err
	}
	defer root.Close()
	cfg, doc, raw, err := buildInputs(root, operator)
	if err != nil {
		return Plan{}, capture{}, err
	}
	return inspectProject(ctx, root, cfg, doc, raw)
}

func buildInputs(root *os.File, operator []byte) (Config, string, []byte, error) {
	doc, raw, err := effectiveDocument(root, operator)
	if err != nil {
		return Config{}, "", nil, err
	}
	var cfg Config
	if operator != nil {
		cfg, err = Resolve(nil, raw)
	} else {
		cfg, err = Resolve(raw, nil)
	}
	if err == nil {
		err = cfg.ValidateStatic()
	}
	return cfg, doc, raw, err
}

func inspectProject(ctx context.Context, root *os.File, cfg Config, doc string, raw []byte) (Plan, capture, error) {
	proj, err := dirWithin(root, cfg.Base)
	if err != nil {
		return Plan{}, capture{}, invalid("build.base_directory")
	}
	defer proj.Close()
	return inspectAt(ctx, proj, cfg, doc, raw)
}

// inspectAt uses the already-held project when dependency evidence and the
// output need to be observed without reopening a relative base by name.
func inspectAt(ctx context.Context, proj *os.File, cfg Config, doc string, raw []byte) (Plan, capture, error) {
	normal, _ := json.Marshal(cfg)
	p := Plan{
		Schema: Version, Source: cfg.Source, BuildSHA256: digest(normal), Document: doc,
		Base: path.Join(cfg.Base, "."), Publish: cfg.Publish, Runtime: cfg.Runtime, Cache: cfg.Cache,
		Timeout: cfg.Timeout, Declared: cfg.Declared(), Required: cfg.external(),
	}
	if doc != "" {
		p.DocumentSHA256 = digest(raw)
	}
	if len(p.Required) != 0 {
		p.Status = External
		if cfg.Publish != "" {
			f, err := dirWithin(proj, cfg.Publish)
			if err != nil && err != os.ErrNotExist {
				return Plan{}, capture{}, invalid("build.publish_directory")
			}
			if f != nil {
				f.Close()
			}
			p.Output = path.Join(cfg.Base, cfg.Publish)
		}
		p.ReviewSHA256 = planDigest(p)
		if err := ctx.Err(); err != nil {
			return Plan{}, capture{}, err
		}
		return p, capture{}, nil
	}
	dir, rel, err := choose(proj, cfg.Publish)
	if err != nil {
		return Plan{}, capture{}, err
	}
	defer dir.Close()
	selected := path.Join(cfg.Base, rel)
	sample, err := take(ctx, dir, selected == ".")
	if err != nil {
		return Plan{}, capture{}, err
	}
	p.Status, p.Output, p.Artifact = Ready, selected, &sample.artifact
	p.ReviewSHA256 = planDigest(p)
	return p, sample, nil
}

func effectiveDocument(root *os.File, operator []byte) (string, []byte, error) {
	if operator != nil {
		return "operator", operator, nil
	}
	doc := ""
	for _, name := range []string{"noust.yaml", ".noust.yaml"} {
		if _, err := os.Lstat(child(root, name)); err == nil {
			if doc != "" {
				return "", nil, invalid("noust.yaml")
			}
			doc = name
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", nil, invalid("noust.yaml")
		}
	}
	if doc == "" {
		return "", nil, nil
	}
	raw, err := readBound(root, doc, MaxDocument, false)
	if err != nil {
		return "", nil, invalid("noust.yaml")
	}
	return doc, raw, nil
}

func dirWithin(root *os.File, rel string) (*os.File, error) {
	if rel != "" {
		for _, p := range strings.Split(rel, "/") {
			if strings.HasPrefix(p, ".") || p == "node_modules" || p == "venv" {
				return nil, ErrRoot
			}
		}
	}
	return descend(root, rel)
}

func choose(proj *os.File, override string) (*os.File, string, error) {
	if override != "" {
		d, err := dirWithin(proj, override)
		if err != nil {
			return nil, "", invalid("build.publish_directory")
		}
		// A missing/unusable index refuses this exact directory. Never
		// detect another root after an explicit publish choice.
		return d, override, nil
	}
	for _, name := range []string{"public", "dist", "build", "www", "html", "."} {
		d, err := descend(proj, name)
		if err == os.ErrNotExist {
			continue
		}
		if err != nil {
			return nil, "", ErrArtifact
		}
		_, err = os.Lstat(child(d, "index.html"))
		if err == nil {
			return d, name, nil
		}
		d.Close()
		if !errors.Is(err, os.ErrNotExist) {
			return nil, "", ErrArtifact
		}
	}
	return nil, "", ErrArtifact
}

func outputPath(root string) bool {
	if !absolute(root) || !artifactRoot.MatchString(filepath.Base(root)) {
		return false
	}
	for p := filepath.Dir(root); p != "/"; p = filepath.Dir(p) {
		if strings.HasPrefix(filepath.Base(p), outputPrefix) {
			return false
		}
	}
	return true
}

// Prepare re-evaluates the expected plan, then copies exactly that capture
// into a fresh owner-private output. A stale review, an unsupported build
// or an unsafe input fails before the output path is created.
func Prepare(ctx context.Context, source string, operator []byte, expected, target string) (Plan, error) {
	if !ValidDigest(expected) || !outputPath(target) || strings.HasPrefix(target+"/", source+"/") ||
		strings.HasPrefix(source+"/", target+"/") {
		return Plan{}, ErrReview
	}
	p, sample, err := inspect(ctx, source, operator)
	if err != nil {
		return Plan{}, err
	}
	if p.ReviewSHA256 != expected {
		return Plan{}, ErrReview
	}
	if p.Status != Ready {
		return Plan{}, ErrExternal
	}
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	parent, err := protectedpath.OpenParent(target)
	if err != nil {
		return Plan{}, ErrRoot
	}
	defer parent.Close()
	name := filepath.Base(target)
	if os.Mkdir(child(parent, name), 0700) != nil {
		return Plan{}, ErrRoot
	}
	root, err := leaf(parent, name, true, true)
	if err != nil {
		return Plan{}, ErrRoot
	}
	defer root.Close()
	if os.Mkdir(child(root, "payload"), 0700) != nil {
		return Plan{}, ErrRoot
	}
	payload, err := leaf(root, "payload", true, true)
	if err != nil {
		return Plan{}, ErrRoot
	}
	defer payload.Close()
	if err := sample.materialize(ctx, payload); err != nil {
		return Plan{}, err
	}
	check, err := take(ctx, payload, false)
	if err != nil || check.artifact != *p.Artifact || ctx.Err() != nil {
		return Plan{}, ErrReview
	}
	raw, _ := json.Marshal(p)
	// Publish provenance only after verifying the captured tree. A partial
	// root is neither re-opened during Prepare nor adopted during Verify.
	if writeNew(root, provenance, append(raw, '\n')) != nil || root.Sync() != nil || parent.Sync() != nil {
		return Plan{}, ErrRoot
	}
	return p, nil
}

// Verify reads a canonical provenance record and independently recomputes
// both fingerprints from the bounded, private artifact. A provided hash
// is a comparison value, not signing, deployment approval or authority.
func Verify(ctx context.Context, target, expected string) (Plan, error) {
	p, payload, err := openVerified(ctx, target, expected)
	if payload != nil {
		payload.Close()
	}
	return p, err
}

// openVerified returns the exact opened payload on success. Staging uses
// this descriptor and independently checks its copy against the same pins.
func openVerified(ctx context.Context, target, expected string) (Plan, *os.File, error) {
	if ctx == nil || !ValidDigest(expected) || !outputPath(target) {
		return Plan{}, nil, ErrReview
	}
	if err := ctx.Err(); err != nil {
		return Plan{}, nil, err
	}
	root, err := rootDirectory(target)
	if err != nil {
		return Plan{}, nil, ErrRoot
	}
	defer root.Close()
	ls, err := names(root, 2)
	if err != nil || len(ls) != 2 {
		return Plan{}, nil, ErrReview
	}
	raw, err := readBound(root, provenance, 16<<10, true)
	if err != nil {
		return Plan{}, nil, ErrReview
	}
	var p Plan
	if json.Unmarshal(raw, &p) != nil || !readyPlan(p) || p.ReviewSHA256 != expected || planDigest(p) != expected {
		return Plan{}, nil, ErrReview
	}
	encoded, _ := json.Marshal(p)
	if !bytes.Equal(append(encoded, '\n'), raw) {
		return Plan{}, nil, ErrReview
	}
	d, err := leaf(root, "payload", true, true)
	if err != nil {
		return Plan{}, nil, ErrReview
	}
	sample, err := take(ctx, d, false)
	if err != nil || sample.artifact != *p.Artifact {
		d.Close()
		return Plan{}, nil, ErrReview
	}
	return p, d, nil
}

// The receipt's shapes are checked as well as its exact approved digest.
// In particular we don't interpret any of its relative labels as paths.
func readyPlan(p Plan) bool {
	if p.Schema != Version || p.Status != Ready || p.Required == nil || len(p.Required) != 0 ||
		p.Declared == nil || p.Runtime != "" || !ValidDigest(p.BuildSHA256) ||
		p.Artifact == nil || !ValidDigest(p.Artifact.TreeSHA256) || !ValidDigest(p.Artifact.IndexSHA256) ||
		p.Artifact.Bytes < 1 || p.Artifact.Bytes > maxBytes || p.Artifact.Files < 1 || p.Artifact.Files > maxFiles {
		return false
	}
	switch p.Document {
	case "":
		if p.Source != None || p.DocumentSHA256 != "" {
			return false
		}
	case "operator":
		if p.Source != Operator || !ValidDigest(p.DocumentSHA256) {
			return false
		}
	case "noust.yaml", ".noust.yaml":
		if p.Source != Repo && p.Source != None || !ValidDigest(p.DocumentSHA256) {
			return false
		}
	default:
		return false
	}
	base, err := directory(p.Base, "base")
	if err != nil || path.Join(base, ".") != p.Base {
		return false
	}
	pub, err := directory(p.Publish, "publish")
	if err != nil || p.Publish != pub {
		return false
	}
	if pub != "" {
		if p.Output != path.Join(base, pub) {
			return false
		}
	} else {
		ok := false
		for _, name := range []string{"public", "dist", "build", "www", "html", "."} {
			ok = ok || p.Output == path.Join(base, name)
		}
		if !ok {
			return false
		}
	}
	projection := Config{Base: base, Publish: pub, Cache: p.Cache, Timeout: p.Timeout}
	if p.Timeout != nil && (*p.Timeout < 60 || *p.Timeout > 86400) {
		return false
	}
	keys := projection.Declared()
	if len(keys) != len(p.Declared) || p.Source == None && len(keys) != 0 || p.Source == Repo && len(keys) == 0 {
		return false
	}
	for i, name := range keys {
		if p.Declared[i] != name {
			return false
		}
	}
	return true
}
