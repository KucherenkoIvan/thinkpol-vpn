//go:build linux && !android

package supervisor_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

// gatedNode is a server with a udp and a reality listener, one space, and a member's
// link over each.
type gatedNode struct {
	s         *supervisor.Supervisor
	space     sharedSpace
	listeners []supervisor.Listener
	site      *realityTarget
	dial      func(address string) (transport.Link, error) // reality's
	stream    transport.Link
	datagrams transport.Link
}

func startGated(t *testing.T, opts supervisor.Options) *gatedNode {
	t.Helper()
	n := &gatedNode{site: startRealityTarget(t)}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := proto.Marshal(&transportv1.RealityListenSettings{PrivateKey: key.Bytes(), Target: n.site.ln.Addr().String(), ServerNames: []string{realityName}})
	if err != nil {
		t.Fatal(err)
	}
	dialSettings, err := proto.Marshal(&transportv1.RealityDialSettings{ServerName: realityName, PublicKey: key.PublicKey().Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := transport.NewRegistry(udp.New(udp.Options{}), reality.New(reality.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	opts.Transports, opts.TransportOptions = reg, n.site.trusted(t)
	d, r := newDialer(), newRealityDialer()
	n.space = handMadeSpace(t, d)
	streams := realitySpace(t, reg, r)
	links := streams.Space.Inbound[reality.Name]
	for i := range links {
		links[i].Peer.Space = transport.SpaceID(n.space.ID)
	}
	n.space.Space.Inbound[reality.Name] = links
	if n.space.Space.Config, err = json.Marshal(sharedConfig{Inbound: n.space.Space.Inbound[udp.Name], Streams: links}); err != nil {
		t.Fatal(err)
	}
	if n.s, err = supervisor.New(opts); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := n.s.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := n.s.SetSpaces([]supervisor.Space{n.space.Space}); err != nil {
		t.Fatal(err)
	}
	n.listeners = []supervisor.Listener{
		{Transport: udp.Name, Address: fmt.Sprintf("0.0.0.0:%d", sharedPort)},
		{Transport: reality.Name, Address: fmt.Sprintf("0.0.0.0:%d", realityPort), Settings: settings},
	}
	if err := n.s.SetListeners(n.listeners); err != nil {
		t.Fatal(err)
	}
	waitReady(t, n.s, n.space.ID)
	supervisor.Await(t, 10*time.Second, "the worker serving the listeners", func() error {
		if !hasLine(n.s, n.space.ID, "listeners 2") || !hasLine(n.s, n.space.ID, fromTheGate) {
			return fmt.Errorf("output %q", n.s.Output(n.space.ID))
		}
		return nil
	})
	rd := reality.New(reality.Options{})
	n.dial = func(address string) (transport.Link, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return rd.Dial(ctx, address, transport.DialConfig{Credential: r.Secret, Settings: dialSettings})
	}
	if n.stream, err = n.dial(fmt.Sprintf("127.0.0.1:%d", realityPort)); err != nil {
		t.Fatalf("%v; output %q", err, n.s.Output(n.space.ID))
	}
	t.Cleanup(func() { _ = n.stream.Close() })
	n.datagrams = dialSpace(t, d)
	for what, l := range map[string]transport.Link{"reality": n.stream, "udp": n.datagrams} {
		if err := answersWithin(l, 5*time.Second); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	return n
}

// answersWithin sends on l, again and again, until its other end answers.
func answersWithin(l transport.Link, within time.Duration) error {
	answered := make(chan error, 1)
	question := fmt.Sprintf("question %x", randomBytes(8))
	go func() {
		buf := make([]byte, transport.MaxPacketSize)
		for {
			n, err := l.ReadPacket(buf)
			if err != nil || string(buf[:n]) == "reply "+question {
				answered <- err
				return
			}
		}
	}()
	again := time.NewTicker(100 * time.Millisecond)
	defer again.Stop()
	timeout := time.After(within)
	for {
		if err := l.WritePacket([]byte(question)); err != nil {
			return err
		}
		select {
		case err := <-answered:
			return err
		case <-again.C:
		case <-timeout:
			return errors.New("no answer")
		}
	}
}

func bothModes(t *testing.T, f func(t *testing.T, opts supervisor.Options)) {
	needsLab(t)
	t.Run("supervisor", func(t *testing.T) { f(t, sharedOptions()) })
	t.Run("container", func(t *testing.T) {
		o, _ := containerOptions([]string{envShared + "=1"})
		o.CountersInterval = 200 * time.Millisecond
		f(t, o)
	})
}

// awaitNextGate returns the pid of a gate that isn't last, once it serves n listeners.
func (n *gatedNode) awaitNextGate(t *testing.T, last, listeners int) int {
	t.Helper()
	var pid int
	supervisor.Await(t, 30*time.Second, "another gate", func() error {
		if pid = n.s.GatePID(); pid == 0 || pid == last || len(n.s.Listeners()) != listeners {
			return fmt.Errorf("gate %d, was %d, listeners %+v", pid, last, n.s.Listeners())
		}
		return nil
	})
	return pid
}

// Whatever happens to the gate, a connection it handed over and the workers go on, and
// what goes through it is back once the next one runs.
func TestOnlyWhatGoesThroughTheGateSuffersWithIt(t *testing.T) {
	bothModes(t, func(t *testing.T, opts supervisor.Options) {
		n := startGated(t, opts)
		public := fmt.Sprintf("127.0.0.1:%d", realityPort)
		for _, c := range []struct {
			what string
			do   func(gate int) error
			all  int
		}{
			{"killed", func(gate int) error { return unix.Kill(gate, unix.SIGKILL) }, 2},
			{"frozen", func(gate int) error { return unix.Kill(gate, unix.SIGSTOP) }, 2},
			{"given another list", func(int) error {
				return n.s.SetListeners(append(n.listeners, supervisor.Listener{Transport: udp.Name, Address: fmt.Sprintf("0.0.0.0:%d", sharedPort+1)}))
			}, 3},
		} {
			last := n.s.GatePID()
			if err := c.do(last); err != nil {
				t.Fatal(err)
			}
			if err := answersWithin(n.stream, 2*time.Second); err != nil {
				t.Fatalf("the gate %s: a connection handed over before: %v", c.what, err)
			}
			n.awaitNextGate(t, last, c.all)
			if err := answersWithin(n.datagrams, 10*time.Second); err != nil {
				t.Fatalf("the gate %s: the udp link: %v", c.what, err)
			}
			if err := answersWithin(n.stream, 2*time.Second); err != nil {
				t.Fatalf("the gate %s: the same connection, with the next gate: %v", c.what, err)
			}
			supervisor.Await(t, 10*time.Second, "a new connection", func() error {
				l, err := n.dial(public)
				if err != nil {
					return err
				}
				defer func() { _ = l.Close() }()
				return answersWithin(l, 5*time.Second)
			})
		}
		if w, _ := info(n.s, n.space.ID); w.Starts != 1 {
			t.Errorf("the worker started %d times", w.Starts)
		}
		gate := n.s.GatePID()
		if err := n.s.SetListeners(nil); err != nil {
			t.Fatal(err)
		}
		if alive(gate) || n.s.GatePID() != 0 {
			t.Error("a gate with no listeners")
		}
		if err := answersWithin(n.stream, 2*time.Second); err == nil {
			t.Error("a connection of a listener that is gone goes on")
		}
	})
}

// Seen from outside: the public sockets are only the gate's, which has no rights, and
// nothing else of the machine is open in it.
func TestNobodyWithRightsHoldsAPublicSocket(t *testing.T) {
	bothModes(t, func(t *testing.T, opts supervisor.Options) {
		n := startGated(t, opts)
		gate := n.s.GatePID()
		st := status(t, gate)
		uid := strconv.Itoa(supervisor.GateUID)
		for _, k := range []string{"Uid", "Gid"} {
			if f := strings.Fields(st[k]); len(f) != 4 || f[0] != uid || f[1] != uid || f[2] != uid || f[3] != uid {
				t.Errorf("the gate's %s %q", k, st[k])
			}
		}
		for _, k := range []string{"CapInh", "CapPrm", "CapEff", "CapAmb"} {
			if strings.Trim(st[k], "0") != "" {
				t.Errorf("the gate's %s %s", k, st[k])
			}
		}
		if st["NoNewPrivs"] != "1" || strings.TrimSpace(st["Groups"]) != "" {
			t.Errorf("the gate's NoNewPrivs %s, Groups %q", st["NoNewPrivs"], st["Groups"])
		}
		if env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", gate)); err != nil || len(env) != 0 {
			t.Errorf("the gate's environment %q, %v", env, err)
		}
		inodes := publicSockets(t)
		if len(inodes) != 2 {
			t.Fatalf("public sockets %v, want one of each listener", inodes)
		}
		var holders []int
		for pid, files := range openFiles(t) {
			for _, f := range files {
				if what, public := inodes[f]; public {
					holders = append(holders, pid)
					if pid != gate {
						t.Errorf("process %d holds %s", pid, what)
					}
				}
				if pid == gate && strings.HasPrefix(f, "/") && f != "/dev/null" && !strings.HasPrefix(f, "/sys/fs/cgroup/") { // Go's runtime reads its limits there
					t.Errorf("open in the gate: %s", f)
				}
			}
		}
		if len(holders) < len(inodes) {
			t.Errorf("held by %v, want every socket seen: %v", holders, inodes)
		}
	})
}

// openFiles are what every process has open. Without SYS_PTRACE the kernel shows it only
// to a process's own user.
func openFiles(t *testing.T) map[int][]string {
	t.Helper()
	procs, err := filepath.Glob("/proc/[0-9]*")
	if err != nil {
		t.Fatal(err)
	}
	out := map[int][]string{}
	for _, dir := range procs {
		pid, _ := strconv.Atoi(filepath.Base(dir))
		b, err := os.ReadFile(dir + "/status")
		_, uids, found := strings.Cut(string(b), "\nUid:")
		if err != nil || !found {
			continue // gone
		}
		uid, _ := strconv.Atoi(strings.Fields(uids)[0])
		var denied error
		_ = program.As(uint32(uid), uint32(uid), func() error {
			fds, _ := filepath.Glob(dir + "/fd/*")
			for _, fd := range fds {
				to, err := os.Readlink(fd)
				if errors.Is(err, os.ErrPermission) {
					denied = err
				} else if err == nil {
					out[pid] = append(out[pid], to)
				}
			}
			return nil
		})
		if denied != nil {
			t.Errorf("can't see what process %d of user %d has open: %v", pid, uid, denied)
		}
	}
	return out
}

// publicSockets are the unconnected ones on the listeners' ports, by what a descriptor of
// theirs links to.
func publicSockets(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for file, port := range map[string]int{"/proc/net/udp": sharedPort, "/proc/net/tcp": realityPort} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) > 9 && strings.HasSuffix(f[1], fmt.Sprintf(":%04X", port)) && strings.HasSuffix(f[2], ":0000") {
				out["socket:["+f[9]+"]"] = file + " " + f[1]
			}
		}
	}
	return out
}

// The gate's user reaches the listeners' sites and nobody else: a gate that is taken over
// is no way into the server's networks.
func TestTheGatesUserReachesOnlyTheSites(t *testing.T) {
	bothModes(t, func(t *testing.T, opts supervisor.Options) {
		n := startGated(t, opts)
		elsewhere, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = elsewhere.Close() }()
		connect := func(user uint32, to net.Addr) error {
			return program.As(user, user, func() error {
				d := net.Dialer{Timeout: 2 * time.Second, Control: ownedBy(t, user)}
				c, err := d.Dial("tcp", to.String())
				if err == nil {
					_ = c.Close()
				}
				return err
			})
		}
		if err := connect(supervisor.GateUID, n.site.ln.Addr()); err != nil {
			t.Errorf("the site: %v", err)
		}
		if err := connect(0, elsewhere.Addr()); err != nil {
			t.Fatalf("root, elsewhere: %v", err)
		}
		if err := connect(supervisor.GateUID, elsewhere.Addr()); err == nil {
			t.Error("the gate's user connected elsewhere")
		}
		inbox, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = inbox.Close() }()
		sendAs := func(user uint32, what string) {
			_ = program.As(user, user, func() error {
				c, err := net.Dial("udp", inbox.LocalAddr().String())
				if err != nil {
					return err
				}
				defer func() { _ = c.Close() }()
				_, err = c.Write([]byte(what))
				return err
			})
		}
		sendAs(supervisor.GateUID, "the gate's")
		sendAs(0, "root's")
		_ = inbox.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 64)
		if k, _, err := inbox.ReadFrom(buf); err != nil || string(buf[:k]) != "root's" {
			t.Errorf("got %q, %v: want only root's datagram", buf[:k], err)
		}
	})
}

