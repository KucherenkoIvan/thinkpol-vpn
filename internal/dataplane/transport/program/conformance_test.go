package program_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program/programtest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

// TestConformance is the suite of every transport, over examples/transport-go or, with
// make plugin-test, over any other program (docs/writing-a-transport.md).
func TestConformance(t *testing.T) {
	path := os.Getenv("THINKPOL_PLUGIN")
	if path == "" {
		path = build(t, "transport-go")
	}
	var last atomic.Int64
	settings := func(variable string, n int64) []byte {
		return []byte(strings.ReplaceAll(os.Getenv(variable), "{n}", strconv.FormatInt(n, 10)))
	}
	// Two machines: one listens, the other dials.
	listens, dials := run(t, path), run(t, path)
	transporttest.Run(t, transporttest.Harness{
		Listen: func(t *testing.T, address string, peers transport.Peers, camouflage transport.Camouflage) (transport.Listener, transporttest.Endpoint) {
			if address == "" {
				address = freeAddress(t, &last)
			}
			_, port, _ := net.SplitHostPort(address)
			n, _ := strconv.ParseInt(port, 10, 64)
			l, err := listens.Listen(context.Background(), transport.ListenConfig{Address: address, Settings: settings("THINKPOL_PLUGIN_LISTEN_SETTINGS", n)},
				transport.Admission{Peers: peers, Camouflage: camouflage})
			if err != nil {
				t.Fatal(err)
			}
			return l, transporttest.Endpoint{Address: address, Settings: settings("THINKPOL_PLUGIN_DIAL_SETTINGS", n)}
		},
		Dialer:         dials,
		Transport:      dials,
		KeepsTwo:       true,
		HidesStrangers: true,
		Refused: []transport.Shaping{
			{Padding: transporttest.Buckets(1280)},
			{BatchWindow: time.Millisecond},
			{Jitter: time.Millisecond},
			{CoverInterval: time.Second},
		},
	})
}

// hangsUp is a network whose listeners hang up on strangers, as a stream transport's do.
type hangsUp struct {
	transport.Transport
	dialed sync.Map // links, by their address
}

func (n *hangsUp) Dialer() transport.Dialer { return n }

func (n *hangsUp) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	l, err := n.Transport.Dialer().Dial(ctx, endpoint, cfg)
	if err == nil {
		n.dialed.Store(l.LocalAddr(), l)
	}
	return l, err
}

func (n *hangsUp) Listen(ctx context.Context, cfg transport.ListenConfig, a transport.Admission) (transport.Listener, error) {
	return n.Transport.Listen(ctx, cfg, transport.Admission{Peers: a.Peers, Camouflage: n})
}

func (n *hangsUp) Datagram(_ []byte, from net.Addr) {
	if l, ok := n.dialed.Load(from); ok {
		_ = l.(transport.Link).Close()
	}
}

func (n *hangsUp) Stream(net.Conn, []byte) {}

// TestConformanceInProcess is the suite over a plugin of this process, whose links refuse to
// be suspended when they are told to.
func TestConformanceInProcess(t *testing.T) {
	network := &hangsUp{Transport: memory.NewNetwork(memory.Stream)}
	dialing := &programtest.Plugin{Over: network}
	listens, dials := attached(t, &programtest.Plugin{Over: network}), attached(t, dialing)
	var last atomic.Int64
	transporttest.Run(t, transporttest.Harness{
		Listen: func(t *testing.T, address string, peers transport.Peers, camouflage transport.Camouflage) (transport.Listener, transporttest.Endpoint) {
			if address == "" {
				address = fmt.Sprint("listener ", last.Add(1))
			}
			l, err := listens.Listen(context.Background(), transport.ListenConfig{Address: address}, transport.Admission{Peers: peers, Camouflage: camouflage})
			if err != nil {
				t.Fatal(err)
			}
			return l, transporttest.Endpoint{Address: address}
		},
		Dialer:         dials,
		Transport:      dials,
		KeepsTwo:       true,
		HidesStrangers: true,
		Refuse:         dialing.Refuse,
	})
}

// freeAddress has a port below those the system gives to connections, which the suite's
// own would take otherwise.
func freeAddress(t testing.TB, last *atomic.Int64) string {
	t.Helper()
	for range 1000 {
		address := fmt.Sprintf("127.0.0.1:%d", 20000+(int64(os.Getpid())*37+last.Add(1))%10000)
		if l, err := net.Listen("tcp", address); err == nil {
			_ = l.Close()
			return address
		}
	}
	t.Fatal("no free port")
	return ""
}

// build makes the program of an example.
func build(t testing.TB, name string) string {
	t.Helper()
	return buildFrom(t, "./"+filepath.Join("..", "..", "..", "..", "examples", name), name)
}

func buildFrom(t testing.TB, from, name string) string {
	t.Helper()
	if os.Getenv("THINKPOL_LAB") != "" {
		t.Skip("a lab node has no go: make test runs this")
	}
	out := filepath.Join(t.TempDir(), name)
	if b, err := exec.Command("go", "build", "-o", out, from).CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, b)
	}
	return out
}

func newProgram(t testing.TB, path string) *program.Program {
	t.Helper()
	dir, err := os.MkdirTemp("", "tp") // t.TempDir's paths are too long for a socket's
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return &program.Program{Path: path, Dir: dir, Log: slog.New(slog.NewTextHandler(t.Output(), nil))}
}

// run keeps the program running until the test ends, and returns its transport once
// it's up.
func run(t testing.TB, path string) *program.Transport {
	t.Helper()
	p := newProgram(t, path)
	tr := program.New("tested")
	if options := os.Getenv("THINKPOL_PLUGIN_OPTIONS"); options != "" {
		if err := tr.Configure(json.RawMessage(options)); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	up, ended := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(ended)
		err := p.Run(ctx, func(dial program.Dial, _ *pluginv1.DescribeResponse) error {
			c, err := dial()
			if err == nil {
				err = tr.Attach(ctx, c)
			}
			if err == nil {
				up <- nil
			}
			return err
		})
		tr.Detach(err)
		if ctx.Err() == nil {
			select {
			case up <- err:
			default:
				t.Errorf("the program ended during the tests: %v", err)
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-ended
	})
	if err := <-up; err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return tr
}
