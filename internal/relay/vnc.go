package relay

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// serveViewOnlyVNC proxies a den's VNC WebSocket for a caller who may
// view but not use the den: after the RFB handshake only the client
// messages SetPixelFormat, SetEncodings, FramebufferUpdateRequest,
// EnableContinuousUpdates and Fence reach the node. Input (KeyEvent,
// PointerEvent, ClientCutText, QEMU key events) and desktop resizes are
// dropped; any other message ends the session.
func (rl *Relay) serveViewOnlyVNC(w http.ResponseWriter, r *http.Request, l *link, tc *teamCaller, rest string) {
	ctx, cancel := context.WithCancel(rl.ctx)
	defer cancel()
	hdr := http.Header{}
	rl.nodeHeaders(hdr, r, tc)
	var protos []string
	for _, p := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			protos = append(protos, p)
		}
	}
	dialCtx, dialCancel := context.WithTimeout(ctx, 15*time.Second)
	up, resp, err := websocket.Dial(dialCtx, "ws://node"+rest, &websocket.DialOptions{
		HTTPClient:      &http.Client{Transport: l.transport},
		HTTPHeader:      hdr,
		Subprotocols:    protos,
		CompressionMode: websocket.CompressionDisabled,
	})
	dialCancel()
	if err != nil {
		status := http.StatusBadGateway
		if resp != nil && resp.StatusCode >= 400 {
			status = resp.StatusCode
		}
		writeError(w, status, "unavailable", "the den's display did not answer")
		return
	}
	defer up.CloseNow()
	var accept []string
	if p := up.Subprotocol(); p != "" {
		accept = []string{p}
	}
	down, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols: accept, InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return
	}
	defer down.CloseNow()
	up.SetReadLimit(-1)
	down.SetReadLimit(1 << 20)
	client := websocket.NetConn(ctx, down, websocket.MessageBinary)
	server := websocket.NetConn(ctx, up, websocket.MessageBinary)
	defer client.Close()
	defer server.Close()
	if err := viewOnlyRFB(client, server); err != nil && ctx.Err() == nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
		rl.log.Debug("view-only VNC ended", "user", tc.user.ID, "err", err)
	}
}

var errRFB = errors.New("rfb")

// viewOnlyRFB runs the RFB handshake between client and server, then
// copies server output as is and filters client input (RFC 6143).
func viewOnlyRFB(client, server io.ReadWriter) error {
	copyN := func(dst io.Writer, src io.Reader, n int) ([]byte, error) {
		b := make([]byte, n)
		if _, err := io.ReadFull(src, b); err != nil {
			return nil, err
		}
		_, err := dst.Write(b)
		return b, err
	}
	failReason := func() error {
		b, err := copyN(client, server, 4)
		if err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(b)
		if n > 1<<16 {
			return fmt.Errorf("%w: reason too long", errRFB)
		}
		_, err = copyN(client, server, int(n))
		if err == nil {
			err = fmt.Errorf("%w: server refused the connection", errRFB)
		}
		return err
	}

	// ProtocolVersion, both ways.
	if _, err := copyN(client, server, 12); err != nil {
		return err
	}
	cv, err := copyN(server, client, 12)
	if err != nil {
		return err
	}
	var major, minor int
	if _, err := fmt.Sscanf(string(cv), "RFB %03d.%03d\n", &major, &minor); err != nil || major != 3 {
		return fmt.Errorf("%w: client version %q", errRFB, cv)
	}
	if minor != 3 && minor != 7 {
		minor = 8 // 3.8 and the 3.889 of macOS clients behave as 3.8 here
	}

	// Security.
	var secType byte
	if minor == 3 {
		b, err := copyN(client, server, 4)
		if err != nil {
			return err
		}
		t := binary.BigEndian.Uint32(b)
		if t == 0 {
			return failReason()
		}
		if t > 255 {
			return fmt.Errorf("%w: security type %d", errRFB, t)
		}
		secType = byte(t)
	} else {
		nb, err := copyN(client, server, 1)
		if err != nil {
			return err
		}
		if nb[0] == 0 {
			return failReason()
		}
		if _, err := copyN(client, server, int(nb[0])); err != nil {
			return err
		}
		choice, err := copyN(server, client, 1)
		if err != nil {
			return err
		}
		secType = choice[0]
	}
	switch secType {
	case 1: // None
	case 2: // VNC authentication: challenge and response
		if _, err := copyN(client, server, 16); err != nil {
			return err
		}
		if _, err := copyN(server, client, 16); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: security type %d is not supported for view-only access", errRFB, secType)
	}
	if secType == 2 || minor == 8 {
		b, err := copyN(client, server, 4)
		if err != nil {
			return err
		}
		if binary.BigEndian.Uint32(b) != 0 {
			if minor == 8 {
				return failReason()
			}
			return fmt.Errorf("%w: authentication failed", errRFB)
		}
	}

	// ClientInit: always shared, so a viewer cannot disconnect others.
	init := make([]byte, 1)
	if _, err := io.ReadFull(client, init); err != nil {
		return err
	}
	if _, err := server.Write([]byte{1}); err != nil {
		return err
	}

	errc := make(chan error, 2)
	go func() {
		_, err := io.Copy(client, server)
		errc <- err
	}()
	go func() { errc <- filterClientMessages(client, server) }()
	return <-errc
}