// A member at rest sends nothing for minutes, by which conntrack has forgotten its link:
// the server's next datagram to it is no answer to the firewall, and goes out by the
// listener's port alone. Without that rule it is lost.
func TestTheServerReachesAMemberAtRest(t *testing.T) {
	bothModes(t, func(t *testing.T, opts supervisor.Options) {
		n := startGated(t, opts)
		rootSysctls(t, "1", "net/netfilter/nf_conntrack_udp_timeout", "net/netfilter/nf_conntrack_udp_timeout_stream")
		if !n.serverReachesFirst(t) {
			t.Fatalf("the server's own datagram never came; counters %+v", sharedOf(n.s, n.space.ID))
		}
		rule := regexp.MustCompile(`udp sport \d+ accept # handle (\d+)`).FindStringSubmatch(mustOutput(t, "nft", "-a", "list", "chain", "inet", supervisor.TableName, "gate"))
		if rule == nil {
			t.Fatal("no rule for the listener's port")
		}
		mustOutput(t, "nft", "delete", "rule", "inet", supervisor.TableName, "gate", "handle", rule[1])
		if n.serverReachesFirst(t) {
			t.Error("the datagram came without the rule: conntrack hadn't forgotten the link")
		}
	})
}

// serverReachesFirst has the worker send on the udp link once it has rested.
func (n *gatedNode) serverReachesFirst(t *testing.T) bool {
	t.Helper()
	if err := answersWithin(n.datagrams, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := n.datagrams.WritePacket([]byte("later")); err != nil {
		t.Fatal(err)
	}
	got := make(chan bool, 1)
	go func() {
		buf := make([]byte, transport.MaxPacketSize)
		for {
			k, err := n.datagrams.ReadPacket(buf)
			if err != nil || string(buf[:k]) == "later" {
				got <- err == nil
				return
			}
		}
	}()
	select {
	case came := <-got:
		return came
	case <-time.After(laterIs + 2*time.Second):
		return false
	}
}

// ownedBy checks that a dialled socket is user's, as the firewall sees it.
func ownedBy(t *testing.T, user uint32) func(string, string, syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		return c.Control(func(fd uintptr) {
			var st unix.Stat_t
			if err := unix.Fstat(int(fd), &st); err != nil || st.Uid != user {
				t.Errorf("a socket of user %d, want %d (%v)", st.Uid, user, err)
			}
		})
	}
}

// A taken address is refused, and served once it is free; the other listener serves all
// the while.
func TestAnAddressInUseIsServedOnceFree(t *testing.T) {
	needsLab(t)
	n := startGated(t, sharedOptions())
	address := fmt.Sprintf("0.0.0.0:%d", sharedPort+1)
	taken, err := net.ListenPacket("udp4", address)
	if err != nil {
		t.Fatal(err)
	}
	more := append(n.listeners, supervisor.Listener{Transport: udp.Name, Address: address})
	if err := n.s.SetListeners(more); !errors.Is(err, unix.EADDRINUSE) {
		t.Fatalf("an address in use: %v", err)
	}
	if err := answersWithin(n.datagrams, 5*time.Second); err != nil {
		t.Fatalf("the other listener: %v", err)
	}
	_ = taken.Close()
	supervisor.Await(t, 20*time.Second, "the freed address served", func() error {
		if ls := n.s.Listeners(); len(ls) != 3 {
			return fmt.Errorf("listeners %+v", ls)
		}
		return nil
	})
	if err := n.s.SetListeners(more); err != nil {
		t.Fatal(err)
	}
}
