//go:build unix

package localapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
)

func TestTheAdminAppHandsInAMap(t *testing.T) {
	largest := bytes.Repeat([]byte{7}, netmap.MaxEnvelopeSize)
	var fail error
	s := serveMachine(t, me(), me(), agent.Status{}, func(o *Options) {
		o.HandInMap = func(envelope []byte) (uint64, error) {
			if fail == nil && !bytes.Equal(envelope, largest) {
				t.Errorf("the node got %d bytes", len(envelope))
			}
			return 8, fail
		}
	})
	c := dial(t, s.socket)
	resp, err := c.api.HandInMap(context.Background(), &localapiv1.HandInMapRequest{Map: largest})
	if err != nil || resp.GetVersion() != 8 {
		t.Fatalf("%v, %v", resp, err)
	}
	for _, want := range []error{domain.ErrMapRefused, domain.ErrMapNotNewer} {
		fail = fmt.Errorf("%w: and why", want)
		if _, err := c.api.HandInMap(context.Background(), &localapiv1.HandInMapRequest{Map: largest[:9]}); RefusalIn(c.explain(err)).Code != want.Error() {
			t.Errorf("got %v, want %v", err, want)
		}
	}
}

func TestTheAdminAppWatchesServers(t *testing.T) {
	news := make(chan blobs.ServerNews)
	// It knows server 1 alone.
	s := serveMachine(t, me(), me(), agent.Status{}, func(o *Options) {
		o.WatchServers = func(ctx context.Context, servers []netmap.NodeID, now bool, got func(netmap.NodeID, blobs.ServerNews) error) error {
			if !now {
				t.Error("the flag was lost")
			}
			if len(servers) != 1 || servers[0] != (netmap.NodeID{1}) {
				return domain.ErrUnknownNode
			}
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case n := <-news:
					if err := got(servers[0], n); err != nil {
						return err
					}
				}
			}
		}
	})
	c := dial(t, s.socket)
	ctx := context.Background()

	for name, servers := range map[string][]string{"none": nil, "no id": {"server one"}, "not in the map": {netmap.NodeID{2}.String()}} {
		stream, err := c.api.WatchServers(ctx, &localapiv1.WatchServersRequest{Servers: servers, Now: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Recv(); RefusalIn(c.explain(err)).Code != "unknown_node" {
			t.Errorf("%s: %v, want ErrUnknownNode", name, err)
		}
	}

	stream, err := c.api.WatchServers(ctx, &localapiv1.WatchServersRequest{Servers: []string{netmap.NodeID{1}.String()}, Now: true})
	if err != nil {
		t.Fatal(err)
	}
	sealed := blobs.SealedRequest{1, 2, 0xff}
	records, now := [][]byte{{1}, {2, 0xff}}, []byte{3}
	news <- blobs.ServerNews{MapVersion: 7, Records: records, Now: now}
	news <- blobs.ServerNews{MapVersion: 8, Waiting: map[netmap.NodeID]blobs.SealedRequest{{5}: sealed}}
	for _, want := range []*localapiv1.WatchServersResponse{
		{Server: netmap.NodeID{1}.String(), MapVersion: 7, Records: records, Now: now},
		{Server: netmap.NodeID{1}.String(), MapVersion: 8, Waiting: []*localapiv1.WaitingJoinRequest{{Place: netmap.NodeID{5}.String(), Sealed: sealed[:]}}},
	} {
		if got, err := stream.Recv(); err != nil || !proto.Equal(got, want) {
			t.Fatalf("got %v, %v; want %v", got, err, want)
		}
	}
	s.stop()
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Errorf("the service stopped: %v, want the stream's end", err)
	}
}

func TestTheAdminAppBeginsASpaceHere(t *testing.T) {
	s := serveMachine(t, me(), me(), agent.Status{NoSpace: true})
	c := dial(t, s.socket)
	ctx := context.Background()

	made, err := c.api.MakeKeys(ctx, &localapiv1.MakeKeysRequest{})
	if err != nil {
		t.Fatal(err)
	}
	r := s.node.Joining
	keys := keyfile.NodeKeys{ID: r.Node, Map: r.Map, WireGuard: r.WireGuard}
	if !bytes.Equal(made.GetNodePublic(), keys.PublicText()) {
		t.Errorf("told %s, kept %v", made.GetNodePublic(), keys)
	}
	trust, envelope := s.node.FirstMap(t, keys)
	first := &localapiv1.HandInFirstMapRequest{SpacePublic: keyfile.TrustText(trust), Map: envelope}
	for name, bad := range map[string]*localapiv1.HandInFirstMapRequest{
		"no space's file": {SpacePublic: []byte("a space"), Map: envelope},
		"a large map":     {SpacePublic: first.GetSpacePublic(), Map: bytes.Repeat([]byte{7}, netmap.MaxEnvelopeSize)},
	} {
		if _, err := c.api.HandInFirstMap(ctx, bad); RefusalIn(c.explain(err)).Code != "map_refused" {
			t.Errorf("%s: %v, want map_refused", name, err)
		}
	}
	if resp, err := c.api.HandInFirstMap(ctx, first); err != nil || resp.GetVersion() != 7 {
		t.Errorf("%v, %v", resp, err)
	}
	for name, c := range map[string]*Client{"just in": c, "a node": dial(t, serve(t, me()).socket)} {
		_, errKeys := c.api.MakeKeys(ctx, &localapiv1.MakeKeysRequest{})
		_, errMap := c.api.HandInFirstMap(ctx, first)
		if code := RefusalIn(c.explain(errKeys)).Code; code != map[string]string{"just in": "already_in_space"}[name] || RefusalIn(c.explain(errMap)).Code != "already_in_space" {
			t.Errorf("%s: %v, %v", name, errKeys, errMap)
		}
	}
}
