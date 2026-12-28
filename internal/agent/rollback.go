package agent

import (
	"errors"
	"fmt"
	"io"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

type RollbackReport struct {
	Parts     []HostPart
	RecordErr error
	next      nextStart
}

// NeedsRootError is a command refused because it isn't run as root (Why: what it
// changes or reads is the host's). Every such command returns this one type, for
// errors.As. It is in a file every OS builds because the CLI matches it on every
// OS.
type NeedsRootError struct{ Why string }

func (e *NeedsRootError) Error() string { return e.Why + ": " + howToBeRoot }

var (
	ErrRollbackNeedsRoot = &NeedsRootError{Why: "rollback changes the host's routing, firewall and resolvers"}
	errRollbackLeft      = errors.New("part of what a dead agent left is still on the host (above): fix what failed and run `thinkpol rollback` again")
	// Then a start in this boot may still follow a choice recorded up.
	errRollbackNotRecorded = errors.New("this boot's connect choice wasn't recorded (above): a service's next start in this boot may connect; fix what failed and run `thinkpol rollback` again")
)

// rollbackRefused is Rollback's error while another process holds the host's agent
// lock; nothing was touched.
type rollbackRefused struct{ Err error }

func (r rollbackRefused) Error() string {
	return "another thinkpol process holds the host: a running agent, or a service install, uninstall or rollback; " +
		"rollback only undoes what a dead agent left. An install, uninstall or rollback: run this again once it ends. " +
		"A running agent: `thinkpol kill-switch off` and `thinkpol disconnect` take its tunnel down, " +
		"or stop it (a stop leaves the kill switch in place) and run this again. The host lock: " + r.Err.Error()
}

func (r rollbackRefused) Unwrap() error { return r.Err }

// Rollback puts the host back to no tunnel after an agent died: the member choosing
// no tunnel over failing closed (docs/design/security.md, "Kill switch"). The
// report is nil when it is refused.
//
// It records the connect choice for this boot as down, which keeps the crash
// posture from coming back: a service that starts again in this boot comes up
// disconnected, and only the kill-switch toggle puts the kill switch back. That is
// recorded first, so a rollback cut short still settles it. Every part is tried
// whatever failed before. The settings of the node cfg locates only
// word the report.
func Rollback(p Platform, cfg Config) (*RollbackReport, error) {
	if err := Supported(false); err != nil {
		return nil, err
	}
	if !IsRoot() {
		return nil, ErrRollbackNeedsRoot
	}
	return rollback(p, cfg)
}

func rollback(p Platform, cfg Config) (*RollbackReport, error) {
	unlock, err := p.LockHost()
	if errors.Is(err, ErrAnotherAgent) {
		return nil, rollbackRefused{err}
	}
	if err != nil {
		return nil, err
	}
	defer unlock()
	r := &RollbackReport{RecordErr: p.ConnectRecord.Save(false), next: readNextStart(cfg)}
	server, device := p.clearHost()
	r.Parts = append(server, device...)
	return r, r.err()
}

func (r *RollbackReport) err() error {
	var errs []error
	if partsLeft(r.Parts) {
		errs = append(errs, errRollbackLeft)
	}
	if r.RecordErr != nil && !r.next.closedOff {
		errs = append(errs, errRollbackNotRecorded)
	}
	return errors.Join(errs...)
}

// nextStart is what a service's next start does after a rollback, for the report.
// idle: the map makes the node a server and its config.json a device, which
// carries nothing then and leaves the host alone. err: the node's settings can't
// be read, so none of it is known. A machine in no space has a device's zero one.
type nextStart struct {
	closedOff, idle, lan bool
	killSwitch           bool
	err                  error
}

func readNextStart(cfg Config) nextStart {
	cfg, err := readOwnerSettings(cfg)
	if err != nil {
		return nextStart{err: err}
	}
	if OutsideSpace(cfg) {
		return nextStart{}
	}
	st, err := LoadState(cfg)
	if err != nil {
		return nextStart{err: err}
	}
	d := domain.Settle(st.choices.Get(), cfg.Defaults, domain.SpaceChoices(st.Section))
	switch {
	case cfg.ClosedOff():
		return nextStart{closedOff: true}
	case !domain.Fits(false, st.Section):
		return nextStart{idle: true}
	case d.Mode == domain.ModeLAN:
		return nextStart{lan: true}
	}
	return nextStart{killSwitch: d.KillSwitch}
}

func (r *RollbackReport) Print(w io.Writer) error {
	if r == nil {
		return nil
	}
	var lines []string
	for _, p := range r.Parts {
		for _, u := range p.Undone {
			lines = append(lines, "undid: "+u)
		}
		if p.Err != nil {
			lines = append(lines, fmt.Sprintf("LEFT: %s: %v", p.What, p.Err))
		} else {
			lines = append(lines, "none left: "+p.What)
		}
	}
	lines = append(lines, r.recordLine())
	if !partsLeft(r.Parts) {
		lines = append(lines, r.directLine())
	}
	for _, l := range lines {
		if _, err := fmt.Fprintln(w, l); err != nil {
			return err
		}
	}
	return nil
}

func (r *RollbackReport) recordLine() string {
	switch {
	case r.next.closedOff && r.RecordErr != nil:
		return fmt.Sprintf("not recorded: this boot's connect choice: %v; a node that runs closed off doesn't read it", r.RecordErr)
	case r.next.closedOff:
		return "recorded: disconnected, as this boot's connect choice; a node that runs closed off doesn't read it"
	case r.RecordErr != nil:
		line := fmt.Sprintf("NOT RECORDED: this boot's connect choice: %v; a service's next start in this boot may connect", r.RecordErr)
		if r.next.lan || r.next.idle {
			return line
		}
		return line + " and put the kill switch back"
	}
	return "recorded: disconnected, as this boot's connect choice: " +
		"a service's next start in this boot comes up disconnected (`thinkpol connect` connects it again)"
}

func (r *RollbackReport) directLine() string {
	const direct = "the host has no tunnel: traffic goes direct"
	switch {
	case r.next.closedOff:
		return direct + " until a service's next start serves the space again"
	case r.next.idle:
		return direct + "; a service's next start carries nothing: the map asks for what only a node that runs closed off does, " +
			"and config.json has no \"isolation\""
	case r.RecordErr != nil:
		return direct
	case r.next.err != nil:
		return fmt.Sprintf("%s; a service's next start in this boot puts the kill switch back, in the down shape, "+
			"if its toggle is on (the node's settings can't be read: %v)", direct, r.next.err)
	case r.next.killSwitch:
		return direct + " until a service's next start in this boot puts the kill switch back, in the down shape: " +
			"its toggle is on (`thinkpol kill-switch off` once the agent runs)"
	}
	why := "the kill switch's toggle is off"
	if r.next.lan {
		why = "mode lan has no kill switch"
	}
	return direct + ", and stays so at a service's next start in this boot: " + why
}
