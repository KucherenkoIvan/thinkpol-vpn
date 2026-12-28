//go:build linux && !android

package supervisor_test

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

const envDeviceGate = "SUPERVISOR_TEST_DEVICE_GATE" // this process is a device with a gate

func deviceListeners() []supervisor.Listener {
	return []supervisor.Listener{{Transport: udp.Name, Address: fmt.Sprintf("0.0.0.0:%d", sharedPort)}}
}

func newDeviceGate(confine func(*firewall.Reach) error) (*supervisor.DeviceGate, error) {
	reg, err := transport.NewRegistry(udp.New(udp.Options{}))
	if err != nil {
		return nil, err
	}
	return supervisor.NewDeviceGate(supervisor.GateOptions{Transports: reg, Confine: confine, Log: slog.New(slog.NewTextHandler(os.Stderr, nil))},
		func(ipc.Message) error { return nil })
}

// gatesOpen says what there is of a gate: its user's processes and the listener's socket.
func gatesOpen(t *testing.T) (open []string) {
	t.Helper()
	if out, _ := exec.Command("pgrep", "-u", strconv.Itoa(supervisor.GateUID)).Output(); len(out) > 0 {
		open = append(open, "process "+strings.TrimSpace(string(out)))
	}
	for _, s := range publicSockets(t) {
		open = append(open, s)
	}
	return open
}

// The gate's user is confined to its reach before there is a socket or a process of it, with
// each list of listeners, and until none is left.
func TestADevicesGateIsConfinedForAsLongAsItLives(t *testing.T) {
	needsLab(t)
	type confined struct {
		reach *firewall.Reach
		open  []string
	}
	calls := make(chan confined, 64)
	g, err := newDeviceGate(func(r *firewall.Reach) error {
		calls <- confined{r, gatesOpen(t)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	next := func(what string, is func(confined) bool) confined {
		t.Helper()
		for timeout := time.After(20 * time.Second); ; {
			select {
			case h := <-calls:
				if is(h) {
					return h
				}
			case <-timeout:
				t.Fatalf("no call: %s", what)
			}
		}
	}
	listens := func() {
		t.Helper()
		supervisor.PollKernel(t, 20*time.Second, "a gate that listens", func() error {
			if open := gatesOpen(t); len(open) < 2 {
				return fmt.Errorf("open: %v", open)
			}
			return nil
		})
	}
	ls := deviceListeners()
	g.Set(ls, nil)
	if h := next("the first gate's", func(h confined) bool { return h.reach != nil }); len(h.open) != 0 || len(h.reach.UDP) != 1 {
		t.Errorf("confined to %+v with %v open", h.reach, h.open)
	}
	listens()
	g.Set(append(ls, supervisor.Listener{Transport: udp.Name, Address: fmt.Sprintf("0.0.0.0:%d", sharedPort+1)}), nil)
	if h := next("the next gate's", func(h confined) bool { return h.reach != nil && len(h.reach.UDP) == 2 }); len(h.open) != 0 {
		t.Errorf("the rules changed under %v", h.open)
	}
	listens()
	g.Set(nil, nil)
	if h := next("no listeners", func(h confined) bool { return h.reach == nil }); len(h.open) != 0 {
		t.Errorf("let go of with %v open", h.open)
	}
	g.Set(ls, nil)
	listens()
	g.Close()
	if h := next("closed", func(h confined) bool { return h.reach == nil }); len(h.open) != 0 {
		t.Errorf("let go of with %v open", h.open)
	}
}

// A port that another program has isn't shut to the tunnel for it, once that shows.
func TestATakenPortStaysAnothersInTheRules(t *testing.T) {
	needsLab(t)
	taken, err := net.ListenPacket("udp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	ports := make(chan int, 64)
	g, err := newDeviceGate(func(r *firewall.Reach) error {
		if r != nil {
			ports <- len(r.UDP)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	g.Set(append(deviceListeners(), supervisor.Listener{Transport: udp.Name, Address: taken.LocalAddr().String()}), nil)
	if first, next := <-ports, <-ports; first != 2 || next != 1 {
		t.Errorf("the rules have %d ports before the gate has its sockets and %d after", first, next)
	}
}

func runDeviceGate() int {
	g, err := newDeviceGate(func(r *firewall.Reach) error {
		if r == nil {
			return errors.New("let go of")
		}
		return firewall.PassUsers(nil, &firewall.Confined{User: supervisor.GateUID, TUN: "lo", Reach: *r})
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	g.Set(deviceListeners(), nil)
	select {}
}

// A thinkpol that is killed takes its gate with it, and the rules stay until the next
// start: none of the gate is ever without them.
func TestAKilledDevicesGateGoesBeforeItsRules(t *testing.T) {
	needsLab(t)
	t.Cleanup(func() { _ = firewall.PassUsers(nil, nil) })
	device := exec.Command("/proc/self/exe")
	device.Env, device.Stderr = append(os.Environ(), envDeviceGate+"=1"), os.Stderr
	if err := device.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = device.Process.Kill(), device.Wait() }()
	supervisor.PollKernel(t, 20*time.Second, "a gate that listens", func() error {
		if open := gatesOpen(t); len(open) < 2 {
			return fmt.Errorf("open: %v", open)
		}
		return nil
	})
	if err := unix.Kill(device.Process.Pid, unix.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = device.Wait()
	supervisor.PollKernel(t, 5*time.Second, "the gate's end", func() error {
		if open := gatesOpen(t); len(open) > 0 {
			return fmt.Errorf("open: %v", open)
		}
		return nil
	})
	if out := mustOutput(t, "nft", "list", "table", "inet", "thinkpol-programs"); !strings.Contains(out, strconv.Itoa(supervisor.GateUID)) {
		t.Errorf("the rules went with the gate:\n%s", out)
	}
}
