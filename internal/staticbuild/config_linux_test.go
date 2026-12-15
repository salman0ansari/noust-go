// SPDX-License-Identifier: AGPL-3.0-or-later

package staticbuild

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

//go:embed testdata/cases.json
var pythonCases []byte

func private(t *testing.T) string {
	t.Helper()
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("private ordinary user required")
	}
	p, err := os.MkdirTemp("/tmp", "noust-build-check-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(p) })
	return p
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func field(err error) string {
	var f *FieldError
	if errors.As(err, &f) {
		return f.Field
	}
	return ""
}

func TestPinnedPythonStaticBuildBlockAndPublish(t *testing.T) {
	var cases []struct {
		Name        string   `json:"name"`
		Repo        *string  `json:"repo"`
		Operator    *string  `json:"operator"`
		Dotted      bool     `json:"dotted"`
		Dual        bool     `json:"dual"`
		Select      *bool    `json:"select"`
		Dirs        []string `json:"dirs"`
		Indexes     []string `json:"indexes"`
		Symlink     string   `json:"symlink"`
		Error       string   `json:"error"`
		StaticError string   `json:"static_error"`
		Output      string   `json:"output"`
		Config      Value    `json:"config"`
		Declared    []string `json:"declared"`
		Install     []string `json:"install"`
		Build       []string `json:"build"`
		Start       []string `json:"start"`
	}
	must(t, json.Unmarshal(pythonCases, &cases))
	if len(cases) != 46 {
		t.Fatalf("expected 46 pinned cases, got %d", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			parent := private(t)
			root := filepath.Join(parent, "source")
			must(t, os.Mkdir(root, 0700))
			if c.Repo != nil {
				name := "noust.yaml"
				if c.Dotted {
					name = ".noust.yaml"
				}
				must(t, os.WriteFile(filepath.Join(root, name), []byte(*c.Repo), 0600))
			}
			if c.Dual {
				must(t, os.WriteFile(filepath.Join(root, ".noust.yaml"), []byte("build: {}"), 0600))
			}
			for _, d := range c.Dirs {
				must(t, os.MkdirAll(filepath.Join(root, d), 0700))
			}
			indexes := c.Indexes
			if indexes == nil {
				indexes = []string{"."}
			}
			for _, d := range indexes {
				must(t, os.MkdirAll(filepath.Join(root, d), 0700))
				must(t, os.WriteFile(filepath.Join(root, d, "index.html"), []byte("synthetic index"), 0600))
			}
			if c.Symlink != "" {
				out := filepath.Join(parent, "other")
				must(t, os.MkdirAll(filepath.Join(out, "web"), 0700))
				must(t, os.Symlink(out, filepath.Join(root, c.Symlink)))
			}
			var operator []byte
			if c.Operator != nil {
				operator = []byte(*c.Operator)
			}
			f, err := checkSource(root)
			must(t, err)
			_, raw, err := effectiveDocument(f, operator)
			f.Close()
			var cfg Config
			if err == nil {
				if operator == nil {
					cfg, err = Resolve(raw, nil)
				} else {
					cfg, err = Resolve(nil, raw)
				}
			}
			if c.Error != "" {
				if field(err) != c.Error {
					t.Fatalf("Python rejected %s, Go returned %v", c.Error, err)
				}
				return
			}
			must(t, err)
			if !reflect.DeepEqual(cfg.Value(), c.Config) || !reflect.DeepEqual(cfg.Declared(), c.Declared) ||
				!reflect.DeepEqual(cfg.Install, c.Install) || !reflect.DeepEqual(cfg.Build, c.Build) || !reflect.DeepEqual(cfg.Start, c.Start) {
				t.Fatal("effective config, argv or declared fields differed from pinned Python")
			}
			if c.Select != nil && !*c.Select && c.StaticError == "" {
				// The command/runtime schema is still compared; these
				// cases do not represent a built publish directory.
				return
			}
			p, e := Inspect(context.Background(), root, operator)
			if c.StaticError != "" {
				if field(e) != c.StaticError {
					t.Fatalf("Python rejected %s, Go returned %v", c.StaticError, e)
				}
				return
			}
			if c.Output == "no-index" {
				if !errors.Is(e, ErrArtifact) || !reflect.DeepEqual(p, Plan{}) {
					t.Fatal("did not combine pinned detection with the artifact index check")
				}
				return
			}
			must(t, e)
			if p.Status != Ready || p.Output != c.Output || !readyPlan(p) {
				t.Fatalf("unexpected publish selection: %+v", p)
			}
		})
	}
}

func TestConservativeDocumentAndArtifactRefusals(t *testing.T) {
	for _, raw := range []string{
		"build: {cache: true, cache: false}",
		"build: &shared {}",
		"build: {base_directory: !!str 42}",
		"build: {}\n---\nbuild: {}",
		"build: {install: [npm, 'ok']}\nvariables: {}",
		"build: {install: ['command', 'unclosed]}",
		strings.Repeat(" ", MaxDocument+1),
	} {
		if _, err := Resolve([]byte(raw), nil); err == nil {
			t.Fatal("unsupported or ambiguous input was accepted")
		}
	}
	p := private(t)
	root := filepath.Join(p, "source")
	must(t, os.Mkdir(root, 0700))
	must(t, os.WriteFile(filepath.Join(root, "index.html"), []byte("sample"), 0600))
	must(t, os.WriteFile(filepath.Join(root, ".env"), []byte("synthetic placeholder"), 0600))
	if got, err := Inspect(context.Background(), root, nil); !errors.Is(err, ErrArtifact) || !reflect.DeepEqual(got, Plan{}) {
		t.Fatal("hidden source content silently entered a plan")
	}
}
