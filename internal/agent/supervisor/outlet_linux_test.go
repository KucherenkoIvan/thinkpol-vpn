//go:build linux && !android

package supervisor_test

import (
	"encoding/json"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/outlet"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
)

func runTestOutlet() int {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := outlet.Run(log); err != nil {
		log.Error("the outlet", "err", err)
		return 1
	}
	return 0
}

// The machine's addresses, the internet's behind its gateway, and a member's in the overlay.
const (
	machine4, gateway4, world4 = "192.0.2.2", "192.0.2.1", "198.51.100.1"
	exit4, member4             = "100.64.0.1", "100.64.0.2"
)

// outletLab is this node as a member's machine, with the internet and a member, whose packets
// come without WireGuard, in namespaces of their own.
type outletLab struct {
	*supervisor.Outlet
	reports chan *supervisor.EgressInfo
	config  dataplane.OutletConfig
}

func startOutlet(t *testing.T) *outletLab {
	t.Helper()
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	for _, ns := range []string{"world", "member"} {
		ip(t, "netns", "add", ns)
		t.Cleanup(func() { _ = exec.Command("ip", "netns", "del", ns).Run() })
		ip(t, "-n", ns, "link", "set", "lo", "up")
	}
	ip(t, "link", "add", "up0", "type", "veth", "peer", "name", "up0", "netns", "world")
	t.Cleanup(func() { _ = exec.Command("ip", "link", "del", "up0").Run() })
	ip(t, "addr", "add", machine4+"/24", "dev", "up0")
	ip(t, "link", "set", "up0", "up")
	ip(t, "-n", "world", "addr", "add", gateway4+"/24", "dev", "up0")
	ip(t, "-n", "world", "addr", "add", world4+"/32", "dev", "lo")
	ip(t, "-n", "world", "link", "set", "up0", "up")
	ip(t, "route", "replace", "default", "via", gateway4, "metric", "1")
	t.Cleanup(func() { _ = exec.Command("ip", "route", "del", "default", "via", gateway4).Run() })

	dev, err := tun.CreateInNamespace("/run/netns/member", "tun0", 1380)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dev.Close() })
	ip(t, "-n", "member", "addr", "add", member4+"/32", "dev", "tun0")
	ip(t, "-n", "member", "link", "set", "tun0", "up")
	ip(t, "-n", "member", "route", "add", "default", "dev", "tun0")

	l := &outletLab{reports: make(chan *supervisor.EgressInfo, 100)}
	l.Outlet = supervisor.NewOutlet(supervisor.OutletOptions{
		Pass:   func(bool) error { return nil },
		Report: func(e *supervisor.EgressInfo) { l.reports <- e },
		Log:    slog.New(slog.NewTextHandler(t.Output(), nil)),
	})
	const head = 16 // a TUN's own, ahead of a packet
	answers := make(chan []byte, 512)
	go func() {
		for first := range answers {
			batch := [][]byte{first}
			for len(answers) > 0 && len(batch) < dev.BatchSize() {
				batch = append(batch, <-answers)
			}
			_, _ = dev.Write(batch, head)
		}
	}()
	l.config = dataplane.OutletConfig{
		Addresses: []netip.Addr{netip.MustParseAddr(exit4)}, Networks: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10")},
		Peers: [][]netip.Addr{{netip.MustParseAddr(member4)}}, MTU: 1380,
		Answer: func(p []byte) { answers <- append(make([]byte, head, head+len(p)), p...) },
	}
	l.Update(l.config)
	t.Cleanup(func() { l.Update(dataplane.OutletConfig{}) })
	go func() {
		bufs, sizes := make([][]byte, dev.BatchSize()), make([]int, dev.BatchSize())
		for i := range bufs {
			bufs[i] = make([]byte, head+1<<16)
		}
		for {
			n, err := dev.Read(bufs, sizes, head)
			if err != nil {
				return
			}
			var packets [][]byte
			for i := range n {
				packets = append(packets, bufs[i][:head+sizes[i]])
			}
			l.Send(packets, head)
		}
	}()
	for e := range l.reports {
		if e != nil && e.Uplink != "" {
			return l
		}
	}
	return nil
}

// TestOutletThroughput is of the outlet and the ways to it alone, without WireGuard.
func TestOutletThroughput(t *testing.T) {
	startOutlet(t)
	server := exec.Command("ip", "netns", "exec", "world", "iperf3", "-s")
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Process.Kill(); _ = server.Wait() })
	time.Sleep(500 * time.Millisecond) //nolint:forbidigo // iperf3 doesn't say when it listens
	for _, c := range []string{"", "-R", "-P 8", "-P 8 -R"} {
		args := append([]string{"netns", "exec", "member", "iperf3", "-c", world4, "-t", "5", "-O", "1", "-J"}, strings.Fields(c)...)
		out, err := exec.Command("ip", args...).Output()
		var r struct {
			End struct {
				Got struct {
					Rate float64 `json:"bits_per_second"`
				} `json:"sum_received"`
			}
		}
		if err != nil || json.Unmarshal(out, &r) != nil {
			t.Fatalf("iperf3 %s: %v\n%s", c, err, out)
		}
		t.Logf("iperf3 %s: %.0f Mbit/s", c, r.End.Got.Rate/1e6)
	}
}
