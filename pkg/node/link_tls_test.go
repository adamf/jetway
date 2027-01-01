package node

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/transport"
)

// tapConn keeps each byte that a connection reads, as the wire had it.
type tapConn struct {
	net.Conn
	mu  sync.Mutex
	raw bytes.Buffer
}

func (c *tapConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	c.raw.Write(p[:n])
	c.mu.Unlock()
	return n, err
}

// testCerts writes an authority, and a certificate of that authority
// for 127.0.0.1 that serves and connects, and gives the 3 paths.
func testCerts(t *testing.T) (ca, cert, key string, pool *x509.CertPool, pair tls.Certificate) {
	t.Helper()
	dir := t.TempDir()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test authority"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "a node"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(leafKey)
	write := func(name, kind string, der []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ca, cert, key = write("ca.pem", "CERTIFICATE", caDER), write("node.pem", "CERTIFICATE", leafDER), write("node.key", "EC PRIVATE KEY", keyDER)
	pool = x509.NewCertPool()
	pool.AddCert(caCert)
	pair, err = tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return ca, cert, key, pool, pair
}

// A tls block on a link that a node dials is the TLS of that link: the
// handshake comes first, and the hello with the token of the link goes
// inside it. Until v0.1.146 the block was read and not used. The node
// dialled in the clear, and the first bytes on the wire were the hello
// with the token.
func TestALinkThatANodeDialsUsesItsTLSBlock(t *testing.T) {
	ca, cert, key, pool, pair := testCerts(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type seen struct {
		raw   []byte
		hello transport.Hello
		err   error
	}
	got := make(chan seen, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		tap := &tapConn{Conn: conn}
		conn.SetDeadline(time.Now().Add(15 * time.Second)) //nolint:errcheck
		srv := tls.Server(tap, &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert})
		var out seen
		if out.err = srv.Handshake(); out.err == nil {
			var raw []byte
			if raw, out.err = transport.DefaultFramer().ReadFrame(bufio.NewReader(srv)); out.err == nil {
				out.err = json.Unmarshal(raw, &out.hello)
			}
		}
		tap.mu.Lock()
		out.raw = append([]byte(nil), tap.raw.Bytes()...)
		tap.mu.Unlock()
		got <- out
	}()

	cfg := config.Default()
	cfg.Identity = config.Identity{Designator: "BA", TTYAddress: "LHRRMBA", Name: "BA"}
	cfg.HTTP.Addr = "127.0.0.1:0"
	cfg.Store = config.Store{Backend: "mem"}
	cfg.Spool.Enabled = false
	cfg.Demo.Carriers = false
	cfg.Ingress = nil
	cfg.Peers = []config.Peer{{
		Name: "SWITCH", Carrier: "XS", Format: "typeb", Token: "the-token-of-the-link",
		Egress: config.Egress{Type: "link_dial", Addr: ln.Addr().String(), Role: "carrier",
			TLS: &config.TLS{Cert: cert, Key: key, ClientCA: ca}},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n, err := Build(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{LocatorSecret: []byte("s"), SkipConsole: true})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-got:
		if s.err != nil {
			t.Fatalf("the far end of the link: %v", s.err)
		}
		if len(s.raw) == 0 || s.raw[0] != 0x16 {
			t.Errorf("the first byte on the wire is %#x, want 0x16, the start of a TLS handshake", s.raw[:1])
		}
		if bytes.Contains(s.raw, []byte("the-token-of-the-link")) {
			t.Error("the token of the link is on the wire in the clear")
		}
		if s.hello.Peer != "BA" || s.hello.Token != "the-token-of-the-link" {
			t.Errorf("the hello inside the TLS is %+v, want BA with the token", s.hello)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the node did not dial")
	}

	// A block whose files are not there stops the node at its start.
	cfg.Peers[0].Egress.TLS = &config.TLS{Cert: "/no/such/client.pem", Key: "/no/such/client.key"}
	if bad, err := Build(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{LocatorSecret: []byte("s"), SkipConsole: true}); err == nil {
		bad.Close()
		t.Error("a node whose link has a tls block with no files was built")
	}
}
