package transport_test

import (
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// sendBuffered is c's bytes in its send buffer (TCP_CONNECTION_INFO's
// tcpi_snd_sbbytes): sent and unacknowledged, and not yet sent.
func sendBuffered(t *testing.T, c net.Conn) int {
	t.Helper()
	rc, err := c.(syscall.Conn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var info *unix.TCPConnectionInfo
	var gerr error
	if err := rc.Control(func(fd uintptr) {
		info, gerr = unix.GetsockoptTCPConnectionInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
	}); err != nil || gerr != nil {
		t.Fatalf("TCP_CONNECTION_INFO: %v %v", err, gerr)
	}
	return int(info.Snd_sbbytes)
}

// buffered writes as fast as it can into a loopback TCP connection
// whose reader takes 64 KiB every 10 ms, with TCP_NOTSENT_LOWAT set to
// bound (0: the kernel's own), and returns the most and the mean bytes
// the writer's send buffer held over the second after the first. On
// loopback an ack comes at once, so what the buffer holds is what the
// reader's window keeps unsent.
func buffered(t *testing.T, bound int) (most, mean int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	w, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	r, ok := <-accepted
	if !ok {
		t.Fatal("accept failed")
	}
	defer func() { _ = r.Close() }()
	if _, err := transport.SetTCPNotSentLowat(w, bound); err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 64<<10)
		for {
			if _, err := io.ReadFull(r, buf); err != nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	go func() {
		buf := make([]byte, 16<<10)
		for {
			if _, err := w.Write(buf); err != nil {
				return
			}
		}
	}()
	time.Sleep(time.Second)
	sum, n := 0, 0
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		b := sendBuffered(t, w)
		most, sum, n = max(most, b), sum+b, n+1
	}
	return most, sum / n
}

// TestTCPNotSentLowatOnDarwin measures, with THINKPOL_LAB_TP305_MEASURE=1,
// what TCP_NOTSENT_LOWAT does to a Go writer on macOS: a writer
// outpacing its loopback reader, the kernel's own bound against 16 KiB,
// the send buffer's bytes to the log. Measured on a Mac (TP-305, six
// runs): with 16 KiB set the buffer held at most 425–507 KB (a mean of
// 282–481 KB in the three runs that took it), against 507–737 KB, all of
// it, without. xnu checks the bound when the socket polls writable, not
// in the write itself, and Go writes until the socket refuses: the bound
// only makes the writer wait for the buffer to drain below it before it
// fills the buffer again. Loopback only: no path's round trip.
func TestTCPNotSentLowatOnDarwin(t *testing.T) {
	if os.Getenv("THINKPOL_LAB_TP305_MEASURE") == "" {
		t.Skip("a measurement: THINKPOL_LAB_TP305_MEASURE=1 runs it")
	}
	offMost, offMean := buffered(t, 0)
	onMost, onMean := buffered(t, 16<<10)
	t.Logf("bytes in the send buffer over a second: the kernel's own bound at most %d (mean %d), 16 KiB at most %d (mean %d)", offMost, offMean, onMost, onMean)
}
