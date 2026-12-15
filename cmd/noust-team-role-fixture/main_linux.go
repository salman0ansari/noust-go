// SPDX-License-Identifier: AGPL-3.0-or-later

// Command noust-team-role-fixture rehearses exact scoped membership changes
// in a disposable private roster. It is not a login or server administration.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"unicode/utf8"

	"github.com/salman0ansari/noust-go/internal/teamrolefixture"
)

const help = `Offline synthetic team membership and app permission rehearsal

  noust-team-role-fixture init    --root NEW
  noust-team-role-fixture inspect --root ROOT --expect REVISION_SHA256 --account ID --team ID
  noust-team-role-fixture plan    --root ROOT --expect REVISION_SHA256 --input -
  noust-team-role-fixture apply   --root ROOT --expect REVISION_SHA256 --review REVIEW_SHA256 --input - --fixture-change

Use an absent noust-team-role-fixture-NAME directory under a verified
owner-private 0700 /tmp parent. Keep every returned revision independently.
Input is a canonical, <= 2 KiB JSON request in this field order:
  {"actor_id":1,"team_id":1,"account_id":2,"operation":"set","role":"operator"}
"upsert", "set" (existing member only), and "remove" (role "") are allowed.
These IDs are built-in, synthetic fixtures, not proof of anyone's identity.
An actor is evaluated at the exact team, not granted a role by the input.
Plan does not write. Apply requires the same independently reviewed
revision and request, plus explicit local permission for this fixture.
No real account data, credentials, token handling, network or services.
`

var usage = errors.New("invalid team role fixture command or flags; see --help")

type explicit bool

func (b *explicit) IsBoolFlag() bool { return true }
func (b *explicit) String() string {
	if b != nil && bool(*b) {
		return "true"
	}
	return "false"
}
func (b *explicit) Set(v string) error {
	if v != "true" || bool(*b) {
		return usage
	}
	*b = true
	return nil
}

type args struct {
	mode, root, expect, review string
	input                      string
	account, team              int64
	change                     explicit
}

func arguments(argv []string) (args, error) {
	var a args
	if len(argv) == 0 || len(argv) == 1 && (argv[0] == "help" || argv[0] == "-h" || argv[0] == "--help") {
		return a, flag.ErrHelp
	}
	a.mode = argv[0]
	var account, team string
	f := flag.NewFlagSet(a.mode, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	bind := func(k string, dst *string) {
		f.Func(k, "", func(s string) error {
			if *dst != "" || s == "" {
				return usage
			}
			*dst = s
			return nil
		})
	}
	bind("root", &a.root)
	switch a.mode {
	case "init":
	case "inspect":
		bind("expect", &a.expect)
		bind("account", &account)
		bind("team", &team)
	case "plan", "apply":
		bind("expect", &a.expect)
		bind("input", &a.input)
		if a.mode == "apply" {
			bind("review", &a.review)
			f.Var(&a.change, "fixture-change", "")
		}
	default:
		return a, usage
	}
	if err := f.Parse(argv[1:]); errors.Is(err, flag.ErrHelp) {
		return a, flag.ErrHelp
	} else if err != nil {
		return a, usage
	}
	if a.mode == "inspect" {
		exact := func(field string) int64 {
			v, err := strconv.ParseInt(field, 10, 64)
			if err != nil || v < 1 || v > 1_000_000 || strconv.FormatInt(v, 10) != field {
				return 0
			}
			return v
		}
		a.account, a.team = exact(account), exact(team)
	}
	if f.NArg() != 0 || a.root == "" || a.mode != "init" && !teamrolefixture.ValidDigest(a.expect) ||
		(a.mode == "plan" || a.mode == "apply") && a.input != "-" ||
		a.mode == "apply" && (!teamrolefixture.ValidDigest(a.review) || !bool(a.change)) ||
		a.mode == "inspect" && (a.team == 0 || a.account == 0) {
		return a, usage
	}
	return a, nil
}

func typedRequest(ctx context.Context, in io.Reader) (teamrolefixture.Change, error) {
	const limit = 2048
	var empty teamrolefixture.Change
	if in == nil || ctx.Err() != nil {
		return empty, teamrolefixture.ErrInput
	}
	type answer struct {
		raw []byte
		err error
	}
	read := make(chan answer, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(in, limit+1))
		read <- answer{b, err}
	}()
	var a answer
	select {
	case a = <-read:
	case <-ctx.Done():
		return empty, teamrolefixture.ErrInput
	}
	if a.err != nil || len(a.raw) > limit || !utf8.Valid(a.raw) {
		return empty, teamrolefixture.ErrInput
	}
	var c teamrolefixture.Change
	var compact bytes.Buffer
	if json.Unmarshal(a.raw, &c) != nil || json.Compact(&compact, a.raw) != nil {
		return empty, teamrolefixture.ErrInput
	}
	b, _ := json.Marshal(c)
	if !bytes.Equal(b, compact.Bytes()) {
		return empty, teamrolefixture.ErrInput
	}
	return c, nil
}

func run(ctx context.Context, argv []string, in io.Reader, out, stderr io.Writer) int {
	a, err := arguments(argv)
	if errors.Is(err, flag.ErrHelp) {
		if _, err := io.WriteString(out, help); err != nil {
			return 1
		}
		return 0
	}
	if err != nil || ctx == nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	var result any
	switch a.mode {
	case "init":
		result, err = teamrolefixture.Init(ctx, a.root)
	case "inspect":
		result, err = teamrolefixture.Inspect(ctx, a.root, a.expect, a.account, a.team)
	case "plan", "apply":
		c, e := typedRequest(ctx, in)
		if e != nil {
			err = e
		} else if a.mode == "plan" {
			result, err = teamrolefixture.Plan(ctx, a.root, a.expect, c)
		} else {
			result, err = teamrolefixture.Apply(ctx, a.root, a.expect, a.review, c)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		if errors.Is(err, teamrolefixture.ErrInput) {
			return 2
		}
		return 1
	}
	if json.NewEncoder(out).Encode(result) != nil {
		fmt.Fprintln(stderr, "Could not deliver the roster result; do not reuse an earlier revision.")
		return 1
	}
	return 0
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	cancel()
	os.Exit(code)
}
