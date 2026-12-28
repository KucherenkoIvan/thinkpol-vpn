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

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

func TestTheAdminAppHandsInAMap(t *testing.T) {
	s := serve(t, me())
	c := dial(t, s.socket)
	ctx := context.Background()

	largest := bytes.Repeat([]byte{7}, netmap.MaxEnvelopeSize)
	resp, err := c.api.HandInMap(ctx, &localapiv1.HandInMapRequest{Map: largest})
	if err != nil || resp.GetVersion() != 8 {
		t.Fatalf("%v, %v", resp, err)
	}
	s.node.mu.Lock()
	defer s.node.mu.Unlock()
	if !bytes.Equal(s.node.handedIn, largest) {
		t.Errorf("the node got %d bytes", len(s.node.handedIn))
	}
	for _, want := range []error{domain.ErrMapRefused, domain.ErrMapNotNewer} {
		s.node.handInErr = fmt.Errorf("%w: and why", want)
		s.node.mu.Unlock()
		_, err := c.api.HandInMap(ctx, &localapiv1.HandInMapRequest{Map: largest[:9]})
		s.node.mu.Lock()
		if RefusalIn(c.explain(err)).Code != want.Error() {
			t.Errorf("got %v, want %v", err, want)
		}
	}
}

func TestTheAdminAppWatchesServers(t *testing.T) {
	s := serve(t, me())
	s.node.news = make(chan blobs.ServerNews)
	c := dial(t, s.socket)
	ctx := context.Background()

	for name, servers := range map[string][]string{"none": nil, "no id": {"server one"}, "not in the map": {netmap.NodeID{2}.String()}} {
		stream, err := c.api.WatchServers(ctx, &localapiv1.WatchServersRequest{Servers: servers})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Recv(); RefusalIn(c.explain(err)).Code != "unknown_node" {
			t.Errorf("%s: %v, want ErrUnknownNode", name, err)
		}
	}

	stream, err := c.api.WatchServers(ctx, &localapiv1.WatchServersRequest{Servers: []string{netmap.NodeID{1}.String()}})
	if err != nil {
		t.Fatal(err)
	}
	sealed := blobs.SealedRequest{1, 2, 0xff}
	s.node.news <- blobs.ServerNews{MapVersion: 7}
	s.node.news <- blobs.ServerNews{MapVersion: 8, Waiting: map[netmap.NodeID]blobs.SealedRequest{{5}: sealed}}
	for _, want := range []*localapiv1.WatchServersResponse{
		{Server: netmap.NodeID{1}.String(), MapVersion: 7},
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
	s := serve(t, me())
	c := dial(t, s.socket)
	ctx := context.Background()

	keys, err := c.api.MakeKeys(ctx, &localapiv1.MakeKeysRequest{})
	if err != nil || string(keys.GetNodePublic()) != "its public file" {
		t.Errorf("%v, %v", keys, err)
	}
	first := &localapiv1.HandInFirstMapRequest{SpacePublic: []byte("the space"), Map: bytes.Repeat([]byte{7}, netmap.MaxEnvelopeSize)}
	resp, err := c.api.HandInFirstMap(ctx, first)
	if err != nil || resp.GetVersion() != 8 {
		t.Errorf("%v, %v", resp, err)
	}
	s.node.mu.Lock()
	defer s.node.mu.Unlock()
	if !bytes.Equal(s.node.trustFile, first.GetSpacePublic()) || !bytes.Equal(s.node.handedIn, first.GetMap()) {
		t.Errorf("the node got %q and a map of %d bytes", s.node.trustFile, len(s.node.handedIn))
	}
	s.node.joinErr = domain.ErrAlreadyInSpace
	s.node.mu.Unlock()
	_, errKeys := c.api.MakeKeys(ctx, &localapiv1.MakeKeysRequest{})
	_, errMap := c.api.HandInFirstMap(ctx, first)
	s.node.mu.Lock()
	if RefusalIn(c.explain(errKeys)).Code != "already_in_space" || RefusalIn(c.explain(errMap)).Code != "already_in_space" {
		t.Errorf("in a space: %v, %v", errKeys, errMap)
	}
}
