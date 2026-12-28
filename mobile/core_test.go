package mobile

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/agenttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/mobile/android"
)

type fakeHolder struct{ vpns chan string }

func (h fakeHolder) SetUp(vpn string) (int, error) {
	h.vpns <- vpn
	return 0, errors.New("no VPN in this test")
}

func (fakeHolder) TakeDown() error { return nil }

func (fakeHolder) Covers(int, []byte, int, []byte, int) bool { return false }

type sink struct {
	next chan string
	end  chan string
}

func (s sink) Next(m string)  { s.next <- m }
func (s sink) End(err string) { s.end <- err }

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
	dir, err := os.MkdirTemp("", "tpcore") // short enough for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	h := fakeHolder{make(chan string, 1)}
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

// The window's calls reach the machine that joins, and in the same process the node that it
// becomes, which asks the holder for a VPN and not before.
func TestAMachineJoinsAndRuns(t *testing.T) {
	c, h, done := startCore(t)
	joining := sink{make(chan string, 10), make(chan string, 1)}
	if _, err := c.Watch("WatchStatus", "{}", joining); err != nil {
		t.Fatal(err)
	}
	within(t, "the status outside a space", joining.next)
	if _, err := c.Call("Connect", "{}"); refusal(t, err) != "no_space" {
		t.Errorf("connect outside a space: %v", err)
	}
	for method, request := range map[string]string{"Nothing": "{}", "WatchJoin": "{}", "Join": `{"links": 1}`} {
		if _, err := c.Call(method, request); refusal(t, err) != "failed" {
			t.Errorf("%s: %v", method, err)
		}
	}
	if _, err := c.Call("MakeKeys", "{}"); err != nil {
		t.Fatal(err)
	}
	r, err := folder.In(filepath.Join(c.dir, "data")).JoinRecord()
	if err != nil {
		t.Fatal(err)
	}
	trust, envelope := agenttest.New(t, agent.Status{NoSpace: true}).FirstMap(t, keyfile.NodeKeys{ID: r.Node, Map: r.Map, WireGuard: r.WireGuard})
	first, _ := json.Marshal(map[string]string{"spacePublic": base64.StdEncoding.EncodeToString(keyfile.TrustText(trust)), "map": base64.StdEncoding.EncodeToString(envelope)})
	if d, err := (vpns{c}).SetUp(android.VPN{}); d != nil || err != nil || len(h.vpns) != 0 {
		t.Errorf("a machine that joins gets the VPN %v, %v", d, err)
	}
	if _, err := c.Call("HandInFirstMap", string(first)); err != nil {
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
