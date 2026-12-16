// Package recording records the display of desktop dens: a VNC (RFB)
// client that keeps the framebuffer, the ffmpeg arguments of the encoder,
// a writer that keeps MP4 files playable, the folder and file name rules,
// and the recordings that a local hub writes on the user's machine.
package recording

import (
	"bufio"
	"context"
	"crypto/des"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// RFB encodings the client asks for.
const (
	encRaw         = 0
	encCopyRect    = 1
	encDesktopSize = -223
)

// maxSide limits the framebuffer size a server may announce.
const maxSide = 16384

// Screen is a VNC client that keeps a copy of the remote framebuffer in
// bgr0 pixels (4 bytes: blue, green, red, unused).
type Screen struct {
	conn net.Conn
	br   *bufio.Reader

	mu      sync.Mutex
	w, h    int
	fb      []byte
	changed bool
	updates int // framebuffer updates received
}

// Connect does the RFB handshake on conn (VNC authentication with password,
// or none) and asks for the full screen. It shares the server with other
// clients, so a user who watches the display is not disconnected.
func Connect(conn net.Conn, password string) (*Screen, error) {
	s := &Screen{conn: conn, br: bufio.NewReaderSize(conn, 1<<16)}
	if err := s.handshake(password); err != nil {
		return nil, err
	}
	return s, nil
}

// Size is the framebuffer size in pixels.
func (s *Screen) Size() (w, h int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w, s.h
}

// Close closes the connection; Run returns.
func (s *Screen) Close() error { return s.conn.Close() }

func (s *Screen) handshake(password string) error {
	_ = s.conn.SetDeadline(time.Now().Add(30 * time.Second))
	defer s.conn.SetDeadline(time.Time{})
	var ver [12]byte
	if _, err := io.ReadFull(s.br, ver[:]); err != nil {
		return fmt.Errorf("vnc: read version: %w", err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(string(ver[:]), "RFB %03d.%03d\n", &major, &minor); err != nil || major != 3 {
		return fmt.Errorf("vnc: unknown protocol %q", ver[:])
	}
	if minor >= 8 {
		minor = 8
	} else if minor >= 7 {
		minor = 7
	} else {
		minor = 3
	}
	if _, err := fmt.Fprintf(s.conn, "RFB 003.%03d\n", minor); err != nil {
		return err
	}
	var secType uint32
	if minor == 3 {
		if err := binary.Read(s.br, binary.BigEndian, &secType); err != nil {
			return err
		}
		if secType == 0 {
			return s.reason("vnc: connection refused")
		}
	} else {
		n, err := s.br.ReadByte()
		if err != nil {
			return err
		}
		if n == 0 {
			return s.reason("vnc: connection refused")
		}
		types := make([]byte, n)
		if _, err := io.ReadFull(s.br, types); err != nil {
			return err
		}
		for _, t := range types {
			if t == 2 && password != "" || t == 1 && secType == 0 {
				secType = uint32(t)
			}
		}
		if secType == 0 {
			return fmt.Errorf("vnc: no supported security type in %v", types)
		}
		if _, err := s.conn.Write([]byte{byte(secType)}); err != nil {
			return err
		}
	}
	if secType == 2 {
		var challenge [16]byte
		if _, err := io.ReadFull(s.br, challenge[:]); err != nil {
			return err
		}
		resp, err := vncAuth(password, challenge)
		if err != nil {
			return err
		}
		if _, err := s.conn.Write(resp[:]); err != nil {
			return err
		}
	}
	if secType == 2 || minor == 8 {
		var result uint32
		if err := binary.Read(s.br, binary.BigEndian, &result); err != nil {
			return err
		}
		if result != 0 {
			if minor == 8 {
				return s.reason("vnc: authentication failed")
			}
			return errors.New("vnc: authentication failed")
		}
	}
	// ClientInit: shared.
	if _, err := s.conn.Write([]byte{1}); err != nil {
		return err
	}
	var init struct {
		W, H uint16
		PF   [16]byte
		N    uint32
	}
	if err := binary.Read(s.br, binary.BigEndian, &init); err != nil {
		return fmt.Errorf("vnc: read server init: %w", err)
	}
	if init.N > 1<<16 {
		return errors.New("vnc: bad server name")
	}
	if _, err := s.br.Discard(int(init.N)); err != nil {
		return err
	}
	if err := s.resize(int(init.W), int(init.H)); err != nil {
		return err
	}
	// SetPixelFormat: 32 bpp, depth 24, little endian, true colour, red at
	// bit 16, green at 8, blue at 0: bytes in memory are b, g, r, 0.
	pf := []byte{0, 0, 0, 0, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0}
	if _, err := s.conn.Write(pf); err != nil {
		return err
	}
	encs := []int32{encCopyRect, encRaw, encDesktopSize}
	msg := make([]byte, 4+4*len(encs))
	msg[0] = 2
	binary.BigEndian.PutUint16(msg[2:], uint16(len(encs)))
	for i, e := range encs {
		binary.BigEndian.PutUint32(msg[4+4*i:], uint32(e))
	}
	if _, err := s.conn.Write(msg); err != nil {
		return err
	}
	return s.request(false)
}

func (s *Screen) reason(prefix string) error {
	var n uint32
	if err := binary.Read(s.br, binary.BigEndian, &n); err != nil || n > 4096 {
		return errors.New(prefix)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(s.br, b); err != nil {
		return errors.New(prefix)
	}
	return fmt.Errorf("%s: %s", prefix, b)
}

// vncAuth encrypts the challenge with DES, the key being the password with
// the bits of each byte reversed (RFB 7.2.2).
func vncAuth(password string, challenge [16]byte) ([16]byte, error) {
	var key [8]byte
	copy(key[:], password)
	for i, b := range key {
		var r byte
		for j := range 8 {
			if b&(1<<j) != 0 {
				r |= 1 << (7 - j)
			}
		}
		key[i] = r
	}
	var out [16]byte
	c, err := des.NewCipher(key[:])
	if err != nil {
		return out, err
	}
	c.Encrypt(out[:8], challenge[:8])
	c.Encrypt(out[8:], challenge[8:])
	return out, nil
}

func (s *Screen) resize(w, h int) error {
	if w <= 0 || h <= 0 || w > maxSide || h > maxSide {
		return fmt.Errorf("vnc: bad framebuffer size %dx%d", w, h)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if w == s.w && h == s.h {
		return nil
	}
	fb := make([]byte, w*h*4)
	// Keep what overlaps, so a resize does not flash black.
	for y := range min(h, s.h) {
		copy(fb[y*w*4:y*w*4+min(w, s.w)*4], s.fb[y*s.w*4:])
	}
	s.w, s.h, s.fb, s.changed = w, h, fb, true
	return nil
}

func (s *Screen) request(incremental bool) error {
	s.mu.Lock()
	w, h := s.w, s.h
	s.mu.Unlock()
	msg := []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	if incremental {
		msg[1] = 1
	}
	binary.BigEndian.PutUint16(msg[6:], uint16(w))
	binary.BigEndian.PutUint16(msg[8:], uint16(h))
	_, err := s.conn.Write(msg)
	return err
}

// Run reads server messages until ctx ends or the connection fails. After
// each framebuffer update it asks for the next one, at most every interval.
func (s *Screen) Run(ctx context.Context, interval time.Duration) error {
	stop := context.AfterFunc(ctx, func() { s.conn.SetReadDeadline(time.Now()) })
	defer stop()
	var last time.Time
	for {
		t, err := s.br.ReadByte()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("vnc: %w", err)
		}
		switch t {
		case 0:
			if err := s.update(); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}
			if wait := interval - time.Since(last); wait > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(wait):
				}
			}
			last = time.Now()
			if err := s.request(true); err != nil {
				return fmt.Errorf("vnc: %w", err)
			}
		case 1: // SetColourMapEntries: not used with true colour
			var hdr [5]byte
			if _, err := io.ReadFull(s.br, hdr[:]); err != nil {
				return err
			}
			if _, err := s.br.Discard(6 * int(binary.BigEndian.Uint16(hdr[3:]))); err != nil {
				return err
			}
		case 2: // Bell
		case 3: // ServerCutText
			var hdr [7]byte
			if _, err := io.ReadFull(s.br, hdr[:]); err != nil {
				return err
			}
			n := binary.BigEndian.Uint32(hdr[3:])
			if _, err := io.CopyN(io.Discard, s.br, int64(n)); err != nil {
				return err
			}
		default:
			return fmt.Errorf("vnc: unknown server message %d", t)
		}
	}
}

func (s *Screen) update() error {
	var hdr [3]byte
	if _, err := io.ReadFull(s.br, hdr[:]); err != nil {
		return err
	}
	n := int(binary.BigEndian.Uint16(hdr[1:]))
	for range n {
		var r struct {
			X, Y, W, H uint16
			Enc        int32
		}
		if err := binary.Read(s.br, binary.BigEndian, &r); err != nil {
			return err
		}
		x, y, w, h := int(r.X), int(r.Y), int(r.W), int(r.H)
		switch r.Enc {
		case encRaw:
			if err := s.raw(x, y, w, h); err != nil {
				return err
			}
		case encCopyRect:
			var src [4]byte
			if _, err := io.ReadFull(s.br, src[:]); err != nil {
				return err
			}
			s.copyRect(int(binary.BigEndian.Uint16(src[:])), int(binary.BigEndian.Uint16(src[2:])), x, y, w, h)
		case encDesktopSize:
			if err := s.resize(w, h); err != nil {
				return err
			}
		default:
			return fmt.Errorf("vnc: unexpected encoding %d", r.Enc)
		}
	}
	s.mu.Lock()
	s.changed = true
	s.updates++
	s.mu.Unlock()
	return nil
}

// raw reads w*h pixels into the framebuffer. Pixels outside it are dropped.
func (s *Screen) raw(x, y, w, h int) error {
	row := make([]byte, w*4)
	for j := range h {
		if _, err := io.ReadFull(s.br, row); err != nil {
			return err
		}
		s.mu.Lock()
		if yy := y + j; yy < s.h && x < s.w {
			n := min(w, s.w-x) * 4
			copy(s.fb[(yy*s.w+x)*4:], row[:n])
		}
		s.mu.Unlock()
	}
	return nil
}

func (s *Screen) copyRect(sx, sy, x, y, w, h int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sx+w > s.w || x+w > s.w || sy+h > s.h || y+h > s.h {
		return
	}
	rows := make([][]byte, h)
	for j := range h {
		o := ((sy+j)*s.w + sx) * 4
		rows[j] = append([]byte(nil), s.fb[o:o+w*4]...)
	}
	for j := range h {
		copy(s.fb[((y+j)*s.w+x)*4:], rows[j])
	}
}

// Frame copies the framebuffer into dst, a w*h*4 buffer, cropped or padded
// with black when the screen has another size now. It reports whether the
// screen changed since the last Frame and how many updates came so far.
func (s *Screen) Frame(dst []byte, w, h int) (changed bool, updates int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed, s.changed = s.changed, false
	if !changed {
		return false, s.updates
	}
	if w == s.w && h == s.h {
		copy(dst, s.fb)
		return true, s.updates
	}
	clear(dst)
	cw := min(w, s.w) * 4
	for y := range min(h, s.h) {
		copy(dst[y*w*4:y*w*4+cw], s.fb[y*s.w*4:])
	}
	return true, s.updates
}
