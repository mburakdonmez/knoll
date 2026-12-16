package engine

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestEnsureTLSMutualHandshake(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	if err := ensureTLS(dir); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		for _, n := range []string{tlsClientKey, tlsServerKey} {
			st, err := os.Stat(filepath.Join(dir, n))
			if err != nil || st.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode %v err %v", n, st.Mode(), err)
			}
		}
	}
	before, _ := os.ReadFile(filepath.Join(dir, tlsCA))
	if err := ensureTLS(dir); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, tlsCA)); string(after) != string(before) {
		t.Fatal("ensureTLS must keep existing certificates")
	}

	serverCert, err := tls.LoadX509KeyPair(filepath.Join(dir, tlsServerCert), filepath.Join(dir, tlsServerKey))
	if err != nil {
		t.Fatal(err)
	}
	caPEM, _ := os.ReadFile(filepath.Join(dir, tlsCA))
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.(*tls.Conn).Handshake()
			io.WriteString(c, "ok")
			c.Close()
		}
	}()

	cfg, err := clientTLS(dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := tls.Dial("tcp", ln.Addr().String(), cfg)
	if err != nil {
		t.Fatalf("mutual TLS with the client cert: %v", err)
	}
	b, _ := io.ReadAll(c)
	c.Close()
	if string(b) != "ok" {
		t.Fatalf("read %q", b)
	}

	// Without the client certificate the server refuses the connection.
	noCert := cfg.Clone()
	noCert.Certificates = nil
	c2, err := tls.Dial("tcp", ln.Addr().String(), noCert)
	if err == nil {
		_, err = c2.Read(make([]byte, 1))
		c2.Close()
	}
	if err == nil {
		t.Fatal("server accepted a client without certificate")
	}

	// The server certificate is valid for localhost too.
	cfg.ServerName = "localhost"
	if c3, err := tls.Dial("tcp", net.JoinHostPort("127.0.0.1", portOf(ln)), cfg); err != nil {
		t.Fatalf("localhost name: %v", err)
	} else {
		c3.Close()
	}
}

func portOf(ln net.Listener) string {
	_, p, _ := net.SplitHostPort(ln.Addr().String())
	return p
}
