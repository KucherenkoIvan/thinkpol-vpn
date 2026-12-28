//go:build linux && !android

package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var (
	errStopped        = errors.New("worker: stopped by the supervisor")
	errSupervisorGone = errors.New("worker: the supervisor is gone")
)

// Run returns nil only when the supervisor says Stop. serve returning on its
// own is an error.
func Run(ctx context.Context, space netmap.SpaceID, serve Serve) error {
	control, err := ipc.FromFD(ipc.ControlFD, "control")
	if err != nil {
		return fmt.Errorf("worker: %w", err)
	}
	defer func() { _ = control.Close() }()
	m, err := control.Receive()
	if err != nil {
		return fmt.Errorf("worker: waiting for init: %w", err)
	}
	m.CloseFiles()
	init, err := ipc.DecodeInit(m)
	if err != nil {
		return fmt.Errorf("worker: %w", err)
	}
	if init.Space != space.String() {
		return fmt.Errorf("worker: started for space %s, initialized for %s", space, init.Space)
	}
	if err := sandbox(init); err != nil {
		return fmt.Errorf("worker: sandbox: %w", err)
	}
	if err := control.Send(ipc.Message{Kind: ipc.KindReady}); err != nil {
		return fmt.Errorf("worker: %w", err)
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	gate := &gateLink{}
	defer gate.close()
	shared := newSharedListeners(gate)
	defer shared.update(nil)
	ch := channels{config: make(chan []byte, 1), listeners: make(chan []SharedListener, 1), counters: make(chan ipc.SharedCounters, 1), reports: make(chan struct{}, 1), problems: make(chan []byte, 1), programs: make(chan Program, 64)}
	seeds := NewSeeds()
	asks := &p2pAsks{control: control, waiting: map[uint64]chan string{}}
	ch.p2p = asks.answered
	kept := &Kept{save: func(b []byte) { _ = control.Send(ipc.Message{Kind: ipc.KindKept, Payload: b}) }} // lost with the supervisor
	ch.kept = kept.set
	ch.gate = func(m ipc.Message) error { return gate.connect(m, shared, ch.counters) }
	go readControl(control, shared, ch, seeds, cancel)

	err = serve(ctx, Session{
		Space:          space,
		Interface:      init.Interface,
		Addrs:          init.Addrs,
		Gateways:       init.Gateways,
		Config:         ch.config,
		Listeners:      ch.listeners,
		SharedDrops:    shared.drops,
		SharedCounters: ch.counters,
		ReportAsked:    ch.reports,
		Problems:       ch.problems,
		Report:         func(b []byte) error { return control.Send(ipc.Message{Kind: ipc.KindReport, Payload: b}) },
		HandMap:        func(envelope []byte) error { return handMap(control, envelope) },
		AllowP2P:       asks.allow,
		Kept:           kept,
		Programs:       ch.programs,
		Seeds:          seeds,
	})
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errStopped):
		return nil
	case err != nil:
		return fmt.Errorf("worker: %w", err)
	case cause != nil:
		return cause
	}
	return errors.New("worker: the data plane stopped on its own")
}

func handMap(control *ipc.Conn, envelope []byte) error {
	f, err := ipc.SealedFile("thinkpol-map", envelope)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return control.Send(ipc.Message{Kind: ipc.KindMap, Files: []*os.File{f}})
}

func (k *Kept) set(b []byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.b = b
}

type channels struct {
	config    chan []byte
	listeners chan []SharedListener
	counters  chan ipc.SharedCounters
	reports   chan struct{}
	problems  chan []byte
	programs  chan Program
	p2p       func(ipc.P2P)
	kept      func([]byte)
	gate      func(ipc.Message) error
}

// latest replaces a pending value the serve loop hasn't taken. It never blocks.
func latest[T any](ch chan T, v T) {
	select {
	case <-ch:
	default:
	}
	select {
	case ch <- v:
	default: // another sender was first
	}
}

func readControl(control *ipc.Conn, shared *sharedListeners, ch channels, seeds *Seeds, cancel context.CancelCauseFunc) {
	for {
		m, err := control.Receive()
		switch {
		case errors.Is(err, io.EOF):
			cancel(errSupervisorGone)
			return
		case err != nil:
			cancel(err)
			return
		}
		if err := deliver(m, shared, ch, seeds); err != nil {
			cancel(err)
			return
		}
	}
}

// An error from deliver ends the worker, with it as the cause.
func deliver(m ipc.Message, shared *sharedListeners, ch channels, seeds *Seeds) error {
	switch m.Kind {
	case ipc.KindStop:
		m.CloseFiles()
		return errStopped
	case ipc.KindConfig:
		config, err := readConfig(m)
		if err != nil {
			return fmt.Errorf("worker: config: %w", err)
		}
		latest(ch.config, config)
	case ipc.KindBlob:
		// Held before the next message (the config naming it) is read.
		b, err := m.ReadFile()
		if err != nil {
			return fmt.Errorf("worker: blob: %w", err)
		}
		seeds.Add(b)
	case ipc.KindListeners:
		m.CloseFiles()
		ls, err := ipc.DecodeListeners(m)
		if err != nil {
			return fmt.Errorf("worker: %w", err)
		}
		latest(ch.listeners, shared.update(ls))
	case ipc.KindGate:
		return ch.gate(m)
	case ipc.KindProgram:
		return deliverProgram(m, ch.programs)
	case ipc.KindP2P:
		m.CloseFiles()
		return deliverP2P(m, ch.p2p)
	case ipc.KindKept:
		m.CloseFiles()
		ch.kept(m.Payload)
	case ipc.KindReport:
		m.CloseFiles()
		latest(ch.reports, struct{}{})
	case ipc.KindProblems:
		m.CloseFiles()
		latest(ch.problems, m.Payload)
	default:
		m.CloseFiles()
		return fmt.Errorf("worker: unexpected %v message", m.Kind)
	}
	return nil
}

func deliverP2P(m ipc.Message, to func(ipc.P2P)) error {
	d, err := ipc.DecodeP2P(m)
	if err != nil {
		return fmt.Errorf("worker: %w", err)
	}
	to(d)
	return nil
}

func deliverProgram(m ipc.Message, to chan<- Program) error {
	got, f, err := ipc.DecodeProgram(m)
	p := Program{Transport: got.Transport, Why: got.Why}
	if f != nil {
		p.Conn, err = net.FileConn(f)
		_ = f.Close()
	}
	if err != nil {
		return fmt.Errorf("worker: %w", err)
	}
	select {
	case to <- p:
		return nil
	default:
		return errors.New("worker: the transports' programs start faster than they are taken")
	}
}

// A memfd is read from offset 0, not from the file's current position: the
// supervisor wrote it.
func readConfig(m ipc.Message) ([]byte, error) {
	defer m.CloseFiles()
	if len(m.Files) == 0 {
		return m.Payload, nil
	}
	f := m.Files[0]
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return io.ReadAll(io.NewSectionReader(f, 0, fi.Size()))
}
