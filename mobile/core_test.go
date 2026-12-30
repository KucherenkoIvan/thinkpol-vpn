package mobile

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/agenttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/mobile/internal/android"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type fakeHolder struct {
	vpns chan string
	down func() // may be nil
}

func (h fakeHolder) SetUp(vpn string) (int, error) {
	h.vpns <- vpn
	return 0, errors.New("no VPN in this test")
}

func (h fakeHolder) TakeDown() error {
	if h.down != nil {
		h.down()
	}
	return nil
}

func (fakeHolder) Covers(int, []byte, int, []byte, int) bool { return false }
func (fakeHolder) SitesChanged()                             {}

type sink struct {
	next chan string
	end  chan string
}

func (s sink) Next(m string)  { s.next <- m }
func (s sink) End(err string) { s.end <- err }

func watchStatus(t *testing.T, c *Core) sink {
	t.Helper()
	s := sink{make(chan string, 10), make(chan string, 1)}
	if _, err := c.Watch("WatchStatus", "{}", s); err != nil {
		t.Fatal(err)
	}
	return s
}

func within[T any](t *testing.T, what string, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("waited in vain for %s", what)
		panic("unreachable")
	}
}

func startCore(t *testing.T) (*Core, fakeHolder, <-chan error) {
	t.Helper()
	return startCoreOn(t, nil, func(string) {})
}

func startCoreOn(t *testing.T, down func(), prepare func(dir string)) (*Core, fakeHolder, <-chan error) {
	t.Helper()
	dir, err := os.MkdirTemp("", "tpcore") // short enough for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	prepare(dir)
	h := fakeHolder{make(chan string, 1), down}
	c, err := NewCore(dir, "test", h)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	ended := make(chan struct{})
	go func() { defer close(ended); done <- c.Run() }()
	t.Cleanup(func() { c.Stop(); <-ended })
	return c, h, done
}

func refusal(t *testing.T, err error) (code string) {
	t.Helper()
	var r struct{ Code, Message string }
	if err == nil || json.Unmarshal([]byte(err.Error()), &r) != nil || r.Message == "" {
		t.Fatalf("not a refusal for the window: %v", err)
	}
	return r.Code
}

// firstMap has the machine make its keys, and is what HandInFirstMap takes for them.
func firstMap(t *testing.T, c *Core) string {
	t.Helper()
	if _, err := c.Call("MakeKeys", "{}"); err != nil {
		t.Fatal(err)
	}
	r, err := folder.In(filepath.Join(c.dir, "data")).JoinRecord()
	if err != nil {
		t.Fatal(err)
	}
	trust, envelope := agenttest.New(t, agent.Status{NoSpace: true}).FirstMap(t, keyfile.NodeKeys{ID: r.Node, Map: r.Map, WireGuard: r.WireGuard})
	first, err := json.Marshal(map[string]string{"spacePublic": base64.StdEncoding.EncodeToString(keyfile.TrustText(trust)), "map": base64.StdEncoding.EncodeToString(envelope)})
	if err != nil {
		t.Fatal(err)
	}
	return string(first)
}

// The window's calls reach the machine that joins, and in the same process the node that it
// becomes, which asks the holder for a VPN and not before.
func TestAMachineJoinsAndRuns(t *testing.T) {
	c, h, done := startCore(t)
	joining := watchStatus(t, c)
	within(t, "the status outside a space", joining.next)
	if _, err := c.Call("Connect", "{}"); refusal(t, err) != "no_space" {
		t.Errorf("connect outside a space: %v", err)
	}
	for method, request := range map[string]string{"Nothing": "{}", "WatchJoin": "{}", "Join": `{"links": 1}`} {
		if _, err := c.Call(method, request); refusal(t, err) != "failed" {
			t.Errorf("%s: %v", method, err)
		}
	}
	first := firstMap(t, c)
	if d, err := (vpns{c}).SetUp(android.VPN{}); d != nil || err != nil || len(h.vpns) != 0 {
		t.Errorf("a machine that joins gets the VPN %v, %v", d, err)
	}
	if _, err := c.Call("HandInFirstMap", first); err != nil {
		t.Fatal(err)
	}
	if end := within(t, "the stream's end", joining.end); end != "" {
		t.Errorf("the stream ended with: %s", end)
	}
	var vpn struct{ Addresses, Routes []string }
	if err := json.Unmarshal([]byte(within(t, "a VPN", h.vpns)), &vpn); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(vpn.Addresses, []string{"100.64.0.1/32", "fd00:1:2::1/128"}) {
		t.Errorf("the VPN's addresses: %v", vpn.Addresses)
	}
	// The holder then starts the core again.
	if err := within(t, "the core's end", done); err == nil || !strings.Contains(err.Error(), "no VPN in this test") {
		t.Errorf("without a VPN the core ended with %v", err)
	}
}

