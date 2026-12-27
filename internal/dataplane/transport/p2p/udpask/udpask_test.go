package udpask

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

func TestAServerSaysHowItSeesTheSocket(t *testing.T) {
	p := transporttest.SymmetricPeer()
	l, err := udp.New(udp.Options{}).Listen(context.Background(), transport.ListenConfig{Address: "127.0.0.1:0"}, transport.Admission{Peers: transport.NewPeerTable(p.PeerLink)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	s, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	o := New(l.Addr().(*net.UDPAddr).AddrPort(), p.Credential)
	if _, err := s.WriteToUDPAddrPort(o.Question(), o.At()); err != nil {
		t.Fatal(err)
	}
	_ = s.SetReadDeadline(time.Now().Add(10 * time.Second))
	b := make([]byte, 2048)
	n, err := s.Read(b)
	if err != nil {
		t.Fatal(err)
	}
	if seen, ok := o.Answer(b[:n]); !ok || seen != s.LocalAddr().(*net.UDPAddr).AddrPort() {
		t.Errorf("got %v, %v", seen, ok)
	}
	if _, ok := New(o.At(), p.Credential).Answer(b[:n]); ok {
		t.Error("the answer to another's question taken")
	}
}
