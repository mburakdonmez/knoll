package launch

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/model"
)

// unreachablePage is the answer to a page load while the running server does not answer.
//
//go:embed unreachable.html
var unreachablePage []byte

// WindowHandlers are the endpoints that only the desktop app has: they need its windows, dialogs and clipboard.
// The server of this process mounts Routes as server.Config.ExtraHandlers. ServeFront serves them in front of a
// server that already ran. A new endpoint is a field here and a line in Routes.
type WindowHandlers struct {
	CLI               http.Handler
	StartAtLogin      http.Handler
	OpenLoginItems    http.Handler
	OpenURL           http.Handler
	SaveDialog        http.Handler
	ScreenWindow      http.Handler
	CloseScreenWindow http.Handler
	Clipboard         http.Handler
	Quit              http.Handler
}

// windowPrefix starts the path of every window endpoint.
const windowPrefix = "/api/v1/desktop/"

// Routes returns the handlers by their ServeMux pattern. They do not check the local token.
func (h WindowHandlers) Routes() map[string]http.Handler {
	return map[string]http.Handler{
		"GET " + windowPrefix + "cli":                           h.CLI,
		"GET " + windowPrefix + "start-at-login":                h.StartAtLogin,
		"POST " + windowPrefix + "start-at-login/open-settings": h.OpenLoginItems,
		"POST " + windowPrefix + "open-url":                     h.OpenURL,
		"POST " + windowPrefix + "save-dialog":                  h.SaveDialog,
		"POST " + windowPrefix + "screen-window":                h.ScreenWindow,
		"POST " + windowPrefix + "screen-window/close":          h.CloseScreenWindow,
		"GET " + windowPrefix + "clipboard":                     h.Clipboard,
		"PUT " + windowPrefix + "clipboard":                     h.Clipboard,
		"POST " + windowPrefix + "quit":                         h.Quit,
	}
}

// ServeFront opens a listener on 127.0.0.1 for the windows of an app that is attached to running. It serves the
// window endpoints itself and passes everything else to running, which can be of an older version. The returned Hub
// has the address of this front. The front ends with ctx, and running stays up.
func ServeFront(ctx context.Context, running *Hub, windows WindowHandlers) (*Hub, error) {
	target, err := url.Parse(running.Base())
	if err != nil {
		return nil, err
	}
	ln, err := listenFront(target.Port())
	if err != nil {
		return nil, fmt.Errorf("open the local listener of the app window: %w", err)
	}
	addr := ln.Addr().String()
	srv := &http.Server{
		Handler:           frontHandler(addr, target, running.Token(), windows),
		ReadHeaderTimeout: 30 * time.Second,
		// Close leaves WebSockets open. The end of ctx ends them too.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("the local listener of the app window stopped", "err", err)
		}
	}()
	context.AfterFunc(ctx, func() { srv.Close() })
	return NewHub("http://"+addr, running.Token()), nil
}

// listenFront listens on the port after runningPort, or on a free port when that one is taken. The UI keeps the
// theme and the display preferences by origin, so the port must be the same at each start when possible.
func listenFront(runningPort string) (net.Listener, error) {
	if port, err := strconv.Atoi(runningPort); err == nil {
		if ln, err := forward.ListenFree("127.0.0.1", port+1); err == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

// frontHandler serves the front that listens on addr.
func frontHandler(addr string, target *url.URL, token string, windows WindowHandlers) http.Handler {
	proxy := &httputil.ReverseProxy{
		// Host and Origin stay as the window sent them: the CSP of the UI uses this address.
		// The front adds no token and no X-Forwarded header.
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = target.Scheme
			pr.Out.URL.Host = target.Host
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery // unchanged, also when Go cannot parse it
			if pr.In.Method == http.MethodPost && pr.In.URL.Path == "/api/v1/port-urls" {
				pr.Out.Host = target.Host // the link names this host, and it lives as long as the server
			}
		},
		Transport: &http.Transport{ // no Proxy: running is on this machine
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     90 * time.Second,
			DisableCompression:  true, // the window gets the encoding that it asked for
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html") {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Content-Security-Policy",
					"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; frame-ancestors 'none'")
				w.WriteHeader(http.StatusBadGateway)
				w.Write(unreachablePage)
				return
			}
			writeError(w, http.StatusBadGateway, model.ErrUnavailable, "the Knoll server does not answer: "+err.Error())
		},
	}
	mux := http.NewServeMux()
	for pattern, h := range windows.Routes() {
		mux.Handle(pattern, requireToken(token, h))
	}
	mux.Handle("/", proxy)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host != addr: // the windows use only addr, and port links name the running server
			writeError(w, http.StatusMisdirectedRequest, model.ErrBadRequest, "this address serves only http://"+addr)
		case strings.HasPrefix(r.URL.Path, windowPrefix):
			mux.ServeHTTP(w, r)
		default:
			proxy.ServeHTTP(w, r)
		}
	})
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: code, Message: message}})
}

// requireToken lets only requests with the local token in the Authorization header through. The answer to others is
// the one of the server.
func requireToken(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(tok)), []byte(token)) != 1 {
			writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "local token required")
			return
		}
		next.ServeHTTP(w, r)
	})
}
