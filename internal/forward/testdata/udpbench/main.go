//go:build bench

// Command udpbench measures a UDP forward: modes echo (in the den), flood and rtt.
// Build: go build -tags bench -o udpbench ./internal/forward/testdata/udpbench
package main

import (
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"slices"
	"sync/atomic"
	"time"
)

const maxDatagram = 65507

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:5353", "echo: address to listen on")
	to := fs.String("to", "127.0.0.1:15353", "flood, rtt: address of the forward")
	size := fs.Int("size", 1200, "datagram size in bytes (at least 8)")
	dur := fs.Duration("dur", 10*time.Second, "flood: how long to send")
	n := fs.Int("n", 1000, "rtt: number of round trips")
	wait := fs.Duration("wait", 2*time.Second, "flood: wait for late echoes; rtt: timeout of one round trip")
	pps := fs.Int("pps", 0, "flood: datagrams per second (0: as fast as it can)")
	_ = fs.Parse(os.Args[2:])
	if *size < 8 || *size > maxDatagram {
		fail(fmt.Errorf("size must be 8 to %d", maxDatagram))
	}
	var err error
	switch os.Args[1] {
	case "echo":
		err = echo(*listen)
	case "flood":
		err = flood(*to, *size, *pps, *dur, *wait)
	case "rtt":
		err = rtt(*to, *size, *n, *wait)
	default:
		usage()
	}
	if err != nil {
		fail(err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: udpbench echo|flood|rtt [flags]")
	os.Exit(2)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "udpbench:", err)
	os.Exit(1)
}

// echo sends every datagram back to its source.
func echo(addr string) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	buf := make([]byte, maxDatagram)
	for {
		n, src, err := pc.ReadFrom(buf)
		if err != nil {
			return err
		}
		if _, err := pc.WriteTo(buf[:n], src); err != nil {
			return err
		}
	}
}

// probe sends one datagram until an echo comes back, every second, for 30 s.
// It returns the time from the first send to the echo.
func probe(c *net.UDPConn) (time.Duration, error) {
	start := time.Now()
	buf := make([]byte, maxDatagram)
	msg := []byte("udpbench-probe")
	for time.Since(start) < 30*time.Second {
		if _, err := c.Write(msg); err != nil {
			return 0, err
		}
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		n, err := c.Read(buf)
		if err == nil && string(buf[:n]) == string(msg) {
			return time.Since(start), nil
		}
		if err != nil && !isTimeout(err) {
			return 0, err
		}
	}
	return 0, errors.New("no echo of the probe in 30 s")
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func dial(to string) (*net.UDPConn, time.Duration, error) {
	addr, err := net.ResolveUDPAddr("udp", to)
	if err != nil {
		return nil, 0, err
	}
	c, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		return nil, 0, err
	}
	_ = c.SetReadBuffer(8 << 20)
	_ = c.SetWriteBuffer(8 << 20)
	start, err := probe(c)
	if err != nil {
		c.Close()
		return nil, 0, err
	}
	return c, start, nil
}

// flood sends datagrams of size for dur, at pps or as fast as it can, and counts echoes.
func flood(to string, size, pps int, dur, wait time.Duration) error {
	c, start, err := dial(to)
	if err != nil {
		return err
	}
	defer c.Close()
	var received atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, maxDatagram)
		for {
			n, err := c.Read(buf)
			if err != nil {
				return
			}
			if n == size {
				received.Add(1)
			}
		}
	}()
	_ = c.SetReadDeadline(time.Time{})
	msg := make([]byte, size)
	var sent, sendErrs int64
	begin := time.Now()
	for time.Since(begin) < dur {
		if pps > 0 {
			if ahead := time.Until(begin.Add(time.Duration(sent) * time.Second / time.Duration(pps))); ahead > time.Millisecond {
				time.Sleep(ahead)
			}
		}
		binary.BigEndian.PutUint64(msg, uint64(sent))
		if _, err := c.Write(msg); err != nil {
			sendErrs++ // ENOBUFS or ECONNREFUSED: the datagram is gone
			continue
		}
		sent++
	}
	elapsed := time.Since(begin)
	time.Sleep(wait)
	_ = c.SetReadDeadline(time.Now())
	<-done
	recv := received.Load()
	secs := elapsed.Seconds()
	fmt.Printf("flow_start_ms=%.1f size=%d pps=%d dur_s=%.2f sent=%d send_errors=%d received=%d drops=%d sent_per_s=%.0f received_per_s=%.0f received_MBps=%.2f\n",
		ms(start), size, pps, secs, sent, sendErrs, recv, sent-recv,
		float64(sent)/secs, float64(recv)/secs, float64(recv)*float64(size)/secs/1e6)
	return nil
}

// rtt does n sequential round trips and prints the percentiles.
func rtt(to string, size, n int, timeout time.Duration) error {
	c, start, err := dial(to)
	if err != nil {
		return err
	}
	defer c.Close()
	msg := make([]byte, size)
	buf := make([]byte, maxDatagram)
	times := make([]time.Duration, 0, n)
	lost := 0
	for i := range n {
		binary.BigEndian.PutUint64(msg, uint64(i))
		t := time.Now()
		if _, err := c.Write(msg); err != nil {
			return err
		}
		_ = c.SetReadDeadline(t.Add(timeout))
		for {
			m, err := c.Read(buf)
			if err != nil {
				if isTimeout(err) {
					lost++
					break
				}
				return err
			}
			if m == size && binary.BigEndian.Uint64(buf) == uint64(i) {
				times = append(times, time.Since(t))
				break
			}
		}
	}
	if len(times) == 0 {
		return errors.New("no round trip came back")
	}
	slices.Sort(times)
	pct := func(p float64) time.Duration { return times[min(len(times)-1, int(p*float64(len(times))))] }
	fmt.Printf("flow_start_ms=%.1f size=%d n=%d lost=%d p50_ms=%.3f p90_ms=%.3f p99_ms=%.3f max_ms=%.3f\n",
		ms(start), size, n, lost, ms(pct(0.50)), ms(pct(0.90)), ms(pct(0.99)), ms(times[len(times)-1]))
	return nil
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
