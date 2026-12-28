package wg

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Overhead is what WireGuard adds to each packet it carries.
const Overhead = device.MessageTransportSize

// RekeyTimeout is how long WireGuard waits for a handshake's answer before it
// retries, plus up to a third of a second of jitter.
const RekeyTimeout = device.RekeyTimeout

var ErrClosed = errors.New("wg: device closed")

type Peer struct {
	Key netmap.WireGuardKey
	// Node is the path layer's name for the peer, and so WireGuard's endpoint.
	Node path.NodeID
	// AllowedIPs of a device's peers may not overlap.
	AllowedIPs []netip.Prefix
}

type PeerStatus struct {
	Key           netmap.WireGuardKey
	Node          path.NodeID
	LastHandshake time.Time // zero before the first
	// HandshakePendingSince is when WireGuard sent the first handshake
	// initiation still unanswered. Only a completed handshake (either side's
	// initiation) clears it: it stays after traffic stops and WireGuard gives
	// up retrying. A peer nothing was sent to has none pending, however old
	// its last handshake.
	HandshakePendingSince time.Time
	RxBytes               uint64
	TxBytes               uint64
}

// Device is one WireGuard device (wireguard-go). Its only network is its
// path.Bind: it never has a listen port or a firewall mark.
type Device struct {
	name string
	dev  *device.Device
	bind *path.Bind

	hs *handshakes

	mu     sync.Mutex
	key    netmap.WireGuardPrivateKey
	peers  map[netmap.WireGuardKey]Peer // as configured
	synced bool                         // peers is what WireGuard has
	up     bool
	closed bool
}

// New's device comes up with its first Configure. It owns t and b. A nil log
// discards WireGuard's messages.
//
// WireGuard logs every failed send as an error, and a peer without a path
// fails every packet and every handshake retry, so path.ErrNoPath goes to the
// debug level.
func New(name string, t tun.Device, b *path.Bind, log *slog.Logger) *Device {
	logger := &device.Logger{Verbosef: device.DiscardLogf, Errorf: device.DiscardLogf}
	if log != nil {
		log = log.With("wireguard", name)
		logger.Errorf = func(format string, args ...any) {
			level := slog.LevelError
			if noPath(args) {
				level = slog.LevelDebug
			}
			log.Log(context.Background(), level, fmt.Sprintf(format, args...))
		}
	}
	// HandshakePendingSince comes from the verbose messages, log or not.
	hs := newHandshakes(log)
	logger.Verbosef = hs.verbosef
	d := &Device{
		name:   name,
		hs:     hs,
		dev:    device.NewDevice(t, b, logger),
		bind:   b,
		peers:  make(map[netmap.WireGuardKey]Peer),
		synced: true,
	}
	b.OnSessionEnd(d.endSession)
	return d
}

// endSession has the next packet to a peer wait for a new handshake; renew: which starts
// now. It runs on the path layer's goroutine, which holds no lock then. Configure may hold
// mu over a Send, but no Send waits for that goroutine or for mu.
func (d *Device) endSession(peer path.NodeID, renew bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, p := range d.peers {
		if wp := d.dev.LookupPeer(device.NoisePublicKey(k)); wp != nil && p.Node == peer {
			wp.ExpireCurrentKeypairs()
			if renew {
				_ = wp.SendHandshakeInitiation(false) // WireGuard tries again itself
			}
		}
	}
}

// handshakes follows each peer's handshakes through WireGuard's verbose
// messages. WireGuard's own "did not complete" can't say how long an initiation
// is unanswered: every packet sent without a session re-initiates (at most once
// per RekeyTimeout) and pushes back the retry timer that logs it. A peer's first
// timeout and the handshake that ends the outage are logged at info, so a log at
// that level explains a drop; the rest is debug.
type handshakes struct {
	log  *slog.Logger // nil: nothing is logged
	now  func() time.Time
	mu   sync.Mutex
	late map[string]bool // peers whose handshake timed out, until one is done
	// By peer, oldest first: the first and the last keptInitiations-1.
	unanswered map[string][]time.Time
}

// keptInitiations bounds a list that grows while WireGuard retries a dead peer.
// Initiations are at least RekeyTimeout apart, so those kept after the first
// span at least 70 s.
const keptInitiations = 16

func newHandshakes(log *slog.Logger) *handshakes {
	return &handshakes{log: log, now: time.Now, late: make(map[string]bool), unanswered: make(map[string][]time.Time)}
}

func (h *handshakes) pendingSince(k netmap.WireGuardKey) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	if sent := h.unanswered[peerName(k)]; len(sent) > 0 {
		return sent[0]
	}
	return time.Time{}
}

