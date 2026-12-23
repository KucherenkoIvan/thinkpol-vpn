package reality

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

func closedState(c *net.TCPConn) (bool, string) {
	rc, _ := c.SyscallConn()
	var info *unix.TCPInfo
	_ = rc.Control(func(fd uintptr) { info, _ = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO) })
	if info.State != 7 {
		return false, fmt.Sprintf("state %d", info.State)
	}
	var e int
	_ = rc.Control(func(fd uintptr) { e, _ = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_ERROR) })
	return true, syscall.Errno(e).Error()
}

// stopped: what a prober that stopped reading sees, write by write.
func stopped(address string, first []byte, large bool, readFirst int) string {
	d := net.Dialer{Control: func(_, _ string, rc syscall.RawConn) error {
		return rc.Control(func(fd uintptr) { _ = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF, 2048) })
	}}
	nc, err := d.Dial("tcp", address)
	if err != nil {
		return err.Error()
	}
	c := nc.(*net.TCPConn)
	defer func() { _ = c.Close() }()
	if large {
		tc := tls.Client(c, &tls.Config{ServerName: labSiteName, InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
		_, _ = tc.Write([]byte("GET /tp353big HTTP/1.1\r\nHost: " + labSiteName + "\r\nConnection: close\r\n\r\n"))
		_, _ = io.CopyN(io.Discard, tc, int64(readFirst))
	} else {
		_, _ = c.Write(first)
	}
	time.Sleep(400 * time.Millisecond)
	if ok, e := closedState(c); ok {
		return "reset before any write: " + e
	}
	for i := range 4 {
		if _, err := c.Write([]byte("xxxxxxxxxxxxxxxx")); err != nil {
			return fmt.Sprintf("write %d fails: %v", i+1, err)
		}
		time.Sleep(200 * time.Millisecond)
		if ok, e := closedState(c); ok {
			return fmt.Sprintf("reset by write %d: %s", i+1, e)
		}
	}
	return "4 writes, no reset"
}

func TestTP353Stopped(t *testing.T) {
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	const size = 6 << 20
	_ = os.WriteFile("/var/www/html/tp353big", make([]byte, size), 0o644)
	site := startLabSite(t)
	k := newKeys(t)
	settings := mustMarshal(t, &transportv1.RealityListenSettings{PrivateKey: k.private, Target: site, ServerNames: []string{labSiteName}})
	l, err := New(Options{}).Listen(context.Background(), transport.ListenConfig{Address: "127.0.0.1:0", Settings: settings}, transport.Admission{Peers: transport.NewPeerTable()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	type sc struct {
		name  string
		large bool
		read  int
		first []byte
	}
	scs := []sc{{"plain text", false, 0, probesAfterTheFIN()["text"]}, {"tls junk", false, 0, probesAfterTheFIN()["tls record"]}}
	for _, left := range []int{8, 450} {
		scs = append(scs, sc{fmt.Sprintf("large, %d KB left", left), true, size - left<<10, nil})
	}
	for _, s := range scs {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			for name, a := range map[string]string{"site  ": site, "server": l.Addr().String()} {
				got := map[string]int{}
				out := make(chan string)
				for range 10 {
					go func() {
						for range 20 {
							out <- stopped(a, s.first, s.large, s.read)
						}
					}()
				}
				for range 200 {
					got[<-out]++
				}
				t.Logf("%s, %s: %v", s.name, name, got)
			}
		})
	}
}

// The suspected order with real sockets: the target answered, closed and
// was reset by what the client sent, and the client → target direction
// writes before the other one passed anything on.
func TestTP353Order(t *testing.T) {
	got := map[string]int{}
	for range 200 {
		clientEnd, client := tcpPair(t)
		target, site := tcpPair(t)
		_, _ = site.Write([]byte("answer"))
		_ = site.Close()
		_, _ = target.Write([]byte("x"))
		time.Sleep(2 * time.Millisecond)
		_, _ = client.Write([]byte("more"))
		m := newPair(clientEnd, target, time.Second, time.Minute)
		m.state = spliced
		go func() { defer close(m.fromTarget); m.toClient(nil, nil) }()
		go m.splice(nil)
		_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
		b, err := io.ReadAll(client)
		got[fmt.Sprintf("%q %v", b, err != nil)]++
	}
	t.Logf("read whole, error at the end: %v", got)
}