// filterClientMessages forwards the client messages a viewer may send and
// drops input. Lengths follow RFC 6143 section 7.5 and the extensions.
func filterClientMessages(client io.Reader, server io.Writer) error {
	hdr := make([]byte, 1)
	buf := make([]byte, 0, 4096)
	read := func(n int) ([]byte, error) {
		buf = buf[:n]
		_, err := io.ReadFull(client, buf)
		return buf, err
	}
	forward := func(msg []byte) error {
		_, err := server.Write(msg)
		return err
	}
	discard := func(n int64) error {
		_, err := io.CopyN(io.Discard, client, n)
		return err
	}
	for {
		if _, err := io.ReadFull(client, hdr); err != nil {
			return err
		}
		switch t := hdr[0]; t {
		case 0: // SetPixelFormat
			b, err := read(19)
			if err != nil {
				return err
			}
			if err := forward(append([]byte{t}, b...)); err != nil {
				return err
			}
		case 2: // SetEncodings
			b, err := read(3)
			if err != nil {
				return err
			}
			n := int(binary.BigEndian.Uint16(b[1:3]))
			msg := append([]byte{t}, b...)
			enc := make([]byte, 4*n)
			if _, err := io.ReadFull(client, enc); err != nil {
				return err
			}
			if err := forward(append(msg, enc...)); err != nil {
				return err
			}
		case 3: // FramebufferUpdateRequest
			b, err := read(9)
			if err != nil {
				return err
			}
			if err := forward(append([]byte{t}, b...)); err != nil {
				return err
			}
		case 4: // KeyEvent: dropped
			if err := discard(7); err != nil {
				return err
			}
		case 5: // PointerEvent: dropped
			if err := discard(5); err != nil {
				return err
			}
		case 6: // ClientCutText: dropped; a negative length is the extended clipboard format
			b, err := read(7)
			if err != nil {
				return err
			}
			n := int32(binary.BigEndian.Uint32(b[3:7]))
			size := int64(n)
			if n < 0 {
				size = -int64(n)
			}
			if err := discard(size); err != nil {
				return err
			}
		case 150: // EnableContinuousUpdates
			b, err := read(9)
			if err != nil {
				return err
			}
			if err := forward(append([]byte{t}, b...)); err != nil {
				return err
			}
		case 248: // QEMU client message: only the extended key event (dropped)
			b, err := read(1)
			if err != nil {
				return err
			}
			if b[0] != 0 {
				return fmt.Errorf("%w: QEMU message %d is not allowed for view-only access", errRFB, b[0])
			}
			if err := discard(10); err != nil {
				return err
			}
		case 251: // SetDesktopSize: dropped
			b, err := read(7)
			if err != nil {
				return err
			}
			if err := discard(int64(b[5]) * 16); err != nil {
				return err
			}
		case 252: // Fence
			b, err := read(8)
			if err != nil {
				return err
			}
			msg := append([]byte{t}, b...)
			n := int(b[7])
			if n > 64 {
				return fmt.Errorf("%w: fence payload too long", errRFB)
			}
			payload := make([]byte, n)
			if _, err := io.ReadFull(client, payload); err != nil {
				return err
			}
			if err := forward(append(msg, payload...)); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: client message %d is not allowed for view-only access", errRFB, t)
		}
	}
}
