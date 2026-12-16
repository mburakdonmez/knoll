package relay

import (
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

// listenTest listens on a free loopback port in 17000-17999 (the test port range).
func listenTest(t *testing.T) net.Listener {
	t.Helper()
	start := rand.IntN(1000)
	for i := range 1000 {
		port := 17000 + (start+i)%1000
		if ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			return ln
		}
	}
	t.Fatal("no free port in 17000-17999")
	return nil
}

func newTestServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Listener.Close()
	srv.Listener = listenTest(t)
	srv.Start()
	return srv
}
