//go:build linux && !android

package outlet

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime/debug"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

// Run is the outlet's process. It ends with the one that started it.
func Run(log *slog.Logger) error {
	control, err := ipc.FromFD(ipc.ControlFD, "control")
	if err != nil {
		return fmt.Errorf("outlet: %w", err)
	}
	defer func() { _ = control.Close() }()
	if err := program.WithoutRights(); err != nil {
		return fmt.Errorf("outlet: %w", err)
	}
	debug.SetMemoryLimit(400 << 20) // the kernel gives it 512 MB, and garbage is as much as the buffers
	_, _ = unix.FcntlInt(ipc.SaysFD, unix.F_SETPIPE_SZ, 1<<20)
	s := newSays(os.NewFile(ipc.SaysFD, "says"))
	o, err := newOutlet(s.packet, log)
	if err != nil {
		return fmt.Errorf("outlet: %w", err)
	}
	p := &process{o: o, says: s, log: log}
	changed, err := netcfg.WatchNetlink(context.Background(), -1, matters, unix.RTNLGRP_LINK,
		unix.RTNLGRP_IPV4_IFADDR, unix.RTNLGRP_IPV6_IFADDR, unix.RTNLGRP_IPV4_ROUTE, unix.RTNLGRP_IPV6_ROUTE)
	if err != nil {
		return fmt.Errorf("outlet: %w", err)
	}
	go func() {
		for range changed {
			p.look(nil)
		}
		_ = control.Close() // blind, it must not go on
	}()
	for {
		m, err := control.Receive()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err == nil {
			err = p.obey(m)
		}
		if err != nil {
			return fmt.Errorf("outlet: %w", err)
		}
	}
}

type process struct {
	o    *outlet
	says *says
	log  *slog.Logger

	mu     sync.Mutex
	config *supervisor.OutletConfig
	failed string // the last look's
}

func (p *process) obey(m ipc.Message) error {
	switch m.Kind {
	case ipc.KindDatagrams:
		return ipc.EachRun(m.Payload, func(_ ipc.DatagramHeader, packets [][]byte) {
			for _, b := range packets {
				p.o.take(b)
			}
		})
	case ipc.KindConfig:
		b, err := m.ReadFile()
		if err != nil {
			return err
		}
		var c supervisor.OutletConfig
		if err := json.Unmarshal(b, &c); err != nil || c.Version != ipc.Version {
			return fmt.Errorf("orders of version %d, want %d: %w", c.Version, ipc.Version, err)
		}
		p.look(&c)
		return nil
	}
	m.CloseFiles()
	return fmt.Errorf("unexpected %v message", m.Kind)
}

// look takes the machine's network as it is now, with new orders or the last.
func (p *process) look(c *supervisor.OutletConfig) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c != nil {
		p.config = c
	}
	if p.config == nil {
		return
	}
	n, err := findNetwork(p.config.Interface, p.config.Addresses)
	p.o.set(*p.config, n)
	if failed := fmt.Sprint(err); failed != p.failed {
		if err != nil {
			p.log.Warn("members can't get out", "err", err)
		}
		p.failed = failed
	}
	p.says.uplink(supervisor.EgressInfo{Uplink: n.Uplink, IPv4: n.IPv4, IPv6: n.IPv6, Err: supervisor.EgressErrorOf(err)})
}

// says writes to the process that started this one, each message after its length: a packet,
// or an EgressInfo's JSON. Whoever has one waits while too much is unwritten.
type says struct {
	mu      sync.Mutex
	changed sync.Cond
	unsaid  []byte
}

const maxUnsaid = 512 << 10

func newSays(f *os.File) *says {
	s := &says{}
	s.changed.L = &s.mu
	go func() {
		var b []byte
		for {
			s.mu.Lock()
			for len(s.unsaid) == 0 {
				s.changed.Wait()
			}
			b, s.unsaid = s.unsaid, b[:0]
			s.mu.Unlock()
			s.changed.Broadcast()
			_, _ = f.Write(b) // a reader that is gone ends this process too
		}
	}()
	return s
}

func (s *says) packet(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.unsaid) > maxUnsaid {
		s.changed.Wait()
	}
	s.unsaid = append(binary.BigEndian.AppendUint16(s.unsaid, uint16(len(b))), b...)
	s.changed.Broadcast()
}

func (s *says) uplink(e supervisor.EgressInfo) {
	if b, err := json.Marshal(e); err == nil {
		s.packet(b)
	}
}