func (h *handshakes) firstSince(k netmap.WireGuardKey, t time.Time) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, at := range h.unanswered[peerName(k)] {
		if !at.Before(t) {
			return at
		}
	}
	return time.Time{}
}

func (h *handshakes) forget(keys []netmap.WireGuardKey) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, k := range keys {
		delete(h.late, peerName(k))
		delete(h.unanswered, peerName(k))
	}
}

func (h *handshakes) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	clear(h.late)
	clear(h.unanswered)
}

// peerName must match device.Peer's String: WireGuard's messages name a peer so.
func peerName(k netmap.WireGuardKey) string {
	b := base64.StdEncoding.EncodeToString(k[:])
	return "peer(" + b[0:4] + "…" + b[39:43] + ")"
}

func (h *handshakes) verbosef(format string, args ...any) {
	peer := ""
	if len(args) > 0 {
		peer = fmt.Sprint(args[0])
	}
	level := slog.LevelDebug
	h.mu.Lock()
	switch {
	case strings.Contains(format, "Sending handshake initiation"):
		sent := h.unanswered[peer]
		if len(sent) == keptInitiations {
			sent = append(sent[:1], sent[2:]...)
		}
		h.unanswered[peer] = append(sent, h.now())
	case strings.Contains(format, "Handshake did not complete") || strings.Contains(format, "stopped hearing back"):
		if !h.late[peer] {
			h.late[peer] = true
			level = slog.LevelInfo
		}
	case strings.Contains(format, "Received handshake response") || strings.Contains(format, "Sending handshake response"):
		delete(h.unanswered, peer)
		if h.late[peer] {
			delete(h.late, peer)
			level = slog.LevelInfo
		}
	}
	h.mu.Unlock()
	if h.log != nil && h.log.Enabled(context.Background(), level) {
		h.log.Log(context.Background(), level, fmt.Sprintf(format, args...))
	}
}

func noPath(args []any) bool {
	for _, a := range args {
		if err, ok := a.(error); ok && errors.Is(err, path.ErrNoPath) {
			return true
		}
	}
	return false
}

func (d *Device) Name() string { return d.name }

func (d *Device) Bind() *path.Bind { return d.bind }

// Configure makes peers the device's whole peer set and brings the device up.
// Only what changed is touched: a peer that stays keeps its session and the
// endpoint WireGuard last adopted for it, which tells the Bind the path its
// peer chose. Invalid input changes nothing.
func (d *Device) Configure(key netmap.WireGuardPrivateKey, peers []Peer) error {
	next, err := check(key, peers)
	if err != nil {
		return fmt.Errorf("wg: device %s: %w", d.name, err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrClosed
	}

	var b strings.Builder
	if key != d.key || !d.synced {
		fmt.Fprintf(&b, "private_key=%s\n", hex.EncodeToString(key[:]))
	}
	// Forget a removed peer's handshakes before WireGuard removes it, so one
	// re-added with the same key (its Node changed) doesn't inherit them.
	replaced := !d.synced
	if replaced {
		b.WriteString("replace_peers=true\n")
		clear(d.peers)
		d.hs.reset()
	}
	var removed []netmap.WireGuardKey
	for k := range d.peers {
		if p, ok := next[k]; !ok || p.Node != d.peers[k].Node {
			fmt.Fprintf(&b, "public_key=%s\nremove=true\n", k)
			removed = append(removed, k)
		}
	}
	d.hs.forget(removed)
	for _, k := range sortedKeys(next) {
		p := next[k]
		old, had := d.peers[k]
		switch {
		case had && old.Node == p.Node && slices.Equal(old.AllowedIPs, p.AllowedIPs):
			continue
		case had && old.Node == p.Node:
			fmt.Fprintf(&b, "public_key=%s\nupdate_only=true\n", k)
		default:
			fmt.Fprintf(&b, "public_key=%s\nendpoint=%s\n", k, hex.EncodeToString(p.Node[:]))
		}
		b.WriteString("replace_allowed_ips=true\n")
		for _, ip := range p.AllowedIPs {
			fmt.Fprintf(&b, "allowed_ip=%s\n", ip)
		}
	}
	if b.Len() > 0 {
		if err := d.dev.IpcSet(b.String()); err != nil {
			// Part of it may have applied: start over next time.
			d.synced = false
			return fmt.Errorf("wg: device %s: %w", d.name, err)
		}
	}
	// Again, now that WireGuard has removed them: the old peer may have logged
	// an initiation in between.
	if replaced {
		d.hs.reset()
	}
	d.hs.forget(removed)
	d.key, d.peers, d.synced = key, next, true
	if !d.up {
		if err := d.dev.Up(); err != nil {
			return fmt.Errorf("wg: device %s: up: %w", d.name, err)
		}
		d.up = true
	}
	return nil
}

func check(key netmap.WireGuardPrivateKey, peers []Peer) (map[netmap.WireGuardKey]Peer, error) {
	if key == (netmap.WireGuardPrivateKey{}) {
		return nil, errors.New("zero private key")
	}
	own := key.Public()
	next := make(map[netmap.WireGuardKey]Peer, len(peers))
	nodes := make(map[path.NodeID]bool, len(peers))
	var all []netip.Prefix
	for _, p := range peers {
		switch {
		case p.Key.IsZero():
			return nil, fmt.Errorf("peer %s: zero key", p.Node)
		case p.Key == own:
			return nil, fmt.Errorf("peer %s: the device's own key", p.Node)
		case p.Node == path.NodeID{}:
			return nil, fmt.Errorf("peer %s: zero node id", p.Key)
		case next[p.Key].Key == p.Key:
			return nil, fmt.Errorf("peer %s: key listed twice", p.Key)
		case nodes[p.Node]:
			return nil, fmt.Errorf("peer %s: node listed twice", p.Node)
		}
		ips := make([]netip.Prefix, 0, len(p.AllowedIPs))
		for _, ip := range p.AllowedIPs {
			if !ip.IsValid() || ip.Addr().Zone() != "" || ip.Addr().Is4In6() {
				return nil, fmt.Errorf("peer %s: allowed IP %s", p.Node, ip)
			}
			ip = ip.Masked()
			for _, other := range all {
				if other.Overlaps(ip) {
					return nil, fmt.Errorf("peer %s: allowed IP %s overlaps %s", p.Node, ip, other)
				}
			}
			all = append(all, ip)
			ips = append(ips, ip)
		}
		slices.SortFunc(ips, comparePrefixes)
		p.AllowedIPs = ips
		next[p.Key] = p
		nodes[p.Node] = true
	}
	return next, nil
}

func sortedKeys(m map[netmap.WireGuardKey]Peer) []netmap.WireGuardKey {
	keys := make([]netmap.WireGuardKey, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b netmap.WireGuardKey) int { return strings.Compare(string(a[:]), string(b[:])) })
	return keys
}

