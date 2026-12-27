package agent

import (
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vishvananda/netns"
)

// A server in a container on this computer: its published address is the computer's
// own, and the packets' destination is rewritten to the container's.
func TestALinkReachesAContainerOnTheSameComputer(t *testing.T) {
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	sh := func(script string) {
		t.Helper()
		if out, err := exec.Command("sh", "-ec", script).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	for _, name := range []string{"tp399-host", "tp399-server"} {
		t.Cleanup(func() { _ = exec.Command("ip", "netns", "del", name).Run() })
	}
	sh(`ip netns add tp399-host
ip netns add tp399-server
host="ip -n tp399-host" server="ip -n tp399-server"
$host link set lo up
$host link add eth9 type dummy
$host link set eth9 up
$host addr add 192.0.2.10/24 dev eth9
$host route add default via 192.0.2.1
$host link add bridge9 type veth peer name eth0 netns tp399-server
$host link set bridge9 up
$host addr add 198.51.100.1/24 dev bridge9
$server link set eth0 up
$server addr add 198.51.100.2/24 dev eth0
$server route add default via 198.51.100.1
ip netns exec tp399-host nft -f - <<EOF
table ip published {
	chain output {
		type nat hook output priority -100
		ip daddr 192.0.2.10 meta l4proto { tcp, udp } th dport 8444 dnat to 198.51.100.2
	}
}
EOF`)

	in := func(name string, do func()) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			runtime.LockOSThread() // for good: the thread ends with the goroutine
			ns, err := netns.GetFromName(name)
			if err == nil {
				err = netns.Set(ns)
				_ = ns.Close()
			}
			if err != nil {
				t.Error(err)
				return
			}
			do()
		}()
		<-done
	}
	in("tp399-server", func() {
		l, err := net.Listen("tcp4", ":8444")
		if err != nil {
			t.Error(err)
			return
		}
		t.Cleanup(func() { _ = l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
			}
		}()
		p, err := net.ListenPacket("udp4", ":8444")
		if err != nil {
			t.Error(err)
			return
		}
		t.Cleanup(func() { _ = p.Close() })
		go func() {
			b := make([]byte, 16)
			for {
				n, from, err := p.ReadFrom(b)
				if err != nil {
					return
				}
				_, _ = p.WriteTo(b[:n], from)
			}
		}()
	})
	in("tp399-host", func() {
		to := netip.MustParseAddrPort("192.0.2.10:8444")
		for _, network := range []string{"tcp", "udp"} {
			d := net.Dialer{Control: physicalControl, Timeout: 5 * time.Second}
			link, err := d.Dial(network, to.String())
			if err != nil {
				t.Errorf("%s: %v", network, err)
				continue
			}
			t.Cleanup(func() { _ = link.Close() })
			_ = link.SetDeadline(time.Now().Add(5 * time.Second))
			b := make([]byte, 16)
			if _, err := link.Write([]byte("ask")); err != nil {
				t.Errorf("%s: %v", network, err)
			} else if n, err := link.Read(b); err != nil || !strings.HasPrefix(string(b[:n]), "ask") {
				t.Errorf("%s: %q, %v", network, b[:n], err)
			}
		}
	})
}
