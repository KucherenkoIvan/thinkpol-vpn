//go:build lab

package lab_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// joinRoleEnv makes this test binary, run in a node, one of joinRoles instead.
const joinRoleEnv = "THINKPOL_LAB_JOIN_ROLE"

var joinRoles = map[string]func(ctx context.Context, arg string) error{
	"machine": joinAsMachine, "watch": watchAsAdmin, "hand-in": handInAsAdmin,
}

func TestMain(m *testing.M) {
	role, ok := joinRoles[os.Getenv(joinRoleEnv)]
	if !ok {
		os.Exit(m.Run())
	}
	if err := role(context.Background(), os.Args[1]); err != nil {
		fmt.Println("failed:", err)
		os.Exit(1)
	}
}

func startRole(t *testing.T, n *lab.Node, role, arg string) *lab.Process {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return n.Start(t, "env", joinRoleEnv+"="+role, self, arg)
}

// joinAsMachine asks with keys of its own until the answer is final.
func joinAsMachine(ctx context.Context, link string) error {
	l, err := join.ParseLink(link)
	if err != nil {
		return err
	}
	wireGuard, mapKey := netmap.GenerateWireGuardKey().Public(), netmap.GenerateNodeKey().Public()
	fmt.Printf("code: %s\n", join.Code(l.Space, l.Server.Credential, wireGuard, mapKey))
	sealed, err := join.Request{WireGuardKey: wireGuard, MapKey: mapKey, Host: "laptop", LAN: true}.Seal(l.Admin)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	reg, err := agent.Transports(agent.TransportOptions{Log: log})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ask := join.Ask{Machine: join.MachineTag(wireGuard), Sealed: [join.SealedSize]byte(sealed)}
	return dataplane.AskToJoin(ctx, reg, l, ask, path.Options{Log: log}, func(a join.Answer) {
		fmt.Printf("answer: %v\n", a.Outcome)
		if a.Approval != nil {
			fmt.Printf("approved: %v %v\n", a.Approval.Node, a.Approval.IPv4)
		}
		if a.Outcome != join.Kept {
			cancel()
		}
	})
}

