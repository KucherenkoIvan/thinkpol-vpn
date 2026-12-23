//go:build lab

package lab_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestAStrangerGetsTheSitesAnswer: whatever someone who isn't a member
// sends a reality server's port, the server answers and ends the connection
// as the camouflage site itself does: random bytes, plain HTTP, TLS hellos
// (also followed by ChangeCipherSpec records, which servers tolerate
// differently), and what a member sent earlier, replayed.
func TestAStrangerGetsTheSitesAnswer(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, camouflageTopology.WithCleanLinks(
		"what comes after the site closed makes it reset instead: a lost packet would tell the two servers apart"))
	router, dev, server := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1)
	site := lab.StartCamouflage(t, l)[0]
	space := newM0Space(t, router, server)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+site.Addr().String())
	envelope, version := space.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	srv := startUp(t, server)
	waitStatusFor(t, server, 90*time.Second, nil, mapApplied(version))
	waitLog(t, srv, workerApplied(version))

	// The member connects, seen from the router, and goes.
	c := router.Capture(t, "outbound and tcp port 443")
	member := startUp(t, dev)
	waitStatusFor(t, dev, 90*time.Second, nil, tunnelRunning, activeLink("reality"))
	s4, _ := space.overlay(1)
	ping(t, dev, s4)
	_ = member.Stop()
	server4 := server.IPv4(lab.NetServers)
	sent := tcpStreams(complete(t, c), dev.IPv4(lab.NetDevices), server4)
	i := slices.IndexFunc(sent, func(s tcpStream) bool { return len(s.data) > 5 })
	if i < 0 {
		t.Fatal("the member's connection isn't in the capture")
	}
	stream := sent[i].data
	memberHello := stream[:5+int(binary.BigEndian.Uint16(stream[3:]))]
	if len(stream) == len(memberHello) {
		t.Fatal("the member sent nothing after its hello")
	}

	const replay = "the member's hello and what followed"
	hello := clientHello(t, lab.CamouflageName)
	probes := map[string][]byte{
		"plain HTTP":               []byte("GET / HTTP/1.1\r\nHost: " + lab.CamouflageName + "\r\n\r\n"),
		"a hello":                  hello,
		"a hello for another name": clientHello(t, "elsewhere.example.net"),
		"the member's hello":       memberHello,
		replay:                     stream,
	}
	for _, n := range []int{1, 32, 33} {
		probes[fmt.Sprintf("a hello and %d ChangeCipherSpecs", n)] = append(bytes.Clone(hello), bytes.Repeat([]byte{20, 3, 3, 0, 1, 1}, n)...)
	}
	for _, n := range []int{3, 16, 49, 221, 1000} {
		b := make([]byte, n)
		_, _ = rand.Read(b)
		probes[fmt.Sprintf("%d random bytes", n)] = b
	}
	addrs := []netip.AddrPort{site, netip.AddrPortFrom(server4, 443), netip.AddrPortFrom(server.IPv6(lab.NetServers), 443)}
	for name, payload := range probes {
		t.Run(name, func(t *testing.T) {
			got := make([]string, len(addrs))
			for i, a := range addrs {
				got[i] = probe(t, router, dev, a, payload)
				if name == replay { // the site itself does either, by how much it had read when it closed
					got[i] = strings.Replace(got[i], ", then reset", ", then closed", 1)
				}
			}
			t.Logf("the site: %s", got[0])
			for i, a := range addrs[1:] {
				if got[i+1] != got[0] {
					t.Errorf("the server at %s: %s\nthe site: %s", a, got[i+1], got[0])
				}
			}
		})
	}
}

// probe sends payload to addr from dev on a connection of its own, and says
// what came back and how the connection ended, read from the router: a
// server that sends nothing more for 3 s left it open.
func probe(t *testing.T, router, dev *lab.Node, addr netip.AddrPort, payload []byte) string {
	t.Helper()
	from := dev.IPv4(lab.NetDevices)
	if addr.Addr().Is6() {
		from = dev.IPv6(lab.NetDevices)
	}
	dev.WriteFile(t, "/tmp/probe", payload)
	c := router.Capture(t, fmt.Sprintf("outbound and tcp and host %s and host %s", from, addr.Addr()))
	_, _ = execResult(dev, time.Minute, "sh", "-c", fmt.Sprintf("nc -w 3 %s %d < /tmp/probe > /dev/null", addr.Addr(), addr.Port()))
	packets := complete(t, c)
	streams := tcpStreams(packets, addr.Addr(), from)
	if len(streams) != 1 {
		t.Fatalf("%d connections to %s in the capture, want 1", len(streams), addr)
	}
	end := "left open"
	for _, p := range packets {
		flags := tcpHeader(p)[13]
		if flags&(tcpFIN|tcpRST) == 0 {
			continue
		}
		if p.Src == addr.Addr() {
			end = map[bool]string{true: "reset", false: "closed"}[flags&tcpRST != 0]
		}
		break
	}
	return answer(streams[0].data) + ", then " + end
}

// answer describes what a server sent, without what differs between two
// connections to one server.
func answer(b []byte) string {
	switch {
	case len(b) == 0:
		return "nothing"
	case len(b) > 5 && b[0] == 22 && b[5] == 2:
		return fmt.Sprintf("a server hello (%s) in records of types %d", serverHello(b[5:]), recordTypes(b))
	case len(b) >= 7 && b[0] == 21:
		return fmt.Sprintf("% x", b[:7])
	}
	line, _, _ := strings.Cut(string(b), "\r\n")
	return fmt.Sprintf("%q", line)
}

// serverHello lists a ServerHello's version, cipher suite and extensions,
// in order, each with its value but the key share's key.
func serverHello(m []byte) string {
	if len(m) < 39 || len(m) < 39+int(m[38])+5 {
		return "cut short"
	}
	m = append(m[4:6:6], m[39+int(m[38]):]...) // without the header, the random and the session id
	var out strings.Builder
	fmt.Fprintf(&out, "version %x, cipher %x, extensions", m[:2], m[2:4])
	ext := m[7:]
	ext = ext[:min(len(ext), int(binary.BigEndian.Uint16(m[5:])))]
	for len(ext) >= 4 {
		typ, n := binary.BigEndian.Uint16(ext), min(int(binary.BigEndian.Uint16(ext[2:])), len(ext)-4)
		value := ext[4 : 4+n]
		if typ == 51 { // the key share: its group only
			value = value[:min(2, n)]
		}
		fmt.Fprintf(&out, " %d(%d)=%x", typ, n, value)
		ext = ext[4+n:]
	}
	return out.String()
}

// recordTypes are the content types of a stream's TLS records.
func recordTypes(b []byte) (types []byte) {
	for len(b) >= 5 {
		types = append(types, b[0])
		b = b[min(len(b), 5+int(binary.BigEndian.Uint16(b[3:]))):]
	}
	return types
}

// clientHello is a TLS client's first record for a site called name.
func clientHello(t *testing.T, name string) []byte {
	t.Helper()
	ours, theirs := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = tls.Client(ours, &tls.Config{ServerName: name, NextProtos: []string{"h2", "http/1.1"}}).HandshakeContext(ctx)
	}()
	buf := make([]byte, 1<<14)
	n, err := theirs.Read(buf)
	cancel()
	_ = theirs.Close()
	<-done
	if err != nil {
		t.Fatal(err)
	}
	return buf[:n]
}
