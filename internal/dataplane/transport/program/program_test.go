package program_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program/programtest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

// badPrograms is testdata/bad under each name.
func badPrograms(t *testing.T, names ...string) map[string]string {
	t.Helper()
	built := buildFrom(t, "./testdata/bad", "bad")
	paths := map[string]string{}
	for _, name := range names {
		paths[name] = filepath.Join(filepath.Dir(built), name)
		if err := os.Link(built, paths[name]); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

func TestProgramThatDoesNotServe(t *testing.T) {
	t.Parallel()
	want := map[string]program.Reason{
		"exits": program.NoStart, "talks": program.NoStart, "serves-tcp": program.NoStart, "other-version": program.NoStart,
		"freezes": program.NoAnswer,
	}
	paths := badPrograms(t, "exits", "talks", "serves-tcp", "other-version", "freezes")
	for name, reason := range want {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProgram(t, paths[name])
			err := p.Run(t.Context(), func(program.Dial, *pluginv1.DescribeResponse) error { t.Error("it counted as running"); return nil })
			var ended *program.EndError
			if !errors.As(err, &ended) || ended.Reason != reason {
				t.Fatalf("ended with %v, want reason %s", err, reason)
			}
			if left, _ := os.ReadDir(p.Dir); len(left) > 0 {
				t.Errorf("left %v", left)
			}
		})
	}
}

// A stop doesn't wait for a program that has still not started.
func TestStopDuringTheStart(t *testing.T) {
	t.Parallel()
	p := newProgram(t, badPrograms(t, "never-starts")["never-starts"])
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	began := time.Now()
	_ = p.Run(ctx, func(program.Dial, *pluginv1.DescribeResponse) error { t.Error("it counted as running"); return nil })
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("it took %v", took)
	}
}

// A stop leaves a program the time to end its links in its own way.
func TestStopLetsTheLinksEnd(t *testing.T) {
	t.Parallel()
	p := newProgram(t, badPrograms(t, "says-goodbye")["says-goodbye"])
	tr := program.New("tested")
	goodbye := filepath.Join(t.TempDir(), "goodbye")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_ = p.Run(ctx, func(dial program.Dial, _ *pluginv1.DescribeResponse) error {
		defer cancel()
		c, err := dial()
		if err == nil {
			err = tr.Attach(ctx, c)
		}
		if err == nil {
			_, err = tr.Dial(ctx, "", transport.DialConfig{Settings: []byte(goodbye)})
		}
		if err != nil {
			t.Error(err)
		}
		return err
	})
	if _, err := os.Stat(goodbye); err != nil {
		t.Error(err)
	}
}

// takesOne is a program that takes one call at a time.
type takesOne struct {
	pluginv1.UnimplementedTransportServiceServer
}

func (takesOne) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{}, nil
}

func (takesOne) Link(stream pluginv1.TransportService_LinkServer) error {
	_ = stream.Send(&pluginv1.LinkResponse{})
	<-stream.Context().Done()
	return nil
}

// attached is a transport over a program that is server.
func attached(t *testing.T, server pluginv1.TransportServiceServer, opts ...grpc.ServerOption) *program.Transport {
	t.Helper()
	dir, err := os.MkdirTemp("", "tp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer(opts...)
	pluginv1.RegisterTransportServiceServer(s, server)
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	c, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	tr := program.New("tested")
	if err := tr.Attach(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Detach(errors.New("done")) })
	return tr
}

