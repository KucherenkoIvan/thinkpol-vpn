//go:build linux && !android

package supervisor

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

type session struct {
	sup *Supervisor
	w   *worker
	p   *process
	// wired is nil where there is nothing to wire.
	wired     *wiring
	control   *ipc.Conn
	log       *slog.Logger
	ready     chan error // the worker's Ready
	gone      chan error // anything on the control socket after Ready
	sentSeeds map[[32]byte]bool
	// sentPrograms are the changes the process has had, by transport.
	sentPrograms map[string]uint64
	p2p          chan ipc.P2P
	kept         chan []byte // the last the worker sent
}

func newSession(sup *Supervisor, w *worker, p *process, wired *wiring, control *ipc.Conn, log *slog.Logger) *session {
	return &session{
		sup: sup, w: w, p: p, wired: wired, control: control, log: log,
		ready: make(chan error, 1), gone: make(chan error, 1),
		sentSeeds: map[[32]byte]bool{}, sentPrograms: map[string]uint64{},
		p2p: make(chan ipc.P2P, 256), kept: make(chan []byte, 1),
	}
}

// awaitReady returns stopped, with no error, for a worker being stopped before it is
// ready.
func (sn *session) awaitReady() (stopped bool, err error) {
	m, err := ipc.InitMessage(sn.sup.iso.initFor(sn.w))
	if err != nil {
		return false, err
	}
	if err := sn.control.Send(m); err != nil {
		return false, err
	}
	go sn.serveP2P()
	go sn.keep()
	go readControl(sn.control, sn.ready, sn.gone, sn.w.reported, func(envelope []byte) error { return sn.sup.opts.TakeMap(sn.w.space, envelope) }, sn.takeP2P, sn.takeKept)
	timer := time.NewTimer(sn.sup.opts.ReadyTimeout)
	defer timer.Stop()
	select {
	case err := <-sn.ready:
		if err != nil {
			return false, fmt.Errorf("before ready: %w", err)
		}
	case <-sn.p.gone:
		return false, fmt.Errorf("before ready: %w", sn.p.exit())
	case <-timer.C:
		return false, fmt.Errorf("not ready after %v", sn.sup.opts.ReadyTimeout)
	case <-sn.w.ctx.Done():
		return true, nil
	}
	return false, nil
}

func (sn *session) markReady() {
	sn.w.mu.Lock()
	sn.w.ready = true
	sn.w.readyAt = sn.sup.opts.now()
	sn.w.mu.Unlock()
	sn.log.Info("worker ready")
}

// serve is a ready worker process's event loop. It returns why the process ended: nil
// only when it exited cleanly after Stop.
func (sn *session) serve() error {
	if err := sn.sendInitial(); err != nil {
		return err
	}
	sn.markReady()
	for {
		select {
		case <-sn.p.gone:
			return sn.p.exit()
		case <-sn.w.listenersChanged:
			if err := sn.sendListeners(); err != nil {
				return sn.stuck("listeners", err)
			}
		case <-sn.w.gateChanged:
			if err := sn.connectGate(); err != nil {
				return sn.stuck("sockets to the gate", err)
			}
		case <-sn.w.programsChanged:
			if err := sn.sendPrograms(); err != nil {
				return sn.stuck("programs", err)
			}
		case <-sn.w.reportWanted:
			if sn.control.TrySend(ipc.Message{Kind: ipc.KindReport}) != nil {
				sn.w.reported(nil)
			}
		case <-sn.w.problemsChanged:
			if err := sn.sendProblems(); err != nil {
				return sn.stuck("the server's problems", err)
			}
		case err := <-sn.gone:
			if errors.Is(err, io.EOF) {
				// The worker has exited or is exiting: its own exit is the
				// reason.
				sn.sup.awaitExit(sn.p)
				return sn.p.exit()
			}
			// A protocol break while the worker still runs is the reason,
			// whatever its incidental exit code.
			_ = sn.control.Close()
			sn.sup.awaitExit(sn.p)
			return exitWith(ExitProtocolError, fmt.Errorf("socket: %w", err))
		case <-sn.w.notify:
			if err := sn.sendSeeds(); err != nil {
				return sn.stuck("blob seeds", err)
			}
			if err := sn.sendConfig(); err != nil {
				return sn.stuck("config", err)
			}
		case <-sn.w.egressChanged:
			// The root namespace's tables already follow the new egress,
			// whatever this one does; a failure is retried with the next
			// change, or in a fresh namespace.
			if err := sn.wired.followEgress(sn.sup.currentSpaceEgress(sn.w)); err != nil {
				sn.log.Error("the space's egress table", "err", err)
			}
		case <-sn.w.ctx.Done():
			return sn.stop()
		}
	}
}