// FirstInitiationSince is when the first initiation sent to the peer at or after
// t and still unanswered went out, zero if none. With t the moment something
// changed, such as the peer's link coming up, it grades the peer from the first
// initiation that change let through. For a t among the initiations dropped
// (keptInitiations) it is later than the true one, but by then both are over
// 70 s old.
func (d *Device) FirstInitiationSince(k netmap.WireGuardKey, t time.Time) time.Time {
	return d.hs.firstSince(k, t)
}

func (d *Device) Peers() ([]PeerStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, ErrClosed
	}
	s, err := d.dev.IpcGet()
	if err != nil {
		return nil, fmt.Errorf("wg: device %s: %w", d.name, err)
	}
	var out []PeerStatus
	var sec, nsec int64
	flush := func() {
		if len(out) > 0 && (sec != 0 || nsec != 0) {
			out[len(out)-1].LastHandshake = time.Unix(sec, nsec)
		}
		sec, nsec = 0, 0
	}
	sc := bufio.NewScanner(strings.NewReader(s))
	err = nil
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		switch k {
		case "public_key":
			flush()
			key, err := netmap.ParseWireGuardKey(v)
			if err != nil {
				return nil, fmt.Errorf("wg: device %s: %w", d.name, err)
			}
			out = append(out, PeerStatus{Key: key, Node: d.peers[key].Node})
		case "last_handshake_time_sec":
			sec, err = strconv.ParseInt(v, 10, 64)
		case "last_handshake_time_nsec":
			nsec, err = strconv.ParseInt(v, 10, 64)
		case "rx_bytes":
			if len(out) > 0 {
				out[len(out)-1].RxBytes, err = strconv.ParseUint(v, 10, 64)
			}
		case "tx_bytes":
			if len(out) > 0 {
				out[len(out)-1].TxBytes, err = strconv.ParseUint(v, 10, 64)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("wg: device %s: status %s: %w", d.name, k, err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("wg: device %s: status: %w", d.name, err)
	}
	flush()
	for i := range out {
		out[i].HandshakePendingSince = d.hs.pendingSince(out[i].Key)
	}
	slices.SortFunc(out, func(a, b PeerStatus) int { return strings.Compare(string(a.Key[:]), string(b.Key[:])) })
	return out, nil
}

func (d *Device) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	d.mu.Unlock()
	d.dev.Close()
	d.bind.Release()
	return nil
}

func comparePrefixes(a, b netip.Prefix) int {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c
	}
	return a.Bits() - b.Bits()
}
