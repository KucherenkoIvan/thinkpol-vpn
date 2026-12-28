//go:build linux

package ipc_test

import (
	"bytes"
	"errors"
	"io"
	"net/netip"
	"os"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
)

// pair makes both ends of a socket.
func pair(t *testing.T) (*ipc.Conn, *ipc.Conn) {
	t.Helper()
	ends, err := ipc.NewPair()
	if err != nil {
		t.Fatal(err)
	}
	var conns [2]*ipc.Conn
	for i, f := range ends {
		conns[i], err = ipc.FromFile(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conns[i].Close() })
	}
	return conns[0], conns[1]
}

func TestMessagesKeepTheirBoundaries(t *testing.T) {
	sup, w := pair(t)
	init := ipc.Init{
		Space: "00112233445566778899aabbccddeeff", Interface: "veth0",
		Addrs:    []netip.Prefix{netip.MustParsePrefix("169.254.100.2/30")},
		Gateways: []netip.Addr{netip.MustParseAddr("169.254.100.1")},
		UID:      7, GID: 8,
	}
	m, err := ipc.InitMessage(init)
	if err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte{0xa5}, ipc.MaxMessageSize-1)
	for _, msg := range []ipc.Message{m, {Kind: ipc.KindStop}, {Kind: 200, Payload: big}} {
		if err := sup.Send(msg); err != nil {
			t.Fatal(err)
		}
	}
	got, err := w.Receive()
	if err != nil {
		t.Fatal(err)
	}
	if back, err := ipc.DecodeInit(got); err != nil || back.Space != init.Space || back.UID != 7 || back.Addrs[0] != init.Addrs[0] {
		t.Fatalf("init %+v, %v", back, err)
	}
	if got, err := w.Receive(); err != nil || got.Kind != ipc.KindStop || len(got.Payload) != 0 {
		t.Fatalf("stop: %+v, %v", got, err)
	}
	if got, err := w.Receive(); err != nil || got.Kind != 200 || !bytes.Equal(got.Payload, big) {
		t.Fatalf("largest message: kind %v, %d bytes, %v", got.Kind, len(got.Payload), err)
	}
}

func TestInitCarriesTheProtocolVersion(t *testing.T) {
	sup, w := pair(t)
	if err := sup.Send(ipc.Message{Kind: ipc.KindInit, Payload: []byte(`{"version":999,"space":"x"}`)}); err != nil {
		t.Fatal(err)
	}
	got, err := w.Receive()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ipc.DecodeInit(got); err == nil {
		t.Fatal("a mismatched protocol version was accepted")
	}
}

func TestOversizedMessagesAreRefused(t *testing.T) {
	sup, _ := pair(t)
	if err := sup.Send(ipc.Message{Kind: ipc.KindStop, Payload: make([]byte, ipc.MaxMessageSize)}); err == nil {
		t.Fatal("oversized message sent")
	}
	files := make([]*os.File, ipc.MaxFiles+1)
	for i := range files {
		files[i] = os.Stdin
	}
	if err := sup.Send(ipc.Message{Kind: ipc.KindStop, Files: files}); err == nil {
		t.Fatal("too many files sent")
	}
}

// A descriptor passed over the socket is the same open file at the other
// end: what the stream handoff relies on.
func TestPassesFileDescriptors(t *testing.T) {
	sup, w := pair(t)
	r, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if err := sup.Send(ipc.Message{Kind: ipc.KindStream, Payload: []byte("consumed"), Files: []*os.File{wr}}); err != nil {
		t.Fatal(err)
	}
	_ = wr.Close() // the sender's copy; the receiver's stays open
	got, err := w.Receive()
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Payload) != "consumed" || len(got.Files) != 1 {
		t.Fatalf("got %q with %d files", got.Payload, len(got.Files))
	}
	if _, err := got.Files[0].Write([]byte("through")); err != nil {
		t.Fatal(err)
	}
	got.CloseFiles()
	b, err := io.ReadAll(r)
	if err != nil || string(b) != "through" {
		t.Fatalf("read %q, %v", b, err)
	}
}