// The core goes on in no space, with nothing of the one it left, and joins the next. It
// starts disconnected, for there is no VPN to have here.
func TestTheCoreLeavesAndJoinsAgain(t *testing.T) {
	var list string
	c, h, done := startCoreOn(t, nil, func(dir string) {
		keys := keyfile.NewNodeKeys()
		trust, envelope := agenttest.New(t, agent.Status{NoSpace: true}).FirstMap(t, keys)
		flags := flag.NewFlagSet("", flag.ContinueOnError)
		config := agent.BindInitFlags(flags)
		list = filepath.Join(dir, "cache", agent.BlobDir, "a list")
		if err := errors.Join(
			flags.Set("mode", "lan"), agent.InitConfig(filepath.Join(dir, agent.ConfigFile), config),
			os.MkdirAll(filepath.Dir(list), 0o700), os.WriteFile(list, nil, 0o600),
			os.Mkdir(filepath.Join(dir, "data"), 0o700),
			folder.In(filepath.Join(dir, "data")).Save(folder.Space{Keys: keys, Trust: trust, Map: envelope}),
			folder.ConnectRecord{Dir: filepath.Join(dir, "run"), Boot: trusteddir.BootSession}.Save(false),
		); err != nil {
			t.Fatal(err)
		}
	})
	node := watchStatus(t, c)
	if st := within(t, "the node's status", node.next); strings.Contains(st, "no_space") {
		t.Fatalf("not in its space: %s", st)
	}
	// It names transports, and the test's maps have no link by any of them.
	if err := os.Remove(filepath.Join(c.dir, agent.ConfigFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call("Leave", "{}"); err != nil {
		t.Fatal(err)
	}
	if end := within(t, "the stream's end", node.end); end != "" {
		t.Errorf("the stream ended with: %s", end)
	}
	// The node's API may answer a last time before it goes.
	tooLong := time.After(10 * time.Second)
	for node, out := watchStatus(t, c), false; !out; {
		select {
		case st := <-node.next:
			out = strings.Contains(st, "no_space")
		case <-node.end:
			node = watchStatus(t, c)
		case <-tooLong:
			t.Fatal("still not in no space")
		}
	}
	if d, err := (vpns{c}).SetUp(android.VPN{}); d != nil || err != nil || len(h.vpns) != 0 {
		t.Errorf("once out the machine gets the VPN %v, %v", d, err)
	}
	if left, err := os.ReadDir(filepath.Join(c.dir, "data")); err != nil || len(left) != 0 {
		t.Errorf("left in data: %v, %v", left, err)
	}
	if _, err := os.Lstat(list); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a list of the space: %v", err)
	}
	if err := c.SetNetwork("100", "192.0.2.7/24", "192.0.2.1", ""); err != nil {
		t.Error(err)
	}
	if _, err := c.Call("HandInFirstMap", firstMap(t, c)); err != nil {
		t.Fatal(err)
	}
	within(t, "the second space's VPN", h.vpns)
	if err := within(t, "the core's end", done); err == nil || !strings.Contains(err.Error(), "no VPN in this test") {
		t.Errorf("without a VPN the core ended with %v", err)
	}
}

// The node that ends for another space leaves the VPN up. The next one takes it down here,
// for its map asks the phone to serve.
func TestASwitchKeepsTheVPN(t *testing.T) {
	var data string
	var spaces []string
	downIn := make(chan string, 10)
	down := func() {
		trust, err := os.ReadFile(filepath.Join(data, folder.SpaceDir, folder.TrustFile))
		if err != nil {
			t.Error(err)
		}
		downIn <- string(trust)
	}
	c, _, _ := startCoreOn(t, down, func(dir string) {
		data = filepath.Join(dir, "data")
		flags := flag.NewFlagSet("", flag.ContinueOnError)
		config := agent.BindInitFlags(flags)
		if err := errors.Join(
			flags.Set("mode", "lan"), agent.InitConfig(filepath.Join(dir, agent.ConfigFile), config),
			os.MkdirAll(filepath.Join(data, folder.SpacesDir), 0o700),
			folder.ConnectRecord{Dir: filepath.Join(dir, "run"), Boot: trusteddir.BootSession}.Save(false),
		); err != nil {
			t.Fatal(err)
		}
		for i := range 2 {
			keys := keyfile.NewNodeKeys()
			admin := agenttest.New(t, agent.Status{NoSpace: true})
			admin.Space = netmap.NewSpaceID()
			in := folder.In(data)
			if i > 0 {
				admin.Switches = netmap.Switches{Egress: true}
				in = in.Other(admin.Space)
			}
			trust, envelope := admin.FirstMap(t, keys)
			if err := in.Save(folder.Space{Keys: keys, Trust: trust, Map: envelope}); err != nil {
				t.Fatal(err)
			}
			spaces = append(spaces, trust.SpaceID.String())
		}
	})
	first := within(t, "the first node, which doesn't connect", downIn)
	if _, err := c.Call("ActivateSpace", `{"spaceId": "`+spaces[1]+`"}`); err != nil {
		t.Fatal(err)
	}
	if within(t, "the second node, which can't", downIn) == first {
		t.Error("the VPN was down before the other space's node ran")
	}
}

func TestTheCoreQuits(t *testing.T) {
	c, _, done := startCore(t)
	if _, err := c.Call("GetStatus", "{}"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call("Quit", "{}"); err != nil {
		t.Fatal(err)
	}
	if err := within(t, "the core's end", done); err != nil {
		t.Errorf("the core ended with %v", err)
	}
	if err := c.SetNetwork("100", "192.0.2.7", "", ""); err == nil {
		t.Error("an address without its network was taken")
	}
	if err := c.SetNetwork("100", "192.0.2.7/24", "192.0.2.1", "192.0.2.53 2001:db8::53"); err != nil {
		t.Error(err)
	}
	if err := c.SetNetwork("", "", "", ""); err != nil {
		t.Error(err)
	}
}
