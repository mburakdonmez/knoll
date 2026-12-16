package apiclient_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func portHub(t *testing.T) (*apiclienttest.Hub, *apiclient.Client) {
	t.Helper()
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Local: true, Online: true})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "box", Kind: model.KindShell, State: model.StateRunning})
	return hub, apiclient.New(hub.URL(), "tok")
}

func TestPorts(t *testing.T) {
	hub, c := portHub(t)
	const id = "aaaaaaaaaaaa"
	p, err := c.SetPort(ctx(t), "n1", id, 8000, "tcp", model.PortRequest{Name: new("web")})
	if err != nil {
		t.Fatal(err)
	}
	if p.Port != 8000 || !p.Enabled || p.HTTP || p.Name != "web" || p.Protocol != model.PortProtocolTCP {
		t.Fatalf("new port %+v", p)
	}
	b, err := c.Den(ctx(t), "n1", id)
	if err != nil || !slices.Equal(b.Ports, []int{8000}) {
		t.Fatalf("den ports %v, %v", b.Ports, err)
	}
	if _, err := c.PortURL(ctx(t), model.PortURLRequest{Node: "n1", Den: id, Port: 8000}); !apiclient.IsConflict(err) {
		t.Fatalf("url of a port without http: got %v", err)
	}
	if _, err := c.SetPort(ctx(t), "n1", id, 8000, "tcp", model.PortRequest{HTTP: new(true)}); err != nil {
		t.Fatal(err)
	}
	u, err := c.PortURL(ctx(t), model.PortURLRequest{Node: "n1", Den: id, Port: 8000})
	if err != nil || u.URL != hub.URL()+"/p/t-"+id+"-8000/" || u.ExpiresAt.IsZero() {
		t.Fatalf("url %+v, %v", u, err)
	}
	ports, err := c.Ports(ctx(t), "n1", id)
	if err != nil || len(ports) != 1 || !ports[0].HTTP || ports[0].Name != "web" {
		t.Fatalf("ports %+v, %v", ports, err)
	}

	hub.SetListening(id, []model.ListeningPort{{Port: 3000, Protocol: "tcp", Address: "0.0.0.0", Process: "node"}})
	ls, err := c.Listening(ctx(t), "n1", id, false)
	if err != nil || len(ls) != 1 || ls[0].Process != "node" {
		t.Fatalf("listening %+v, %v", ls, err)
	}

	if err := c.DeletePort(ctx(t), "n1", id, 8000, "tcp"); err != nil {
		t.Fatal(err)
	}
	if ports, err := c.Ports(ctx(t), "n1", id); err != nil || ports == nil || len(ports) != 0 {
		t.Fatalf("after delete: %+v, %v", ports, err)
	}
	if err := c.DeletePort(ctx(t), "n1", id, 8000, "tcp"); !apiclient.IsNotFound(err) {
		t.Fatalf("delete twice: got %v", err)
	}
}

func TestDialPortEcho(t *testing.T) {
	_, c := portHub(t)
	const id = "aaaaaaaaaaaa"
	if _, err := c.DialPort(ctx(t), "n1", id, 8000); !apiclient.IsConflict(err) {
		t.Fatalf("dial a port that is not enabled: got %v", err)
	}
	if _, err := apiclient.New(c.BaseURL(), "bad").DialPort(ctx(t), "n1", id, 8000); !apiclient.IsUnauthorized(err) {
		t.Fatalf("bad token: got %v", err)
	}
	if _, err := c.SetPort(ctx(t), "n1", id, 8000, "tcp", model.PortRequest{}); err != nil {
		t.Fatal(err)
	}
	conn, err := c.DialPort(ctx(t), "n1", id, 8000)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	data := make([]byte, 8<<20)
	_, _ = rand.Read(data)
	writeErr := make(chan error, 1)
	go func() {
		// Odd sizes: frames must not keep the write boundaries.
		for rest := data; len(rest) > 0; {
			n := min(len(rest), 100_003)
			if _, err := conn.Write(rest[:n]); err != nil {
				writeErr <- err
				return
			}
			rest = rest[n:]
		}
		writeErr <- conn.CloseWrite()
	}()
	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := <-writeErr; err != nil {
		t.Fatalf("write: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("echo differs: got %d bytes, want %d", len(got), len(data))
	}
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("read after eof: %d, %v", n, err)
	}
	if _, err := conn.Write([]byte("x")); err == nil {
		t.Fatal("write after CloseWrite must fail")
	}
}

func TestDialPortDisabled(t *testing.T) {
	_, c := portHub(t)
	const id = "aaaaaaaaaaaa"
	if _, err := c.SetPort(ctx(t), "n1", id, 8000, "tcp", model.PortRequest{}); err != nil {
		t.Fatal(err)
	}
	conn, err := c.DialPort(ctx(t), "n1", id, 8000)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo %q, %v", buf, err)
	}
	if _, err := c.SetPort(ctx(t), "n1", id, 8000, "tcp", model.PortRequest{Enabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	_, err = conn.Read(buf)
	var closed *apiclient.PortClosedError
	if !errors.As(err, &closed) || closed.Code != apiclient.PortCloseDisabled || closed.Reason != "port disabled" {
		t.Fatalf("read after disable: got %v", err)
	}
}
