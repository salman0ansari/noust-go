// SPDX-License-Identifier: AGPL-3.0-or-later

package releasepreview

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/staticserve"
)

func TestFramingAndPins(t *testing.T) {
	const body = "bytes"
	a := staticserve.Approval{Current: "20000101-123456-nogit", SHA256: sha("tree"), IndexSHA256: sha(body)}
	digest := sha256.Sum256([]byte(body))
	header := strings.Join([]string{
		"HTTP/1.1 200 OK",
		"Connection: close",
		"Content-Length: 5",
		"Content-Type: application/octet-stream",
		`Content-Disposition: attachment; filename="index.bin"`,
		"X-Content-Type-Options: nosniff",
		"Cache-Control: no-store",
		"Repr-Digest: sha-256=:" + base64.StdEncoding.EncodeToString(digest[:]) + ":",
		"X-Noust-Tree-SHA256: " + a.SHA256,
		"", "",
	}, "\r\n")
	get := &http.Request{Method: http.MethodGet}
	head := &http.Request{Method: http.MethodHead}
	read := func(req *http.Request, s string) (Result, error) {
		return verify(strings.NewReader(s), req, a)
	}
	r, err := read(get, header+body)
	check(t, err)
	if string(r.Data) != body {
		t.Fatal("unexpected body")
	}
	_, err = read(head, header)
	check(t, err)

	for _, bad := range []string{
		"", "malformed\r\n", header[:len(header)-1],
		header + body[:4], header + "other", header + body + "x", header + body + header + body,
		strings.Replace(header, "200 OK", "302 Found", 1),
		strings.Replace(header, "Connection: close", "Connection: keep-alive", 1),
		strings.Replace(header, "Content-Length: 5", "Transfer-Encoding: chunked", 1),
		strings.Replace(header, "Content-Length: 5", "Content-Length: 16777217", 1),
		strings.Replace(header, "Content-Length: 5", "Content-Length: 0", 1),
		strings.Replace(header, "application/octet-stream", "text/html", 1),
		strings.Replace(header, "nosniff", "nosniff\r\nX-Content-Type-Options: nosniff", 1),
		strings.Replace(header, a.SHA256, sha("other"), 1),
		strings.Replace(header, "sha-256=:", "sha-256=:0", 1),
		strings.Replace(header, "200 OK", "200 OK\r\nLocation: /", 1),
		strings.Replace(header, "200 OK", "200 OK\r\nX-Filler: "+strings.Repeat("a", maxHeaders), 1),
	} {
		r, err := read(get, bad)
		refused(t, r, err, ErrVerification)
	}
	for _, bad := range []string{
		header + body, header + "x",
		strings.Replace(header, "200 OK", "200 OK\r\nSet-Cookie: session=wrong", 1),
		strings.Replace(header, "200 OK", "200 OK\r\nAccess-Control-Allow-Origin: *", 1),
		strings.Replace(header, "200 OK", "200 OK\r\nContent-Encoding: gzip", 1),
		strings.Replace(header, "200 OK", "200 OK\r\nAuthorization: wrong", 1),
	} {
		r, err := read(head, bad)
		refused(t, r, err, ErrVerification)
	}
}

func TestOnlyPairedConnection(t *testing.T) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("requires an ordinary user")
	}
	before := sockets(t)
	client, peer, err := connect(context.Background())
	check(t, err)
	defer client.Close()
	defer peer.Close()
	// No listener remains: exactly these two connected descriptors.
	if len(sockets(t)) != len(before)+2 {
		t.Fatal("listener retained")
	}
	one := oneConn{conn: peer}
	if one.Addr().String() != client.RemoteAddr().String() || peer.RemoteAddr().String() != client.LocalAddr().String() {
		t.Fatal("peer mismatch")
	}
	if c, err := one.Accept(); err != nil || c != peer {
		t.Fatal("wrong connection")
	}
	if c, err := one.Accept(); err != net.ErrClosed || c != nil {
		t.Fatal("second connection")
	}
	check(t, client.Close())
	check(t, peer.Close())
	bg, cancel := context.WithCancel(context.Background())
	cancel()
	if c, p, err := connect(bg); err != ErrLoopback || c != nil || p != nil {
		t.Fatal("canceled handshake succeeded")
	}
	if len(sockets(t)) != len(before) {
		t.Fatal("socket leaked")
	}
}
