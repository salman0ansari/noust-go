// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
)

const reviewLimit = 64 << 10

// readReview accepts a single, digest-pinned stdin document. A nil result
// means help or an error has already been written; return that exit code.
// Callers clear the slice once they have finished reviewing it.
func readReview(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer, command, help string) ([]byte, int) {
	if len(args) == 0 || len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") ||
		len(args) == 2 && args[0] == "plan-local" && (args[1] == "-h" || args[1] == "--help") {
		if _, err := io.WriteString(out, help); err != nil {
			return nil, 1
		}
		return nil, 0
	}
	if len(args) != 4 || args[0] != "plan-local" || args[1] != "-" || args[2] != "--sha256" || len(args[3]) != 2*sha256.Size {
		fmt.Fprintf(stderr, "Expected '%s plan-local - --sha256 DIGEST'.\n", command)
		return nil, 2
	}
	pin, err := hex.DecodeString(args[3])
	if err != nil || hex.EncodeToString(pin) != args[3] {
		fmt.Fprintln(stderr, "Expected the lowercase SHA-256 of the complete fixture.")
		return nil, 2
	}

	raw, err := readCLIInput(ctx, in, reviewLimit)
	digest := sha256.Sum256(raw)
	if err != nil || ctx.Err() != nil || raw == nil || len(raw) > reviewLimit || !bytes.Equal(digest[:], pin) {
		clear(raw)
		fmt.Fprintf(stderr, "Could not read the pinned %s fixture within 64 KiB.\n", command)
		return nil, 1
	}
	return raw, 0
}

// A caller must already have decoded one complete document into a bounded
// typed struct with json.Unmarshal. Compare its wire shape to the original,
// without interpreting arbitrary JSON objects as application data.
func matchesReview(raw []byte, typed any) bool {
	canonical, err := json.Marshal(typed)
	if err != nil {
		return false
	}
	defer clear(canonical)
	var expected any
	shape := json.NewDecoder(bytes.NewReader(canonical))
	shape.UseNumber()
	input := json.NewDecoder(bytes.NewReader(raw))
	input.UseNumber()
	return shape.Decode(&expected) == nil && exactReviewValue(input, expected)
}

// Walk the standard decoder's tokens against the bounded, typed shape.
// Consume each expected key exactly once, in any order. encoding/json's
// default struct decoder alone silently accepts duplicates and folded keys,
// and can turn missing evidence (e.g. elevated) into a false negative.
func exactReviewValue(dec *json.Decoder, expected any) bool {
	tok, err := dec.Token()
	if err != nil || tok == nil {
		return false
	}
	switch shape := expected.(type) {
	case map[string]any:
		if tok != json.Delim('{') {
			return false
		}
		for dec.More() {
			key, err := dec.Token()
			text, isText := key.(string)
			value, exists := shape[text]
			if err != nil || !isText || !exists || !exactReviewValue(dec, value) {
				return false
			}
			delete(shape, text)
		}
		end, err := dec.Token()
		return err == nil && end == json.Delim('}') && len(shape) == 0
	case []any:
		if tok != json.Delim('[') {
			return false
		}
		for _, item := range shape {
			if !dec.More() || !exactReviewValue(dec, item) {
				return false
			}
		}
		end, err := dec.Token()
		return err == nil && end == json.Delim(']')
	default:
		return tok == expected
	}
}
