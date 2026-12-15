// SPDX-License-Identifier: AGPL-3.0-or-later

// Command noust-portcheck reconciles the frozen Python OpenAPI, the Go
// coverage ledger, and the OpenAPI published by the Go preview. It is an
// offline development check, not a deployment or evidence of parity.
package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

const fileLimit = 24 << 20

type operationKey struct {
	Method string
	Path   string
}

func (k operationKey) String() string { return k.Method + " " + k.Path }

type operation struct {
	Mode string `json:"x-noust-go-mode"`
}

type ledgerRow struct {
	Mode string
	Note string
}

type report struct {
	Upstream    int            `json:"upstream_operations"`
	Exposed     int            `json:"exposed_operations"`
	Full        int            `json:"declared_full_parity"`
	Partial     int            `json:"partial_operations"`
	Unsupported int            `json:"unsupported_operations"`
	ByMode      map[string]int `json:"by_mode"`
}

func method(s string) bool {
	switch s {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "TRACE":
		return true
	default:
		return false
	}
}

func validPath(s string) bool {
	return strings.HasPrefix(s, "/") && len(s) > 1 && s != "/api/v1" &&
		!strings.HasPrefix(s, "/api/v1/") && !strings.ContainsAny(s, " \t\r\n?#")
}

// Each upstream operation is counted once. /api/v1 is a mounting alias,
// not a second implemented operation.
func parseAPI(r io.Reader) (map[operationKey]operation, error) {
	d := json.NewDecoder(r)
	var wire struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := d.Decode(&wire); err != nil {
		return nil, fmt.Errorf("read OpenAPI: %w", err)
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("read OpenAPI: trailing or malformed input")
	}
	out := map[operationKey]operation{}
	for path, members := range wire.Paths {
		for spelling, raw := range members {
			verb := strings.ToUpper(spelling)
			if !method(verb) {
				continue
			}
			if !validPath(path) || spelling != strings.ToLower(verb) ||
				len(raw) == 0 || raw[0] != '{' {
				return nil, fmt.Errorf("invalid OpenAPI operation %s %q", verb, path)
			}
			key := operationKey{verb, path}
			var op operation
			if err := json.Unmarshal(raw, &op); err != nil {
				return nil, fmt.Errorf("read operation %s: %w", key, err)
			}
			out[key] = op
		}
	}
	if len(out) == 0 {
		return nil, errors.New("OpenAPI has no operations")
	}
	return out, nil
}

func validMode(s string) bool {
	switch s {
	case "unsupported", "snapshot", "snapshot-opt-in", "viewer", "reference", "discovery", "parity":
		return true
	default:
		return false
	}
}

func parseLedger(r io.Reader) (map[operationKey]ledgerRow, error) {
	c := csv.NewReader(r)
	c.Comma = '\t'
	c.FieldsPerRecord = 4
	header, err := c.Read()
	if err != nil || strings.Join(header, "\t") != "path\tmethod\tgo_mode\tlimitations" {
		return nil, errors.New("invalid coverage ledger header")
	}
	rows := map[operationKey]ledgerRow{}
	for lineno := 2; ; lineno++ {
		record, err := c.Read()
		if errors.Is(err, io.EOF) {
			return rows, nil
		}
		if err != nil {
			return nil, fmt.Errorf("coverage ledger record %d: %w", lineno, err)
		}
		path, verb, mode, note := record[0], record[1], record[2], record[3]
		key := operationKey{verb, path}
		if !validPath(path) || !method(verb) || !validMode(mode) || strings.TrimSpace(note) == "" {
			return nil, fmt.Errorf("invalid coverage ledger record %d", lineno)
		}
		if _, ok := rows[key]; ok {
			return nil, fmt.Errorf("duplicate coverage ledger operation %s", key)
		}
		rows[key] = ledgerRow{mode, note}
	}
}

func reconcile(upstream, exposed map[operationKey]operation, ledger map[operationKey]ledgerRow) (report, error) {
	out := report{
		Upstream: len(upstream),
		Exposed:  len(exposed),
		ByMode:   map[string]int{},
	}
	var issues []string
	for key := range ledger {
		if _, ok := upstream[key]; !ok {
			issues = append(issues, "ledger has no upstream operation: "+key.String())
		}
	}
	for key := range exposed {
		if _, ok := upstream[key]; !ok {
			issues = append(issues, "Go schema has no upstream operation: "+key.String())
		}
	}
	for key := range upstream {
		line, ok := ledger[key]
		if !ok {
			issues = append(issues, "missing ledger operation: "+key.String())
			continue
		}
		wire, mounted := exposed[key]
		out.ByMode[line.Mode]++
		switch line.Mode {
		case "unsupported":
			out.Unsupported++
			if mounted {
				issues = append(issues, "unsupported operation exposed: "+key.String())
			}
		default:
			if line.Mode == "parity" {
				out.Full++
			} else {
				out.Partial++
			}
			if !mounted {
				issues = append(issues, "ledger claims absent endpoint: "+key.String())
			} else if wire.Mode != line.Mode {
				issues = append(issues, "Go OpenAPI and ledger modes differ: "+key.String())
			}
		}
	}
	if len(issues) > 0 {
		sort.Strings(issues)
		return report{}, errors.New(strings.Join(issues, "\n"))
	}
	return out, nil
}

func openBounded(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > fileLimit {
		f.Close()
		return nil, errors.New("expected a regular contract file within 24 MiB")
	}
	return f, nil
}

func run(args []string, output, problems io.Writer) int {
	flags := flag.NewFlagSet("noust-portcheck", flag.ContinueOnError)
	flags.SetOutput(problems)
	up := flags.String("upstream", "panel/openapi.json", "original Python OpenAPI JSON")
	goSchema := flags.String("go-schema", "internal/contract/openapi.json", "generated Go OpenAPI JSON")
	ledgerPath := flags.String("ledger", "docs/go-api-coverage.tsv", "method/path coverage ledger TSV")
	full := flags.Bool("require-full", false, "fail unless every upstream operation declares parity")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(problems, "unexpected positional arguments")
		return 2
	}
	if err := check(*up, *goSchema, *ledgerPath, *full, output); err != nil {
		fmt.Fprintln(problems, err)
		return 1
	}
	return 0
}

func check(upstreamPath, goPath, ledgerPath string, full bool, output io.Writer) error {
	files := make([]*os.File, 0, 3)
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	for _, path := range []string{upstreamPath, goPath, ledgerPath} {
		f, err := openBounded(path)
		if err != nil {
			return fmt.Errorf("cannot open input %q: %w", path, err)
		}
		files = append(files, f)
	}
	upstream, err := parseAPI(io.LimitReader(files[0], fileLimit+1))
	if err != nil {
		return err
	}
	exposed, err := parseAPI(io.LimitReader(files[1], fileLimit+1))
	if err != nil {
		return err
	}
	ledger, err := parseLedger(io.LimitReader(files[2], fileLimit+1))
	if err != nil {
		return err
	}
	inventory, err := reconcile(upstream, exposed, ledger)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(inventory); err != nil {
		return err
	}
	if full && inventory.Full != inventory.Upstream {
		return fmt.Errorf("replacement blocked by contract inventory: %d of %d operations do not declare full parity",
			inventory.Upstream-inventory.Full, inventory.Upstream)
	}
	return nil
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
