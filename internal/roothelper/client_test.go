package roothelper

import (
	"context"
	"net"
	"testing"
)

// On a connection without a buffer, each write waits for the read of the other side. The helper refuses the caller before
// it reads the request, so a client that writes first and then reads never gets the answer.
func TestDeniedWithoutBuffer(t *testing.T) {
	client, helper := net.Pipe()
	s := &Server{Config: &Config{Users: []User{{UID: 4243}}}, Peer: func(net.Conn) (Caller, error) { return Caller{UID: 4242}, nil }}
	done := make(chan struct{})
	go func() { s.ServeConn(context.Background(), helper); close(done) }()
	err := exchange(context.Background(), client, OpPing, nil, nil, nil)
	<-done
	if !IsCode(err, CodeDenied) {
		t.Fatalf("refused caller: %v", err)
	}
}
