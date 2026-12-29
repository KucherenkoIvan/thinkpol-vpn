package ipc

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
)

// Version is carried in Init, so a half-replaced binary can't mismatch its
// supervisor. Bump it on any wire change here.
const Version = 14

var ErrFull = errors.New("ipc: send buffer full")

// ErrMalformed is what the other end sent; the next message may be read.
var ErrMalformed = errors.New("ipc: malformed message")

// Kind is a message's first byte on the wire.
type Kind uint8

const (
	KindInit      Kind = 1
	KindReady     Kind = 2
	KindStop      Kind = 3
	KindConfig    Kind = 4
	KindDatagrams Kind = 5 // data socket, both ways: Datagrams
	KindStream    Kind = 6 // the connection's fd and the target's, if any, attached
	KindListeners Kind = 7 // JSON []Listener
	KindCounters  Kind = 8 // periodically: JSON SharedCounters, to a worker; empty, to the gate
	KindBlob      Kind = 9 // one blob seed, a sealed memfd attached
	// Empty from the supervisor, which asks; the worker's answer is JSON, opaque
	// here.
	KindReport Kind = 11
	// A newer map of the space that a peer handed the worker, a sealed memfd
	// attached.
	KindMap Kind = 12
	// JSON Program, a connection to it attached while it runs.
	KindProgram Kind = 13
	// JSON P2P, both ways.
	KindP2P Kind = 14
	// What a worker keeps for its space's next process, opaque here: from the worker at
	// each change, and to a new process before its first config.
	KindKept Kind = 15
	// The sockets between the gate and a worker attached, for datagrams and for the
	// rest: one side's ends to each. To the gate it names the space.
	KindGate Kind = 16
	// To the gate: every space's inbound links, a sealed memfd attached.
	KindLinks Kind = 17
	// To the gate: a public listener, its socket attached.
	KindListen Kind = 18
	// To the worker of the node owner's space: what is wrong with the server, opaque here.
	KindProblems Kind = 19
)

func (k Kind) String() string {
	switch k {
	case KindInit:
		return "init"
	case KindReady:
		return "ready"
	case KindStop:
		return "stop"
	case KindConfig:
		return "config"
	case KindDatagrams:
		return "datagrams"
	case KindStream:
		return "stream"
	case KindListeners:
		return "listeners"
	case KindCounters:
		return "counters"
	case KindBlob:
		return "blob"
	case KindReport:
		return "report"
	case KindMap:
		return "map"
	case KindProgram:
		return "program"
	case KindP2P:
		return "p2p"
	case KindKept:
		return "kept"
	case KindGate:
		return "gate"
	case KindLinks:
		return "links"
	case KindListen:
		return "listen"
	case KindProblems:
		return "problems"
	}
	return fmt.Sprintf("Kind(%d)", uint8(k))
}

const (
	// MaxMessageSize includes the kind byte.
	MaxMessageSize = 64 << 10
	MaxFiles       = 4
	// MaxFileSize bounds a blob seed and a map (netmap.MaxEnvelopeSize).
	MaxFileSize = 16 << 20
	ControlFD   = 3
	// SaysFD is a pipe that a process without rights writes to its parent on: unlike a socket
	// it carries no descriptors.
	SaysFD = ControlFD + 1
)

type Message struct {
	Kind    Kind
	Payload []byte
	// Files are passed with SCM_RIGHTS. A sender keeps its own copies; a
	// receiver owns what it gets and must close it.
	Files []*os.File
}

type Init struct {
	Version int `json:"version"`
	// Space is the space's id, hex.
	Space string `json:"space"`
	// Interface is the namespace's end of the space's veth pair, already
	// up with Addrs and default routes via Gateways.
	Interface string         `json:"interface"`
	Addrs     []netip.Prefix `json:"addrs"`
	Gateways  []netip.Addr   `json:"gateways"`
	// UID and GID are the host ids the worker's user namespace maps its
	// root to; in container mode, the ids it runs as.
	UID uint32 `json:"uid"`
	GID uint32 `json:"gid"`
	// PidsMax, when nonzero, becomes RLIMIT_NPROC, a fallback where the
	// supervisor's cgroup couldn't cap the worker's processes.
	PidsMax int64 `json:"pids_max"`
	// Container: the worker runs in the container's own namespaces, with no
	// uid mapping and no veth (Interface, Addrs and Gateways empty).
	Container bool `json:"container"`
}

