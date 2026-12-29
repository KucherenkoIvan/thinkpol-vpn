package domain

import (
	"fmt"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const (
	// refusedInARow is how many times in a row the server has to answer as
	// somebody else before the link counts as dead.
	refusedInARow = 3
	// afterEnd is how long past the link's end a machine that was off may still
	// find that it was approved: its place stays for this long after an
	// approval. One that was waiting all along would have heard of it, but for a
	// connection lost just then (waitingAfterEnd).
	afterEnd        = 7 * 24 * time.Hour
	waitingAfterEnd = 10 * time.Minute

	joinRetryMin = 2 * time.Second
	joinRetryMax = time.Minute
)

type JoinRequest struct {
	Link string
	// Name empty is the host's.
	Name        string
	LAN, Tunnel bool
	// KillSwitch is ignored without Tunnel.
	KillSwitch bool
	// ConnectOnBoot and AllowLocalNetwork are what the member had chosen before the machine
	// left the link's space to join it anew. They are chosen again at once and no part of a
	// saved join record.
	ConnectOnBoot, AllowLocalNetwork *bool
}

// Mode is what a machine that joins starts in, if its section gives the tunnel or not.
func (r JoinRequest) Mode(tunnel bool) Mode {
	if r.Tunnel && tunnel {
		return ModeTunnel
	}
	return ModeLAN
}

// Choices are the first a member makes in a space, on a machine where before was chosen: a
// kill switch that is on stays on, and one that was asked for is there for when the section
// gives the tunnel later.
func (r JoinRequest) Choices(before Choices, tunnel bool) Choices {
	if !r.Tunnel {
		return Choices{Mode: new(ModeLAN)}
	}
	return Choices{Mode: new(r.Mode(tunnel)), KillSwitch: new(r.KillSwitch || before.KillSwitch != nil && *before.KillSwitch)}
}

// JoinKeys are what a machine makes to join by.
type JoinKeys struct {
	Map       netmap.NodePrivateKey
	WireGuard netmap.WireGuardPrivateKey
}

// JoinRecord is what a joining goes on from after a restart. Without a link it has the
// keys of the computer that a space begins on, which waits for its first map.
type JoinRecord struct {
	JoinRequest
	JoinKeys
	// Node is that computer's id. One that joins by a link gets its id from the admin.
	Node netmap.NodeID
	// Kept: the server had the join request once, so it may have been approved
	// since, however the link looks now.
	Kept bool
}

type JoinState uint8

const (
	JoinConnecting JoinState = iota + 1
	JoinWaiting
	JoinApproved
	// The rest are final.
	JoinJoined
	JoinUsed
	JoinDeclined
	// JoinEnded: or this machine's clock is wrong, which looks the same.
	JoinEnded
)

func (s JoinState) String() string {
	switch s {
	case JoinConnecting:
		return "connecting"
	case JoinWaiting:
		return "waiting"
	case JoinApproved:
		return "approved"
	case JoinJoined:
		return "joined"
	case JoinUsed:
		return "used"
	case JoinDeclined:
		return "declined"
	case JoinEnded:
		return "ended"
	}
	return "unknown"
}

func (s JoinState) Final() bool { return s >= JoinJoined }

// JoinFailure is what the last try failed with, while the joining goes on; 0 with nothing.
type JoinFailure uint8

const (
	// JoinUnreachable: the link's server, or home computer, doesn't answer.
	JoinUnreachable JoinFailure = iota + 1
	// JoinNoMap: it is reached, and the first map doesn't come.
	JoinNoMap
)

type JoinProgress struct {
	State   JoinState
	Failure JoinFailure
	// FailedAt is when the last try ended with Failure.
	FailedAt time.Time
	// JoinCode is empty until the server keeps the join request.
	JoinCode string
	Until    time.Time
}

// Joining is one machine's way into a space, by one link or as the computer it begins on.
type Joining struct {
	record   JoinRecord
	link     join.Link
	progress JoinProgress
	// deadline is when asking the server is over; refused and retry count since the
	// server was asked and since the joining began.
	deadline time.Time
	refused  int
	retry    time.Duration
	// unanswered: dialed since the last answer.
	unanswered bool
}

// ResumeJoining goes on from r.
func ResumeJoining(r JoinRecord) (*Joining, error) {
	link, err := join.ParseLink(r.Link)
	if err != nil {
		return nil, err
	}
	return &Joining{record: r, link: link, progress: JoinProgress{State: JoinConnecting, Until: link.Until}}, nil
}

// StoppedJoining is over, and has r's keys for the same link. Its request was withdrawn.
func StoppedJoining(r JoinRecord) *Joining {
	r.Kept = false
	return &Joining{record: r, progress: JoinProgress{State: JoinEnded}}
}

// BeginSpace is the way in of the computer that a space begins on: no link and nobody to
// wait for, only r's keys until TakeFirstMap.
func BeginSpace(r JoinRecord) *Joining { return &Joining{record: r} }

// TakeFirstMap opens the map that makes the machine a node; nil j is one without keys.
// What the map has it do is as if the member had asked for that by a link. in are the spaces
// it is in; one that a crash left unreadable is written anew. A map without links begins a
// space alone: no tunnel, as nothing would carry it.
func (j *Joining) TakeFirstMap(trust netmap.Trust, envelope []byte, transports []string, in Spaces) (*netmap.Map, error) {
	if s := in.Find(trust.SpaceID); s != nil && !s.Unreadable {
		return nil, ErrAlreadyInSpace
	}
	if j == nil {
		return nil, fmt.Errorf("%w: this machine made no keys for it", ErrMapRefused)
	}
	m, section, err := OpenMap(envelope, trust, j.record.Map, j.record.Node)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMapRefused, err)
	}
	if !Fits(false, section) {
		return nil, fmt.Errorf("%w: it asks this machine to serve", ErrMapRefused)
	}
	if transports != nil && len(section.Links) > 0 && !slices.ContainsFunc(section.Links, func(l netmap.Link) bool {
		return slices.ContainsFunc(l.Endpoints, func(e netmap.Endpoint) bool { return slices.Contains(transports, e.Transport) })
	}) {
		return nil, ErrConfigDiffers
	}
	j.record.JoinRequest = JoinRequest{LAN: section.Node.LAN, Tunnel: section.Node.Tunnel && len(section.Links) > 0, KillSwitch: true}
	return m, nil
}

