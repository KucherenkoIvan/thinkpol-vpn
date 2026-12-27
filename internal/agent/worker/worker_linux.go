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
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var (
	errStopped        = errors.New("worker: stopped by the supervisor")
	errSupervisorGone = errors.New("worker: the supervisor is gone")
)

// Run returns nil only when the supervisor says Stop. serve returning on its
// own is an error.
func Run(ctx context.Context, space netmap.SpaceID, serve Serve) error {
	control, err := connFromFD(ipc.ControlFD, "control")
	if err != nil {
		return err
	}
	defer func() { _ = control.Close() }()
	data, err := connFromFD(ipc.DataFD, "data")
	if err != nil {
		return err
	}
	defer func() { _ = data.Close() }()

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
	shared := newSharedListeners(data)
	defer shared.update(nil)
	ch := channels{config: make(chan []byte, 1), listeners: make(chan []SharedListener, 1), counters: make(chan ipc.SharedCounters, 1), reports: make(chan struct{}, 1), programs: make(chan Program, 64)}
	seeds := NewSeeds()
	asks := &p2pAsks{control: control, waiting: map[uint64]chan string{}}
	ch.p2p = asks.answered
	kept := &Kept{save: func(b []byte) { _ = control.Send(ipc.Message{Kind: ipc.KindKept, Payload: b}) }} // lost with the supervisor
	ch.kept = kept.set
	go readControl(control, shared, ch, seeds, cancel)
	go readData(data, shared, cancel)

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

func connFromFD(fd int, name string) (*ipc.Conn, error) {
	f := os.NewFile(uintptr(fd), name)
	if f == nil {
		return nil, fmt.Errorf("worker: no %s socket", name)
	}
	conn, err := ipc.FromFile(f)
	_ = f.Close()
	if err != nil {
		return nil, fmt.Errorf("worker: %s socket: %w", name, err)
	}
	return conn, nil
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
	programs  chan Program
	p2p       func(ipc.P2P)
	kept      func([]byte)
}

// latest replaces a pending value the serve loop hasn't taken. Only the
// control reader sends, so it never blocks.
func latest[T any](ch chan T, v T) {
	select {
	case <-ch:
	default:
	}
	ch <- v
}

// readData leaves EOF to the control socket; anything malformed ends the worker.
func readData(data *ipc.Conn, shared *sharedListeners, cancel context.CancelCauseFunc) {
	for {
		m, err := data.Receive()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				cancel(fmt.Errorf("worker: data socket: %w", err))
			}
			return
		}
		m.CloseFiles()
		if m.Kind != ipc.KindDatagrams {
			cancel(fmt.Errorf("worker: unexpected %v message on the data socket", m.Kind))
			return
		}
		if err := shared.datagrams(m.Payload); err != nil {
			cancel(fmt.Errorf("worker: %w", err))
			return
		}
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
		if err := deliver(m, control, shared, ch, seeds); err != nil {
			cancel(err)
			return
		}
	}
}

// An error from deliver ends the worker, with it as the cause.
func deliver(m ipc.Message, control *ipc.Conn, shared *sharedListeners, ch channels, seeds *Seeds) error {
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
		known := shared.update(ls)
		latest(ch.listeners, known)
		return answerListeners(control, known)
	case ipc.KindCounters:
		c, err := ipc.DecodeCounters(m)
		if err != nil {
			return fmt.Errorf("worker: %w", err)
		}
		latest(ch.counters, c)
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
	case ipc.KindStream:
		st, f, tf, err := ipc.DecodeStream(m)
		if err != nil {
			return fmt.Errorf("worker: %w", err)
		}
		h, err := streamHandoff(st, f, tf)
		if err != nil {
			return nil // that connection is lost, the rest goes on
		}
		shared.stream(st.Listener, h)
	default:
		m.CloseFiles()
		return fmt.Errorf("worker: unexpected %v message", m.Kind)
	}
	return nil
}

// answerListeners: the supervisor routes to this process, and serves a new listener,
// only once it has the answer (or, for the listener, StopTimeout passed).
func answerListeners(control *ipc.Conn, known []SharedListener) error {
	ids := make([]uint32, len(known))
	for i, l := range known {
		ids[i] = l.ID
	}
	ack, err := ipc.ListenersKnownMessage(ids)
	if err == nil {
		err = control.Send(ack)
	}
	if err != nil {
		return fmt.Errorf("worker: %w", err)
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

// streamHandoff closes the files either way.
func streamHandoff(st ipc.Stream, f, tf *os.File) (transport.StreamHandoff, error) {
	h := transport.StreamHandoff{Consumed: st.Consumed, TargetRead: st.TargetRead}
	conn, err := net.FileConn(f)
	_ = f.Close()
	if tf != nil {
		var terr error
		h.Target, terr = net.FileConn(tf)
		_ = tf.Close()
		err = errors.Join(err, terr)
	}
	h.Conn = conn
	if err != nil {
		h.Close()
		return transport.StreamHandoff{}, err
	}
	return h, nil
}