func InitMessage(init Init) (Message, error) {
	init.Version = Version
	b, err := json.Marshal(init)
	if err != nil {
		return Message{}, fmt.Errorf("ipc: encode init: %w", err)
	}
	return Message{Kind: KindInit, Payload: b}, nil
}

func DecodeInit(m Message) (Init, error) {
	var init Init
	if m.Kind != KindInit {
		return init, fmt.Errorf("ipc: expected %v, got %v", KindInit, m.Kind)
	}
	if err := json.Unmarshal(m.Payload, &init); err != nil {
		return init, fmt.Errorf("ipc: decode init: %w", err)
	}
	if init.Version != Version {
		return init, fmt.Errorf("ipc: protocol version %d, want %d", init.Version, Version)
	}
	return init, nil
}

// ConfigMessage is for a small config; a large one travels as a sealed memfd
// in Files, never a disk file.
func ConfigMessage(config []byte) Message {
	return Message{Kind: KindConfig, Payload: config}
}

// ReadFile returns the one file attached, from its start (a sender's file is at
// its end), and closes it. What it holds is only as good as the sender: a worker
// can send any file, and any bytes.
func (m Message) ReadFile() ([]byte, error) {
	defer m.CloseFiles()
	if len(m.Files) != 1 {
		return nil, fmt.Errorf("ipc: %d files attached, want one", len(m.Files))
	}
	fi, err := m.Files[0].Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > MaxFileSize {
		return nil, fmt.Errorf("ipc: a file of %d bytes, mode %v", fi.Size(), fi.Mode())
	}
	return io.ReadAll(io.NewSectionReader(m.Files[0], 0, fi.Size()))
}

func (m Message) CloseFiles() {
	for _, f := range m.Files {
		_ = f.Close()
	}
}

type Listener struct {
	// ID tags what the listener forwards; the supervisor never reuses one.
	ID        uint32 `json:"id"`
	Transport string `json:"transport"`
	Stream    bool   `json:"stream,omitempty"`
	Address   string `json:"address"`
	// Settings are a stream listener's.
	Settings []byte `json:"settings,omitempty"`
}

func ListenersMessage(ls []Listener) (Message, error) {
	if ls == nil {
		ls = []Listener{}
	}
	b, err := json.Marshal(ls)
	if err != nil {
		return Message{}, fmt.Errorf("ipc: encode listeners: %w", err)
	}
	return Message{Kind: KindListeners, Payload: b}, nil
}

func DecodeListeners(m Message) ([]Listener, error) {
	var ls []Listener
	if m.Kind != KindListeners {
		return nil, fmt.Errorf("ipc: expected %v, got %v", KindListeners, m.Kind)
	}
	if err := json.Unmarshal(m.Payload, &ls); err != nil {
		return nil, fmt.Errorf("ipc: decode listeners: %w", err)
	}
	return ls, nil
}

// Program is a transport's program: it runs, or it doesn't, and Why.
type Program struct {
	Transport string `json:"transport"`
	Why       string `json:"why"`
}

// ProgramMessage takes a nil conn for a program that doesn't run.
func ProgramMessage(p Program, conn *os.File) (Message, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return Message{}, fmt.Errorf("ipc: encode program: %w", err)
	}
	m := Message{Kind: KindProgram, Payload: b}
	if conn != nil {
		m.Files = []*os.File{conn}
	}
	return m, nil
}

// DecodeProgram's file, nil for a program that doesn't run, is the caller's to close.
func DecodeProgram(m Message) (Program, *os.File, error) {
	var p Program
	if m.Kind != KindProgram || len(m.Files) > 1 {
		m.CloseFiles()
		return p, nil, fmt.Errorf("ipc: expected %v, got %v with %d files", KindProgram, m.Kind, len(m.Files))
	}
	if err := json.Unmarshal(m.Payload, &p); err != nil {
		m.CloseFiles()
		return p, nil, fmt.Errorf("ipc: decode program: %w", err)
	}
	if len(m.Files) == 0 {
		return p, nil, nil
	}
	return p, m.Files[0], nil
}

// P2P is a worker's request to send from its UDP port From to addresses learned from
// a peer, or, with no To, to give back what it got as ID. The supervisor answers each
// request with its ID, and Why it refused.
type P2P struct {
	ID   uint64           `json:"id"`
	From uint16           `json:"from,omitempty"`
	To   []netip.AddrPort `json:"to,omitempty"`
	Why  string           `json:"why,omitempty"`
}