func (sn *session) sendInitial() error {
	for _, step := range []struct {
		what string
		send func() error
	}{
		{"listeners", sn.sendListeners},
		{"sockets to the gate", sn.connectGate},
		{"blob seeds", sn.sendSeeds},
		{"what it kept", sn.sendKept},
		{"config", sn.sendConfig},
		{"programs", sn.sendPrograms},
		{"the server's problems", sn.sendProblems},
	} {
		if err := step.send(); err != nil {
			return sn.stuck(step.what, err)
		}
	}
	return nil
}

func (sn *session) stop() error {
	if err := sn.control.SendTimeout(ipc.Message{Kind: ipc.KindStop}, sn.sup.opts.StopTimeout); err != nil {
		sn.log.Warn("sending stop", "err", err)
		sn.p.kill()
		return exitWith(ExitKilled, fmt.Errorf("killed: %w", err))
	}
	if !sn.sup.awaitExit(sn.p) {
		return exitWith(ExitKilled, fmt.Errorf("killed: still running %v after stop", sn.sup.opts.StopTimeout))
	}
	return sn.p.err
}

// stuck: a control send that can't finish within StopTimeout means the worker stopped
// reading its socket, so it is killed rather than hold up SetSpaces, SetListeners or
// Close. After any other error the worker's own exit is the reason.
func (sn *session) stuck(what string, err error) error {
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		sn.sup.awaitExit(sn.p)
		return sn.p.exit()
	}
	return sn.unresponsive(fmt.Errorf("sending %s: %w", what, err))
}

func (sn *session) unresponsive(err error) error {
	_ = sn.control.Close()
	sn.p.kill()
	return exitWith(ExitUnresponsive, err)
}

func (sn *session) sendListeners() error {
	m, err := ipc.ListenersMessage(sn.sup.gate.workerListeners(transport.SpaceID(sn.w.space)))
	if err != nil {
		return err
	}
	return sn.control.SendTimeout(m, sn.sup.opts.StopTimeout)
}

// connectGate comes after the listeners: what the gate hands over names one. The worker
// has its ends, and they are closed here, before the gate has its own: what the gate
// sends must not be ours to close (ipc.Conn.SendOnly).
func (sn *session) connectGate() error {
	data, err := ipc.NewPair()
	if err != nil {
		return err
	}
	control, err := ipc.NewPair()
	if err != nil {
		ipc.Message{Files: data[:]}.CloseFiles()
		return err
	}
	theirs := [2]*os.File{data[0], control[0]}
	defer ipc.Message{Files: theirs[:]}.CloseFiles()
	m := ipc.Message{Kind: ipc.KindGate, Files: []*os.File{data[1], control[1]}}
	err = sn.control.SendTimeout(m, sn.sup.opts.StopTimeout)
	m.CloseFiles()
	if err != nil {
		return err
	}
	sn.sup.gate.connect(transport.SpaceID(sn.w.space), theirs)
	return nil
}

