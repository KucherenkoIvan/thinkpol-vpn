//go:build linux && !android

package supervisor

import (
	"slices"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// connPair is a socket's ends.
func connPair(t *testing.T) (ours, theirs *ipc.Conn) {
	t.Helper()
	ours, f, err := ipc.NewChild()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ours.Close() })
	theirs, err = ipc.FromFile(f)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = theirs.Close() })
	return ours, theirs
}

// A worker that starts while a gate does is due its sockets twice: as any new worker, and
// as the gate has started. Others in place of the first would lose the connections that
// wait there, and so would a worker that doesn't know their listener yet.
func TestAWorkerIsConnectedToEachGateOnce(t *testing.T) {
	control, workerEnd := connPair(t)
	space := netmap.SpaceID{1}
	g := idleGateHost(t)
	g.setLinks(map[transport.SpaceID]map[string][]transport.PeerLink{transport.SpaceID(space): {reality.Name: {{}}}})
	g.setListeners([]Listener{{Transport: reality.Name, Address: "192.0.2.1:443"}})
	sn := &session{sup: &Supervisor{gate: g, opts: Options{StopTimeout: 5 * time.Second}}, w: &worker{space: space}, control: control}
	connect := func() {
		t.Helper()
		if err := sn.connectGate(); err != nil {
			t.Fatal(err)
		}
	}
	connect() // no gate runs
	for range 2 {
		ordering, gateEnd := connPair(t)
		g.conn = ordering
		connect()
		connect()
		if m, err := gateEnd.Receive(); err != nil || m.Kind != ipc.KindGate {
			t.Fatalf("the gate got %v, %v", m.Kind, err)
		}
	}
	if err := control.Send(ipc.Message{Kind: ipc.KindStop}); err != nil {
		t.Fatal(err)
	}
	var got []ipc.Kind
	for {
		m, err := workerEnd.Receive()
		if err != nil {
			t.Fatal(err)
		}
		m.CloseFiles()
		if m.Kind == ipc.KindStop {
			break
		}
		got = append(got, m.Kind)
		if m.Kind == ipc.KindListeners {
			if ls, err := ipc.DecodeListeners(m); err != nil || len(ls) != 1 || !ls[0].Stream {
				t.Errorf("told of listeners %+v, %v", ls, err)
			}
		}
	}
	if want := []ipc.Kind{ipc.KindListeners, ipc.KindGate, ipc.KindListeners, ipc.KindGate}; !slices.Equal(got, want) {
		t.Errorf("the worker got %v, want %v", got, want)
	}
}