// Join is the joining that r asks for, on a machine that is in the spaces in and whose
// config.json lists transports (nil: it has none and takes any). It is j itself while the same link is under way.
// Another link replaces j, which may be nil. The same link after its end is tried again as
// the machine the server may know; else it is a new one, with the fresh keys.
func (j *Joining) Join(r JoinRequest, transports []string, in Spaces, fresh JoinKeys) (*Joining, error) {
	link, err := join.ParseLink(r.Link)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadLink, err)
	}
	if !r.LAN && !r.Tunnel {
		return nil, ErrNothingAsked
	}
	if r.Name != "" {
		if err := netmap.CheckLabel(r.Name); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrBadJoinName, err)
		}
	}
	if transports != nil && !slices.Contains(transports, link.Server.Transport) {
		return nil, ErrConfigDiffers
	}
	// The last, as the member may leave that space for the link.
	if s := in.Find(link.Space); s != nil {
		return nil, &InSpaceAlreadyError{Space: *s}
	}
	if r.Link, err = link.Encode(); err != nil {
		return nil, err
	}
	next := JoinRecord{JoinRequest: r, JoinKeys: fresh}
	switch {
	case j != nil && j.progress.State == JoinJoined:
		return nil, ErrAlreadyInSpace
	case j == nil || j.record.Link != r.Link:
	case !j.progress.State.Final():
		return j, nil
	default:
		next.JoinKeys, next.Kept = j.record.JoinKeys, j.record.Kept
	}
	return ResumeJoining(next)
}

func (j *Joining) Record() JoinRecord { return j.record }

func (j *Joining) Link() join.Link { return j.link }

func (j *Joining) Progress() JoinProgress {
	p := j.progress
	if p.State.Final() {
		p.Failure, p.FailedAt = 0, time.Time{}
	}
	return p
}

// Deadline is when to call Passed, unless the server has answered finally by then.
func (j *Joining) Deadline() time.Time { return j.deadline }

// Ask begins a connection to the server, unless the time for it is over.
func (j *Joining) Ask(now time.Time) {
	j.refused, j.deadline = 0, j.link.Until
	if j.record.Kept {
		j.deadline = j.deadline.Add(afterEnd)
	}
	if !now.Before(j.deadline) {
		j.progress.State = JoinEnded
	}
}

// Dialed is how a dial to the server went; refused: it answered as somebody else. One
// that opened may still bring no answer, which the next one tells. A
// request that was kept outlives refusals until the link's end: the server may only be
// starting. After it, the request is still down as kept, so a restart, or the same link
// again, may find an approval.
func (j *Joining) Dialed(failed, refused bool, now time.Time) {
	if failed || j.unanswered {
		j.progress.Failure, j.progress.FailedAt = JoinUnreachable, now
	}
	j.unanswered = true
	if !refused {
		j.refused = 0
		return
	}
	if j.refused++; j.refused >= refusedInARow && (!j.record.Kept || !now.Before(j.link.Until)) {
		j.progress.State = JoinEnded
	}
}

// Answered takes the server's word. One that keeps the request is waited for a little
// past the link's end. A map that doesn't come is still missing after another approval.
func (j *Joining) Answered(o join.Outcome) {
	j.unanswered = false
	if j.progress.Failure == JoinUnreachable {
		j.progress.Failure, j.progress.FailedAt = 0, time.Time{}
	}
	j.record.Kept = o == join.Kept || o == join.Approved
	switch o {
	case join.Kept:
		j.deadline = j.link.Until.Add(waitingAfterEnd)
	case join.Approved:
		j.progress.State = JoinApproved
	case join.Used:
		j.progress.State = JoinUsed
	case join.Declined:
		j.progress.State = JoinDeclined
	default:
		j.progress.State = JoinEnded
	}
}

// MapFailed is a try to fetch the first map; linked: over a link that is up.
func (j *Joining) MapFailed(linked bool, now time.Time) {
	j.progress.Failure, j.progress.FailedAt = JoinUnreachable, now
	if linked {
		j.progress.Failure = JoinNoMap
	}
}

// Wait has the member wait for the admin, who compares code.
func (j *Joining) Wait(code string) { j.progress.State, j.progress.JoinCode = JoinWaiting, code }

// Passed ends the joining at its deadline. That the request was kept is forgotten, so a
// restart says so at once.
func (j *Joining) Passed() { j.record.Kept, j.progress.State = false, JoinEnded }

// Failed is about how long to wait before the server is asked again.
func (j *Joining) Failed() time.Duration {
	j.retry = min(max(2*j.retry, joinRetryMin), joinRetryMax)
	return j.retry
}

// Joined: what makes the machine a node of its space is saved.
func (j *Joining) Joined() { j.progress.State = JoinJoined }