func localAPI() (localapiv1.LocalServiceClient, error) {
	conn, err := grpc.NewClient("unix:"+agent.DefaultAPISocket(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	return localapiv1.NewLocalServiceClient(conn), err
}

func watchAsAdmin(ctx context.Context, server string) error {
	api, err := localAPI()
	if err != nil {
		return err
	}
	stream, err := api.WatchServers(ctx, &localapiv1.WatchServersRequest{Servers: []string{server}})
	if err != nil {
		return err
	}
	for {
		news, err := stream.Recv()
		if err != nil {
			return err
		}
		var waiting []string
		for _, w := range news.GetWaiting() {
			waiting = append(waiting, w.GetPlace()+"="+base64.StdEncoding.EncodeToString(w.GetSealed()))
		}
		for _, sealed := range news.GetRecords() {
			fmt.Printf("record %s\n", base64.StdEncoding.EncodeToString(sealed))
		}
		fmt.Printf("map %d waiting [%s]\n", news.GetMapVersion(), strings.Join(waiting, " "))
	}
}

func handInAsAdmin(ctx context.Context, file string) error {
	api, err := localAPI()
	if err != nil {
		return err
	}
	envelope, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	_, err = api.HandInMap(ctx, &localapiv1.HandInMapRequest{Map: envelope})
	return err
}

// said waits for a line of p's output, or what re finds in one.
func said(t *testing.T, p *lab.Process, times int, re string) []string {
	t.Helper()
	var found []string
	lab.Eventually(t, 90*time.Second, func() error {
		all := regexp.MustCompile(`(?m)`+re).FindAllStringSubmatch(p.Output(), -1)
		if len(all) < times {
			return fmt.Errorf("%q was said %d times, want %d", re, len(all), times)
		}
		found = all[len(all)-1]
		return nil
	})
	return found
}

// joinSpace is a space made with `tpol-admin map build`, whose maps the test then builds
// itself, with places in them.
type joinSpace struct {
	signing    ed25519.PrivateKey
	last       netmap.Header
	recipients []netmap.Recipient // server-1 first
}

func (s *m0Space) keyField(t *testing.T, file string, f keyfile.Field) []byte {
	t.Helper()
	m := regexp.MustCompile(regexp.QuoteMeta(f.Name) + `: "?` + regexp.QuoteMeta(f.Prefix) + `([0-9a-f]+)`).FindSubmatch(s.file(t, "keys/"+file))
	if m == nil {
		t.Fatalf("no %s in %s", f.Name, file)
	}
	b, err := hex.DecodeString(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newJoinSpace(t *testing.T, s *m0Space, names ...string) *joinSpace {
	t.Helper()
	envelope, _ := s.build(t)
	j := &joinSpace{signing: s.keyField(t, "space.key", keyfile.SigningPrivateKey())}
	if len(j.signing) == ed25519.SeedSize {
		j.signing = ed25519.NewKeyFromSeed(j.signing)
	}
	m, err := netmap.Verify(envelope, netmap.Trust{SigningKey: j.signing.Public().(ed25519.PublicKey)})
	if err != nil {
		t.Fatal(err)
	}
	j.last = m.Header()
	for _, name := range names {
		key := netmap.NodePrivateKey(s.keyField(t, name+".key", keyfile.MapPrivateKey()))
		section, err := m.Open(key)
		if err != nil {
			t.Fatal(err)
		}
		j.recipients = append(j.recipients, netmap.Recipient{Key: key.Public(), Section: section})
	}
	return j
}

func (j *joinSpace) build(t *testing.T) []byte {
	t.Helper()
	j.last.Version++
	envelope, err := netmap.Build(j.signing, netmap.Contents{SpaceID: j.last.SpaceID, Version: j.last.Version,
		RecoveryKey: j.last.RecoveryKey, Blobs: j.last.Blobs, Recipients: j.recipients})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

func (j *joinSpace) version() string { return strconv.FormatUint(j.last.Version, 10) }

// place reserves a place, and gives its link through endpoint, a device's to the
// server.
func (j *joinSpace) place(endpoint netmap.Endpoint, admin netmap.NodePublicKey, until time.Time) (netmap.NodeID, join.Link) {
	secret := make([]byte, len(endpoint.Credential))
	_, _ = rand.Read(secret)
	until = until.Truncate(time.Second)
	server, p := &j.recipients[0].Section, netmap.Place{Node: netmap.NewNodeID(), Transport: endpoint.Transport, Credential: secret, Until: until}
	server.Places = append(server.Places, p)
	return p.Node, join.Link{
		Server: netmap.Endpoint{Transport: endpoint.Transport, Address: endpoint.Address, Credential: secret, Settings: endpoint.Settings},
		Space:  j.last.SpaceID, SigningKey: j.signing.Public().(ed25519.PublicKey), Admin: admin, Until: until,
	}
}

// approve makes the machine at the server's first place a peer of the server.
func (j *joinSpace) approve(r join.Request, v4, v6 netip.Addr) {
	server := &j.recipients[0].Section
	p, secret := server.Places[0], make([]byte, len(server.Places[0].Credential))
	_, _ = rand.Read(secret)
	server.Places = server.Places[1:]
	server.Inbound = append(server.Inbound, netmap.InboundLink{Peer: p.Node, Transport: p.Transport, Credential: secret,
		Previous: &netmap.PreviousCredential{Credential: p.Credential, Until: time.Now().Add(7 * 24 * time.Hour).Truncate(time.Second)}})
	server.Peers = append(server.Peers, netmap.Peer{ID: p.Node, WireGuardKey: r.WireGuardKey, Addresses: []netip.Addr{v4, v6},
		Paths: []netmap.Path{{FirstHop: p.Node}}})
}

// TestAMachineAsksToJoinByALink: a program with a link leaves its request at the
// server, which also forgets it in a restart; the admin's device hears of it
// through its local API, and hands in the map that makes the machine a node. All of
// it over the lab's links, with their delay and loss.
func TestAMachineAsksToJoinByALink(t *testing.T) {
	t.Parallel()
	for transport, spec := range map[string]string{linksettings.Reality: "/src/lab/maps/reality.yaml", linksettings.UDP: "/src/lab/maps/m0.yaml"} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			l := lab.Start(t, lab.Upstream().Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Camouflage))
			admin, laptop, server := l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node(lab.Server1)
			site := lab.StartCamouflage(t, l)[0]
			space := newM0Space(t, l.Node(lab.Router), server)
			space.spec = spec
			space.env = append(space.env, "CAMOUFLAGE_IPV4="+site.Addr().String())
			maps := newJoinSpace(t, space, "server-1", "device-a", "device-b")
			key := netmap.GenerateNodeKey()
			endpoints := maps.recipients[1].Section.Links[0].Endpoints
			endpoint := endpoints[slices.IndexFunc(endpoints, func(e netmap.Endpoint) bool { return e.Address.Addr().Is4() })]
			place, link := maps.place(endpoint, key.Public(), time.Now().Add(time.Hour))
			_, expired := maps.place(endpoint, key.Public(), time.Now().Add(-time.Minute))
			envelope := maps.build(t)
			space.install(t, server, "server-1", envelope)
			space.install(t, admin, "device-a", envelope)
			srv := startUp(t, server)
			startUp(t, admin)
			waitStatusFor(t, admin, 90*time.Second, nil, tunnelRunning, mapApplied(maps.version()), linkUp)

			start := func(l join.Link) *lab.Process {
				t.Helper()
				text, err := l.Encode()
				if err != nil {
					t.Fatal(err)
				}
				return startRole(t, laptop, "machine", text)
			}
			watch := startRole(t, admin, "watch", maps.recipients[0].Section.Node.ID.String())
			said(t, watch, 1, `^map `+maps.version()+` waiting \[\]$`)
			first := start(link)
			said(t, first, 1, `^answer: kept$`)
			second := start(link)
			said(t, second, 1, `^answer: used$`)

			sealed, err := base64.StdEncoding.DecodeString(said(t, watch, 1, `^map `+maps.version()+` waiting \[`+place.String()+`=(\S+)\]$`)[1])
			if err != nil {
				t.Fatal(err)
			}
			r, err := join.OpenRequest(key, sealed)
			if err != nil {
				t.Fatal(err)
			}
			if code := said(t, first, 1, `^code: (.*)$`)[1]; r.Host != "laptop" || code != join.Code(link.Space, link.Server.Credential, r.WireGuardKey, r.MapKey) {
				t.Fatalf("the admin sees %+v, whose code isn't the machine's %s", r, code)
			}

			if transport == linksettings.Reality {
				wrong := link
				wrong.Server.Credential = slices.Clone(link.Server.Credential)
				wrong.Server.Credential[0] ^= 1
				for name, l := range map[string]join.Link{"a wrong secret": wrong, "an expired one": expired} {
					p := start(l)
					said(t, p, 1, `the server didn't authenticate`) // its certificate was the site's own
					_ = p.Stop()
					if strings.Contains(p.Output(), "answer:") {
						t.Errorf("%s got an answer", name)
					}
				}
			}

			// The admin's device may hear of an empty list first, or of nothing.
			_ = srv.Stop()
			kept := strings.Count(first.Output(), "answer: kept")
			startUp(t, server)
			said(t, first, kept+1, `^answer: kept$`)

			v4, v6 := space.overlay(9)
			maps.approve(r, v4, v6)
			admin.WriteFile(t, "/tmp/approval.bin", maps.build(t))
			handIn := startRole(t, admin, "hand-in", "/tmp/approval.bin")
			if err := handIn.Err(); err != nil {
				t.Fatal(err)
			}
			if got := said(t, first, 1, `^approved: (\S+) (\S+)$`); got[1] != place.String() || !strings.HasPrefix(got[2], v4.String()+"/") {
				t.Errorf("approved as %v", got[1:])
			}
			if err := first.Err(); err != nil {
				t.Errorf("the machine's program: %v", err)
			}
			said(t, watch, 1, `^map `+maps.version()+` waiting \[\]$`)
		})
	}
}