// The programs of both machines hear that a link is suspended before their call ends, also
// the one whose far end hangs up at once, and neither does of a link that is closed.
func TestProgramsHearOfASuspension(t *testing.T) {
	t.Parallel()
	network := memory.NewNetwork(memory.Stream)
	heard := make(chan bool, 4)
	plugin := func() *programtest.Plugin {
		return &programtest.Plugin{Over: network, OnSuspend: func(dialed bool) { heard <- dialed }}
	}
	listens, dials := attached(t, plugin()), attached(t, plugin())
	peer := transporttest.SymmetricPeer()
	ls, err := listens.Listen(t.Context(), transport.ListenConfig{Address: "here"}, transport.Admission{Peers: transport.NewPeerTable(peer.PeerLink)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ls.Close() }()
	ends := func() (near, far transport.Link) {
		near, err := dials.Dial(t.Context(), "here", transport.DialConfig{Credential: peer.Credential})
		if err == nil {
			far, _, err = ls.Accept(t.Context())
		}
		if err != nil {
			t.Fatal(err)
		}
		return near, far
	}
	near, far := ends()
	_, _ = near.Close(), far.Close()
	near, far = ends()
	for _, end := range []struct {
		dialed bool
		transport.Link
	}{{false, far}, {true, near}} {
		end.Link.(transport.Suspender).Suspend()
		if dialed := <-heard; dialed != end.dialed {
			t.Fatalf("the program that dialed heard: %v, want %v", dialed, end.dialed)
		}
	}
}

// deaf is a program that reads nothing of a link, and says when its call ended.
type deaf struct {
	takesOne
	ended chan struct{}
}

func (d deaf) Link(stream pluginv1.TransportService_LinkServer) error {
	defer close(d.ended)
	return d.takesOne.Link(stream)
}

// Suspending the link of a program that takes no packets waits for nothing, and its call ends.
func TestSuspendingALinkNobodyReads(t *testing.T) {
	t.Parallel()
	d := deaf{ended: make(chan struct{})}
	tr := attached(t, d, grpc.InitialWindowSize(64<<10))
	l, err := tr.Dial(t.Context(), "", transport.DialConfig{})
	if err != nil {
		t.Fatal(err)
	}
	blocked, closed := make(chan struct{}, 1024), make(chan struct{})
	go func() {
		defer close(closed)
		for l.WritePacket(make([]byte, transport.MaxPacketSize)) == nil {
			blocked <- struct{}{}
		}
	}()
	for wrote := true; wrote; {
		select {
		case <-blocked:
		case <-time.After(300 * time.Millisecond):
			wrote = false
		}
	}
	start := time.Now()
	l.(transport.Suspender).Suspend()
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("it took %v", took)
	}
	if err := l.WritePacket([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Errorf("a write after it: %v", err)
	}
	<-closed
	<-d.ended
}

func TestDialEndsWhenTheProgramTakesNoMoreCalls(t *testing.T) {
	t.Parallel()
	tr := attached(t, takesOne{}, grpc.MaxConcurrentStreams(1))
	if _, err := tr.Dial(t.Context(), "", transport.DialConfig{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := tr.Dial(ctx, "", transport.DialConfig{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%v, want the dial's own deadline", err)
	}
}

// Its links end with it, dials say why until the next start, and then work.
func TestCrashedProgramIsStartedAgain(t *testing.T) {
	t.Parallel()
	p := newProgram(t, badPrograms(t, "crashes")["crashes"])
	tr := program.New("tested")
	ctx, cancel := context.WithCancel(t.Context())
	ups, downs, kept := make(chan struct{}, 8), make(chan error, 8), make(chan struct{})
	go func() {
		defer close(kept)
		p.Keep(ctx, func(dial program.Dial, _ *pluginv1.DescribeResponse) error {
			c, err := dial()
			if err == nil {
				err = tr.Attach(ctx, c)
			}
			if err == nil {
				ups <- struct{}{}
			}
			return err
		}, func(why error) {
			tr.Detach(why)
			downs <- why
		})
	}()
	defer func() { cancel(); <-kept }()
	for range 2 {
		<-ups
		l, err := tr.Dial(ctx, "192.0.2.1:1", transport.DialConfig{Credential: []byte("x")})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.WritePacket([]byte("now")); err != nil {
			t.Fatal(err)
		}
		if _, err := l.ReadPacket(make([]byte, transport.MaxPacketSize)); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("a link of a crashed program: %v, want net.ErrClosed", err)
		}
		var ended *program.EndError
		if why := <-downs; !errors.As(why, &ended) || ended.Reason != program.Exited {
			t.Fatalf("down because of %v, want reason %s", why, program.Exited)
		}
		if _, err := tr.Dial(ctx, "192.0.2.1:1", transport.DialConfig{}); !errors.As(err, &ended) {
			t.Fatalf("a dial between two starts: %v, want what ended the program", err)
		}
	}
}

// A flood stops at what core holds of a link nobody reads, and the program still answers.
func TestFloodIsHeldBack(t *testing.T) {
	t.Parallel()
	tr := run(t, badPrograms(t, "floods")["floods"])
	var links []transport.Link
	for range 4 {
		l, err := tr.Dial(t.Context(), "192.0.2.1:1", transport.DialConfig{Credential: []byte("x")})
		if err != nil {
			t.Fatal(err)
		}
		links = append(links, l)
	}
	buf := make([]byte, transport.MaxPacketSize)
	for _, l := range links { // each link has its share while the ones before it stay unread
		for range 100 {
			if _, err := l.ReadPacket(buf); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, l := range links {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	}
}

// endsEveryLink is a program that ends each link with a status, before it is open.
type endsEveryLink struct {
	takesOne
	err error
}

func (p endsEveryLink) Link(pluginv1.TransportService_LinkServer) error { return p.err }

// A dial is refused only if the program says so: any other failure may pass.
func TestAProgramSaysThatTheFarEndRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"unauthenticated": {status.Error(codes.Unauthenticated, "it answered as another site"), true},
		"unavailable":     {status.Error(codes.Unavailable, "no route"), false},
		"no status":       {errors.New("no route"), false},
		"ended":           {nil, false},
	} {
		l, err := attached(t, endsEveryLink{err: tc.err}).Dial(t.Context(), "", transport.DialConfig{})
		if l != nil || err == nil || errors.Is(err, transport.ErrRefused) != tc.want {
			t.Errorf("%s: %v, want it refused: %v", name, err, tc.want)
		}
	}
}
