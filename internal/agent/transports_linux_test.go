package agent

import (
	"net"
	"os"
	"testing"
	"time"
)

func TestALinkReachesAServerOnTheSameComputer(t *testing.T) {
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab: the links' mark takes root")
	}
	own, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	tried := 0
	for _, a := range own {
		ip := a.(*net.IPNet).IP
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		tried++
		server, err := net.ListenPacket("udp", net.JoinHostPort(ip.String(), "0"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = server.Close() }()
		d := net.Dialer{Control: physicalControl}
		link, err := d.Dial("udp", server.LocalAddr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = link.Close() }()
		b := make([]byte, 16)
		_ = server.SetReadDeadline(time.Now().Add(5 * time.Second))
		_ = link.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := link.Write([]byte("ask")); err != nil {
			t.Fatal(err)
		}
		_, from, err := server.ReadFrom(b)
		if err != nil {
			t.Fatalf("%v: nothing reached the server: %v", ip, err)
		}
		if _, err := server.WriteTo([]byte("answer"), from); err != nil {
			t.Fatal(err)
		}
		if _, err := link.Read(b); err != nil {
			t.Errorf("%v: the answer didn't reach the link: %v", ip, err)
		}
	}
	if tried == 0 {
		t.Fatal("no address to serve on")
	}
}