func P2PMessage(d P2P) (Message, error) {
	b, err := json.Marshal(d)
	if err != nil {
		return Message{}, fmt.Errorf("ipc: encode p2p: %w", err)
	}
	return Message{Kind: KindP2P, Payload: b}, nil
}

func DecodeP2P(m Message) (P2P, error) {
	var d P2P
	if m.Kind != KindP2P {
		return d, fmt.Errorf("ipc: expected %v, got %v", KindP2P, m.Kind)
	}
	if err := json.Unmarshal(m.Payload, &d); err != nil {
		return d, fmt.Errorf("ipc: decode p2p: %w", err)
	}
	return d, nil
}

// DatagramHeaderSize is the size of what goes before each datagram of a Datagrams:
//
//	listener id [4, big endian] | family [1: 4 or 6] | address [16] | port [2, big endian] | length [2, big endian]
//
// An IPv4 address sits in the first four address bytes, the rest zero.
const DatagramHeaderSize = 25

const MaxDatagramSize = MaxMessageSize - 1 - DatagramHeaderSize

// Remote is where a forwarded datagram came from, or where a reply goes.
type DatagramHeader struct {
	Listener uint32
	Remote   netip.AddrPort
}

// Datagrams is one message of datagrams that go together.
type Datagrams struct{ b []byte }

// Add reports false, and adds nothing, if the message has no room for d.
func (m *Datagrams) Add(h DatagramHeader, d []byte) bool {
	if len(m.b) == 0 {
		m.b = append(m.b, byte(KindDatagrams))
	}
	if len(m.b)+DatagramHeaderSize+len(d) > MaxMessageSize {
		return false
	}
	m.b = binary.BigEndian.AppendUint32(m.b, h.Listener)
	var addr [16]byte
	family := byte(6)
	if a := h.Remote.Addr(); a.Is4() {
		family = 4
		a4 := a.As4()
		copy(addr[:], a4[:])
	} else {
		addr = a.As16()
	}
	m.b = append(append(m.b, family), addr[:]...)
	m.b = binary.BigEndian.AppendUint16(m.b, h.Remote.Port())
	m.b = binary.BigEndian.AppendUint16(m.b, uint16(len(d)))
	m.b = append(m.b, d...)
	return true
}

// Payload is what the receiver gets as Message.Payload.
func (m *Datagrams) Payload() []byte { return m.b[min(1, len(m.b)):] }

func (m *Datagrams) Reset() { m.b = m.b[:0] }

// EachRun calls f with each run of datagrams of one header, in order. On an error
// what came before the malformed datagram may have been passed on.
func EachRun(payload []byte, f func(DatagramHeader, [][]byte)) error {
	var run [][]byte
	var of DatagramHeader
	for len(payload) > 0 {
		h, d, rest, err := parseDatagram(payload)
		if err != nil {
			return err
		}
		if h != of && len(run) > 0 {
			f(of, run)
			run = run[:0]
		}
		of, run, payload = h, append(run, d), rest
	}
	if len(run) > 0 {
		f(of, run)
	}
	return nil
}

func parseDatagram(b []byte) (h DatagramHeader, d, rest []byte, err error) {
	if len(b) < DatagramHeaderSize {
		return h, nil, nil, fmt.Errorf("ipc: %d bytes of a datagram's header", len(b))
	}
	var addr netip.Addr
	switch b[4] {
	case 4:
		addr = netip.AddrFrom4([4]byte(b[5:9]))
	case 6:
		addr = netip.AddrFrom16([16]byte(b[5:21]))
	default:
		return h, nil, nil, fmt.Errorf("ipc: datagram address family %d", b[4])
	}
	h = DatagramHeader{Listener: binary.BigEndian.Uint32(b), Remote: netip.AddrPortFrom(addr, binary.BigEndian.Uint16(b[21:]))}
	n := int(binary.BigEndian.Uint16(b[23:]))
	b = b[DatagramHeaderSize:]
	if n > len(b) {
		return h, nil, nil, fmt.Errorf("ipc: a datagram of %d bytes in %d", n, len(b))
	}
	return h, b[:n], b[n:], nil
}

