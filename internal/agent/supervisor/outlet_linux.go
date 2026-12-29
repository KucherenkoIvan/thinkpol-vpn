//go:build linux && !android

package supervisor

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
)

// OutletOptions are of a member's machine that is an exit node.
type OutletOptions struct {
	// Interface, Allowed and Upstreams are config.json's egress settings; without Upstreams
	// the exit resolves no names.
	Interface string
	Allowed   []netip.Prefix
	Upstreams []netip.AddrPort
	// Pass lets OutletUID around the machine's own tunnel while it is called every few
	// seconds, or no longer.
	Pass func(on bool) error
	// Report gets how the members' traffic leaves, and nil once the node is no exit.
	Report func(*EgressInfo)
	Log    *slog.Logger
}

// Outlet runs the process of package outlet while the node is an exit.
type Outlet struct {
	opts OutletOptions
	end  func() // nil while the node is no exit
	conn atomic.Pointer[ipc.Conn]

	mu     sync.Mutex
	config OutletConfig
}

func NewOutlet(o OutletOptions) *Outlet {
	o.Log = o.Log.With("program", "outlet")
	return &Outlet{opts: o}
}

func (o *Outlet) Update(c dataplane.OutletConfig) {
	if len(c.Addresses) == 0 {
		if o.end != nil {
			o.end()
			o.end = nil
		}
		return
	}
	o.mu.Lock()
	o.config = OutletConfig{OutletConfig: c, Version: ipc.Version, Interface: o.opts.Interface, Allowed: o.opts.Allowed, Upstreams: o.opts.Upstreams}
	if conn := o.conn.Load(); conn != nil {
		if err := o.tell(conn); err != nil {
			o.opts.Log.Warn("the outlet can't be told", "err", err)
			_ = conn.Close() // it ends then, and the next one is
		}
	}
	o.mu.Unlock()
	if o.end == nil {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); o.keep(ctx) }()
		o.end = func() { cancel(); <-done; o.opts.Report(nil) }
	}
}

// tell: o.mu held.
func (o *Outlet) tell(conn *ipc.Conn) error {
	b, err := json.Marshal(o.config)
	if err != nil {
		return err
	}
	f, err := ipc.SealedFile("thinkpol-outlet", b)
	if err != nil {
		return err
	}
	m := ipc.Message{Kind: ipc.KindConfig, Files: []*os.File{f}}
	defer m.CloseFiles()
	return conn.SendTimeout(m, time.Second)
}

var datagrams = sync.Pool{New: func() any { return new(ipc.Datagrams) }}

func (o *Outlet) Send(bufs [][]byte, offset int) {
	conn := o.conn.Load()
	if conn == nil {
		return
	}
	m := datagrams.Get().(*ipc.Datagrams)
	defer datagrams.Put(m)
	m.Reset()
	for _, b := range bufs {
		if !m.Add(ipc.DatagramHeader{}, b[offset:]) {
			_ = conn.TrySendDatagrams(m)
			m.Reset()
			m.Add(ipc.DatagramHeader{}, b[offset:])
		}
	}
	_ = conn.TrySendDatagrams(m)
}

func (o *Outlet) keep(ctx context.Context) {
	var delay time.Duration
	for {
		began := time.Now()
		err := o.run(ctx)
		if ctx.Err() != nil {
			return
		}
		delay = DefaultBackoff.next(delay, time.Since(began))
		o.opts.Log.Warn("the outlet ended, starting it again", "err", err, "in", delay)
		o.opts.Report(&EgressInfo{Interface: o.opts.Interface, Err: EgressErrorOf(err)})
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// run returns why the process ended.
func (o *Outlet) run(ctx context.Context) error {
	defer func() { _ = o.opts.Pass(false) }()
	if err := o.opts.Pass(true); err != nil {
		return fmt.Errorf("%w: %w", errUplinkUnusable, err)
	}
	p, conn, says, err := startConfined("outlet", OutletUID, o.opts.Log)
	if err != nil {
		return err
	}
	heard := make(chan error, 1)
	var hearing sync.WaitGroup
	defer func() {
		o.conn.Store(nil)
		p.kill()
		_ = conn.Close()
		_ = says.Close()
		hearing.Wait()
	}()
	o.mu.Lock()
	answer := o.config.Answer
	err = o.tell(conn)
	o.conn.Store(conn)
	o.mu.Unlock()
	if err != nil {
		return err
	}
	hearing.Go(func() { heard <- o.hear(says, answer) })
	o.opts.Log.Info("the outlet runs", "pid", p.pid)
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-p.gone:
			return p.exit()
		case err := <-heard:
			if !errors.Is(err, io.EOF) {
				return err
			}
			heard = nil // its exit tells why
		case <-tick.C:
			if err := o.opts.Pass(true); err != nil {
				return fmt.Errorf("%w: %w", errUplinkUnusable, err)
			}
		}
	}
}

// hear takes what the outlet says as a stranger's: it may be taken over.
func (o *Outlet) hear(says io.Reader, answer func([]byte)) error {
	r := bufio.NewReaderSize(says, 256<<10)
	b := make([]byte, 1<<16)
	for {
		if _, err := io.ReadFull(r, b[:2]); err != nil {
			return err
		}
		m := b[:binary.BigEndian.Uint16(b)]
		if _, err := io.ReadFull(r, m); err != nil {
			return err
		}
		if len(m) == 0 || m[0] != '{' { // no IP version begins so
			answer(m)
			continue
		}
		var s EgressInfo
		if err := json.Unmarshal(m, &s); err != nil {
			return fmt.Errorf("what it says: %w", err)
		}
		if said := s.Uplink + string(s.Err); len(said) > 64 || strings.ContainsFunc(said, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return errors.New("what it says is no uplink's name")
		}
		s.Interface = o.opts.Interface
		o.opts.Report(&s)
	}
}