// sendSeeds sends each seed the process hasn't had; nothing of them is kept here.
func (sn *session) sendSeeds() error {
	seeds := sn.w.currentSeeds()
	if seeds == nil {
		return nil
	}
	for _, b := range seeds() {
		sum := sha256.Sum256(b)
		if sn.sentSeeds[sum] || len(b) == 0 || len(b) > ipc.MaxFileSize {
			continue
		}
		f, err := ipc.SealedFile("thinkpol-blob", b)
		if err != nil {
			return err
		}
		err = sn.control.SendTimeout(ipc.Message{Kind: ipc.KindBlob, Files: []*os.File{f}}, sn.sup.opts.StopTimeout)
		_ = f.Close()
		if err != nil {
			return err
		}
		sn.sentSeeds[sum] = true
	}
	return nil
}

// takeKept has one caller, so it never blocks.
func (sn *session) takeKept(b []byte) {
	select {
	case <-sn.kept:
	default:
	}
	sn.kept <- b
}

// keep writes no more than once a second, whatever the worker sends.
func (sn *session) keep() {
	if sn.sup.opts.Keep == nil {
		return
	}
	for {
		select {
		case b := <-sn.kept:
			sn.sup.opts.Keep(sn.w.space, b)
		case <-sn.p.gone:
			select {
			case b := <-sn.kept:
				sn.sup.opts.Keep(sn.w.space, b)
			default:
			}
			return
		}
		select {
		case <-time.After(time.Second):
		case <-sn.p.gone:
		}
	}
}

func (sn *session) sendKept() error {
	if sn.sup.opts.Kept == nil {
		return nil
	}
	b := sn.sup.opts.Kept(sn.w.space)
	if len(b) == 0 || 1+len(b) > ipc.MaxMessageSize {
		return nil
	}
	return sn.control.SendTimeout(ipc.Message{Kind: ipc.KindKept, Payload: b}, sn.sup.opts.StopTimeout)
}

func (sn *session) sendProblems() error {
	b := sn.w.currentProblems()
	if len(b) == 0 {
		return nil
	}
	return sn.control.SendTimeout(ipc.Message{Kind: ipc.KindProblems, Payload: b}, sn.sup.opts.StopTimeout)
}

func (sn *session) sendConfig() error {
	config := sn.w.currentConfig()
	if len(config) == 0 {
		return nil
	}
	if 1+len(config) <= ipc.MaxMessageSize {
		return sn.control.SendTimeout(ipc.ConfigMessage(config), sn.sup.opts.StopTimeout)
	}
	f, err := ipc.SealedFile("thinkpol-config", config)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return sn.control.SendTimeout(ipc.Message{Kind: ipc.KindConfig, Files: []*os.File{f}}, sn.sup.opts.StopTimeout)
}

// readControl reports the first message's outcome on ready, and later on gone what
// ended it, EOF included.
func readControl(conn *ipc.Conn, ready, gone chan<- error, reported func([]byte), takeMap func([]byte) error, p2p func(ipc.Message) error, kept func([]byte)) {
	m, err := conn.Receive()
	if err == nil && m.Kind != ipc.KindReady {
		m.CloseFiles()
		err = fmt.Errorf("unexpected %v message", m.Kind)
	}
	ready <- err
	if err != nil {
		return
	}
	for {
		m, err = conn.Receive()
		if err != nil {
			break
		}
		if m.Kind == ipc.KindMap {
			var envelope []byte
			if envelope, err = m.ReadFile(); err == nil {
				err = takeMap(envelope)
			}
			if err != nil {
				err = fmt.Errorf("a map from the worker: %w", err)
				break
			}
			continue
		}
		m.CloseFiles()
		if m.Kind == ipc.KindP2P {
			if err = p2p(m); err != nil {
				break
			}
			continue
		}
		if m.Kind == ipc.KindReport {
			reported(m.Payload)
			continue
		}
		if m.Kind == ipc.KindKept {
			kept(m.Payload)
			continue
		}
		err = fmt.Errorf("unexpected %v message", m.Kind)
		break
	}
	gone <- err // io.EOF means the worker's socket closed (it is exiting)
}