// Stream is a connection handed to a worker: Consumed is what the gate's router read
// from it, TargetRead what the router read from the target connection, if it opened
// one, and didn't pass on, Learned transport.StreamHandoff's. On the wire:
//
//	listener id [4] | len(Consumed) [4] | len(TargetRead) [4] | Consumed | TargetRead | Learned
//
// with the connection's descriptor attached, then the target's, if any.
type Stream struct {
	Listener   uint32
	Consumed   []byte
	TargetRead []byte
	Learned    []byte
}

const streamHeaderSize = 12

// The sender keeps and closes its own copies of conn and target.
func StreamMessage(s Stream, conn, target *os.File) Message {
	p := make([]byte, 0, streamHeaderSize+len(s.Consumed)+len(s.TargetRead)+len(s.Learned))
	for _, n := range []uint32{s.Listener, uint32(len(s.Consumed)), uint32(len(s.TargetRead))} {
		p = binary.BigEndian.AppendUint32(p, n)
	}
	p = append(append(append(p, s.Consumed...), s.TargetRead...), s.Learned...)
	files := []*os.File{conn}
	if target != nil {
		files = append(files, target)
	}
	return Message{Kind: KindStream, Payload: p, Files: files}
}

// target is nil if there is none. The caller owns the files; on error they are
// closed.
func DecodeStream(m Message) (s Stream, conn, target *os.File, err error) {
	malformed := m.Kind != KindStream || len(m.Payload) < streamHeaderSize || len(m.Files) < 1 || len(m.Files) > 2
	if !malformed {
		s.Listener = binary.BigEndian.Uint32(m.Payload)
		consumed, read := uint64(binary.BigEndian.Uint32(m.Payload[4:])), uint64(binary.BigEndian.Uint32(m.Payload[8:]))
		rest := m.Payload[streamHeaderSize:]
		if malformed = consumed+read > uint64(len(rest)); !malformed {
			s.Consumed, s.TargetRead, s.Learned = rest[:consumed], rest[consumed:consumed+read], rest[consumed+read:]
		}
	}
	if malformed {
		m.CloseFiles()
		return Stream{}, nil, nil, fmt.Errorf("%w: %v", ErrMalformed, m.Kind)
	}
	if len(m.Files) == 2 {
		target = m.Files[1]
	}
	return s, m.Files[0], target, nil
}

// SharedCounters are what the shared listeners did for one space, for the
// worker to seal into its telemetry: only the space's own figures, never the
// node's listeners, addresses or other spaces.
type SharedCounters struct {
	Forwarded      uint64 `json:"forwarded"`
	ForwardedBytes uint64 `json:"forwarded_bytes"`
	Streams        uint64 `json:"streams"`
	// Stale and Replayed count authenticated datagrams dropped as too old
	// (clock window, sealed before the router started, replaced sender) or
	// seen before.
	Stale    uint64 `json:"stale"`
	Replayed uint64 `json:"replayed"`
	// WorkerFull: the worker's socket had no room.
	NoWorker   uint64 `json:"no_worker"`
	WorkerFull uint64 `json:"worker_full"`
	// StreamsRefused: no worker, a full socket, or no descriptor.
	StreamsRefused uint64 `json:"streams_refused"`
	// NotAllowed: no live datagram of the space's links came from that
	// remote end lately. ReplyErrors failed on the socket.
	Replies           uint64 `json:"replies"`
	ReplyBytes        uint64 `json:"reply_bytes"`
	RepliesNotAllowed uint64 `json:"replies_not_allowed"`
	RepliesNoListener uint64 `json:"replies_no_listener"`
	ReplyErrors       uint64 `json:"reply_errors"`
	// ReplyPeersEvicted counts remote ends a link displaced from its own
	// reply set (a link keeps its latest few).
	ReplyPeersEvicted uint64 `json:"reply_peers_evicted"`
}

func CountersMessage(c SharedCounters) (Message, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return Message{}, fmt.Errorf("ipc: encode counters: %w", err)
	}
	return Message{Kind: KindCounters, Payload: b}, nil
}

func DecodeCounters(m Message) (SharedCounters, error) {
	var c SharedCounters
	if m.Kind != KindCounters {
		return c, fmt.Errorf("ipc: expected %v, got %v", KindCounters, m.Kind)
	}
	if err := json.Unmarshal(m.Payload, &c); err != nil {
		return c, fmt.Errorf("ipc: decode counters: %w", err)
	}
	return c, nil
}
