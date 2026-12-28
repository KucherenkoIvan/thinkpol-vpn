package engine

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func TestAListenerThatIsGoneIsNeverOpened(t *testing.T) {
	gone := make(chan struct{})
	close(gone)
	opened := map[string]int{}
	var want []Listener
	for key, done := range map[string]chan struct{}{"gone": gone, "there": make(chan struct{})} {
		want = append(want, Listener{Key: key, Transport: "memory", Done: done,
			Open: func(context.Context, transport.Peers) (transport.Listener, error) {
				opened[key]++
				return nil, errors.New("not in this test")
			}})
	}
	ls := &listenerSet{
		peers: func(string) transport.Peers { return transport.NewPeerTable() },
		log:   slog.New(slog.DiscardHandler), retryAfter: time.Hour,
		ended: make(chan struct{}, 1), serving: map[string]*served{}, retryAt: map[string]time.Time{},
	}
	ls.reconcile(context.Background(), want)
	ls.reconcile(context.Background(), want) // the failed one waits for its retry
	if opened["gone"] != 0 || opened["there"] != 1 {
		t.Fatalf("opened %v", opened)
	}
}

// A listener's settings may hold a private key or a password.
func TestAListenersSettingsAreNotLogged(t *testing.T) {
	reg, err := transport.NewRegistry(memory.NewNetwork(memory.Datagram))
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("a-private-key")
	at := func(name, address string) netmap.Section {
		return netmap.Section{Node: netmap.NodeSettings{Listeners: []netmap.Listener{{Transport: name, Address: netip.MustParseAddrPort(address), Settings: secret}}}}
	}
	var buf bytes.Buffer
	ls := &listenerSet{
		peers: func(string) transport.Peers { return transport.NewPeerTable() },
		serve: func(_ string, l transport.Listener) error {
			if l.Addr().String() == "192.0.2.2:4500" {
				return errors.New("stopped")
			}
			_, _, err := l.Accept(context.Background())
			return err
		},
		log: slog.New(slog.NewTextHandler(&buf, nil)), retryAfter: time.Hour,
		ended: make(chan struct{}, 1), serving: map[string]*served{}, retryAt: map[string]time.Time{},
	}
	in := DirectInbound(reg)
	ls.reconcile(context.Background(), in.Listeners(at("unknown", "192.0.2.1:4500")))
	ls.reconcile(context.Background(), in.Listeners(at("memory", "192.0.2.2:4500")))
	<-ls.ended
	ls.reconcile(context.Background(), in.Listeners(at("memory", "192.0.2.3:4500")))
	ls.reconcile(context.Background(), nil)
	out := buf.String()
	for _, address := range []string{"192.0.2.1:4500", "192.0.2.2:4500", "192.0.2.3:4500"} { // failed, stopped, closed
		if !strings.Contains(out, address) {
			t.Errorf("%s isn't in the log", address)
		}
	}
	if strings.Contains(out, string(secret)) || strings.Contains(out, hex.EncodeToString(secret)) {
		t.Errorf("the settings are in the log:\n%s", out)
	}
}