// TrySend never blocks: when the worker stops reading the data socket, it
// fills, and further sends drop instead of blocking, counted in Drops.
func TestTrySendDropsWhenFull(t *testing.T) {
	sup, _ := pair(t) // the other end is open and never read
	full := false
	for range 100000 {
		err := sup.TrySend(ipc.Message{Kind: ipc.KindDatagrams, Payload: bytes.Repeat([]byte{1}, 1024)})
		if errors.Is(err, ipc.ErrFull) {
			full = true
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !full {
		t.Fatal("TrySend never reported the buffer full")
	}
}

func TestClosedPeerIsEOF(t *testing.T) {
	sup, w := pair(t)
	_ = sup.Close()
	if _, err := w.Receive(); !errors.Is(err, io.EOF) {
		t.Fatalf("receive after the peer closed: %v, want EOF", err)
	}
}

func TestOnlySeqpacketSockets(t *testing.T) {
	r, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = wr.Close() }()
	if _, err := ipc.FromFile(r); err == nil {
		t.Fatal("a pipe was taken for the socket")
	}
}

func TestDatagramsCrossBothWays(t *testing.T) {
	sup, w := pair(t)
	h := ipc.DatagramHeader{Listener: 3, Remote: netip.MustParseAddrPort("[2001:db8::7]:51820")}
	big := bytes.Repeat([]byte{0x5a}, ipc.MaxDatagramSize)
	var in, out ipc.Datagrams
	in.Add(h, []byte("one"))
	in.Add(h, []byte("two"))
	out.Add(h, big)
	if err := sup.TrySendDatagrams(&in); err != nil {
		t.Fatal(err)
	}
	if err := w.SendDatagrams(&out); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		from *ipc.Conn
		want [][]byte
	}{{w, [][]byte{[]byte("one"), []byte("two")}}, {sup, [][]byte{big}}} {
		m, err := c.from.Receive()
		if err != nil || m.Kind != ipc.KindDatagrams {
			t.Fatalf("%v, %v", m.Kind, err)
		}
		if err := ipc.EachRun(m.Payload, func(got ipc.DatagramHeader, ds [][]byte) {
			if got != h || !slices.EqualFunc(ds, c.want, bytes.Equal) {
				t.Errorf("got %+v, %d datagrams", got, len(ds))
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTrySendDatagramsDropsWhenFull(t *testing.T) {
	sup, _ := pair(t)
	var m ipc.Datagrams
	m.Add(ipc.DatagramHeader{Listener: 1, Remote: netip.MustParseAddrPort("192.0.2.1:1")}, make([]byte, 1400))
	for range 100000 {
		err := sup.TrySendDatagrams(&m)
		if errors.Is(err, ipc.ErrFull) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("TrySendDatagrams never reported the buffer full")
}

// A peer that stops reading holds SendTimeout up for its deadline only.
func TestSendTimeoutGivesUp(t *testing.T) {
	sup, _ := pair(t) // the worker's end is open but never read
	m := ipc.Message{Kind: ipc.KindConfig, Payload: make([]byte, 60<<10)}
	start := time.Now()
	for range 1000 {
		if err := sup.SendTimeout(m, 200*time.Millisecond); err != nil {
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("gave up with %v", err)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("gave up after %v", d)
			}
			// The deadline doesn't outlive the call.
			if err := sup.TrySend(ipc.Message{Kind: ipc.KindStop}); err != nil && !errors.Is(err, ipc.ErrFull) {
				t.Fatalf("after a timeout: %v", err)
			}
			return
		}
	}
	t.Fatal("a peer that never reads took 60 MB")
}

func TestPairsHaveLargeBuffers(t *testing.T) {
	ends, err := ipc.NewPair()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range ends {
		for _, o := range []int{unix.SO_SNDBUF, unix.SO_RCVBUF} {
			// The kernel reports twice what was set.
			if n, err := unix.GetsockoptInt(int(f.Fd()), unix.SOL_SOCKET, o); err != nil || n < ipc.SocketBuffer {
				t.Errorf("buffer option %d: %d, %v", o, n, err)
			}
		}
		_ = f.Close()
	}
}

// A peer that closes with messages unread is gone, as one that read them.
func TestClosedPeerWithUnreadMessagesIsEOF(t *testing.T) {
	sup, w := pair(t)
	if err := sup.Send(ipc.Message{Kind: ipc.KindConfig, Payload: []byte("never read")}); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	if _, err := sup.Receive(); !errors.Is(err, io.EOF) {
		t.Fatalf("receive after the peer closed unread: %v, want EOF", err)
	}
}

// What a gate taken over sends ends neither the connection nor its reader: messages
// after the malformed ones still come.
func TestEachSkipsWhatIsMalformed(t *testing.T) {
	ends, err := ipc.NewPair()
	if err != nil {
		t.Fatal(err)
	}
	reader, err := ipc.FromFile(ends[1])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	raw := int(ends[0].Fd())
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = null.Close() }()
	fds := slices.Repeat([]int{int(null.Fd())}, ipc.MaxFiles+20)
	for _, m := range []struct{ b, oob []byte }{
		{b: make([]byte, ipc.MaxMessageSize+1)},
		{b: []byte{1}, oob: unix.UnixRights(fds...)},
		{b: []byte{byte(ipc.KindCounters)}},
	} {
		if err := unix.Sendmsg(raw, m.b, m.oob, nil, 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range ends {
		_ = f.Close()
	}
	var got []ipc.Kind
	reader.Each(func(m ipc.Message) { got = append(got, m.Kind) })
	if !slices.Equal(got, []ipc.Kind{ipc.KindCounters}) {
		t.Fatalf("got %v, want the one well-formed message", got)
	}
}

// The side that only sends can't be given a descriptor, and still sends.
func TestSendOnly(t *testing.T) {
	from, to := pair(t)
	if err := from.SendOnly(); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = r.Close(), w.Close() }()
	if err := to.TrySend(ipc.Message{Kind: ipc.KindMap, Files: []*os.File{r}}); !errors.Is(err, unix.EPIPE) {
		t.Errorf("a file came the other way: %v", err)
	}
	if err := from.Send(ipc.Message{Kind: ipc.KindStop}); err != nil {
		t.Fatal(err)
	}
	if m, err := to.Receive(); err != nil || m.Kind != ipc.KindStop {
		t.Fatalf("%v, %v", m.Kind, err)
	}
}
