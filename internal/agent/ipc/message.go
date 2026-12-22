package ipc

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
)

// Version is carried in Init, so a half-replaced binary can't mismatch its
// supervisor. Bump it on any wire change here.
const Version = 8

var ErrFull = errors.New("ipc: send buffer full")

// Kind is a message's first byte on the wire.
type Kind uint8

const (
	KindInit      Kind = 1
	KindReady     Kind = 2
	KindStop      Kind = 3
	KindConfig    Kind = 4
	KindDatagram  Kind = 5 // data socket, both ways: DatagramHeader + datagram
	KindStream    Kind = 6 // the connection's fd and the target's, if any, attached
	KindListeners Kind = 7 // JSON []Listener
	KindCounters  Kind = 8 // JSON SharedCounters, periodically
	KindBlob      Kind = 9 // one blob seed, a sealed memfd attached
	// The worker's answer to each Listeners: JSON []uint32, the ids it has now.
	KindListenersKnown Kind = 10
	// Empty from the supervisor, which asks; the worker's answer is JSON, opaque
	// here, or empty when it has none that fits.
	KindReport Kind = 11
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
	case KindDatagram:
		return "datagram"
	case KindStream:
		return "stream"
	case KindListeners:
		return "listeners"
	case KindCounters:
		return "counters"
	case KindBlob:
		return "blob"
	case KindListenersKnown:
		return "listeners known"
	case KindReport:
		return "report"
	}
	return fmt.Sprintf("Kind(%d)", uint8(k))
}

const (
	// MaxMessageSize includes the kind byte.
	MaxMessageSize = 64 << 10
	MaxFiles       = 4
	MaxBlobSize    = 16 << 20
	ControlFD      = 3
	DataFD         = 4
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
	// Handoff is transport.StreamListener.HandoffSettings, opaque here.
	Handoff []byte `json:"handoff,omitempty"`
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

func ListenersKnownMessage(ids []uint32) (Message, error) {
	if ids == nil {
		ids = []uint32{}
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return Message{}, fmt.Errorf("ipc: encode listeners known: %w", err)
	}
	return Message{Kind: KindListenersKnown, Payload: b}, nil
}

func DecodeListenersKnown(m Message) ([]uint32, error) {
	var ids []uint32
	if m.Kind != KindListenersKnown {
		return nil, fmt.Errorf("ipc: expected %v, got %v", KindListenersKnown, m.Kind)
	}
	if err := json.Unmarshal(m.Payload, &ids); err != nil {
		return nil, fmt.Errorf("ipc: decode listeners known: %w", err)
	}
	return ids, nil
}

// DatagramHeaderSize is the size of a DatagramHeader on the wire:
//
//	listener id [4, big endian] | family [1: 4 or 6] | address [16] | port [2, big endian]
//
// An IPv4 address sits in the first four address bytes, the rest zero.
const DatagramHeaderSize = 23

const MaxDatagramSize = MaxMessageSize - 1 - DatagramHeaderSize

// Remote is where a forwarded datagram came from, or where a reply goes.
type DatagramHeader struct {
	Listener uint32
	Remote   netip.AddrPort
}

func (h DatagramHeader) Put(b []byte) {
	_ = b[DatagramHeaderSize-1]
	binary.BigEndian.PutUint32(b, h.Listener)
	clear(b[4 : 4+1+16])
	if a := h.Remote.Addr(); a.Is4() {
		b[4] = 4
		a4 := a.As4()
		copy(b[5:], a4[:])
	} else {
		b[4] = 6
		a16 := a.As16()
		copy(b[5:], a16[:])
	}
	binary.BigEndian.PutUint16(b[21:], h.Remote.Port())
}

func ParseDatagram(payload []byte) (DatagramHeader, []byte, error) {
	if len(payload) < DatagramHeaderSize {
		return DatagramHeader{}, nil, fmt.Errorf("ipc: datagram message of %d bytes", len(payload))
	}
	h := DatagramHeader{Listener: binary.BigEndian.Uint32(payload)}
	var addr netip.Addr
	switch payload[4] {
	case 4:
		addr = netip.AddrFrom4([4]byte(payload[5:9]))
	case 6:
		addr = netip.AddrFrom16([16]byte(payload[5:21]))
	default:
		return DatagramHeader{}, nil, fmt.Errorf("ipc: datagram address family %d", payload[4])
	}
	h.Remote = netip.AddrPortFrom(addr, binary.BigEndian.Uint16(payload[21:]))
	return h, payload[DatagramHeaderSize:], nil
}

// Stream is a connection handed to a worker: Consumed is what the
// supervisor's router read from it, TargetRead what the router read from the
// target connection, if it opened one, and didn't pass on. On the wire:
//
//	listener id [4] | len(Consumed) [4] | Consumed | TargetRead
//
// with the connection's descriptor attached, then the target's, if any.
type Stream struct {
	Listener   uint32
	Consumed   []byte
	TargetRead []byte
}

// The sender keeps and closes its own copies of conn and target.
func StreamMessage(s Stream, conn, target *os.File) Message {
	p := make([]byte, 8, 8+len(s.Consumed)+len(s.TargetRead))
	binary.BigEndian.PutUint32(p, s.Listener)
	binary.BigEndian.PutUint32(p[4:], uint32(len(s.Consumed)))
	p = append(append(p, s.Consumed...), s.TargetRead...)
	files := []*os.File{conn}
	if target != nil {
		files = append(files, target)
	}
	return Message{Kind: KindStream, Payload: p, Files: files}
}

// target is nil if there is none. The caller owns the files; on error they are
// closed.
func DecodeStream(m Message) (s Stream, conn, target *os.File, err error) {
	if m.Kind != KindStream || len(m.Payload) < 8 || len(m.Files) < 1 || len(m.Files) > 2 {
		m.CloseFiles()
		return Stream{}, nil, nil, fmt.Errorf("ipc: malformed %v message", m.Kind)
	}
	n := binary.BigEndian.Uint32(m.Payload[4:])
	if uint64(n) > uint64(len(m.Payload)-8) || len(m.Files) == 1 && uint64(n) != uint64(len(m.Payload)-8) {
		m.CloseFiles()
		return Stream{}, nil, nil, fmt.Errorf("ipc: malformed %v message", m.Kind)
	}
	s = Stream{Listener: binary.BigEndian.Uint32(m.Payload), Consumed: m.Payload[8 : 8+n], TargetRead: m.Payload[8+n:]}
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
	// WorkerFull: the worker's socket had no room. OverShare: past the
	// space's fair share.
	NoWorker   uint64 `json:"no_worker"`
	WorkerFull uint64 `json:"worker_full"`
	OverShare  uint64 `json:"over_share"`
	// StreamsRefused: no worker, a full socket, or no descriptor.
	StreamsRefused uint64 `json:"streams_refused"`
	// NotAllowed: no live datagram of the space's links came from that
	// remote end lately. ReplyErrors failed on the socket.
	Replies           uint64 `json:"replies"`
	ReplyBytes        uint64 `json:"reply_bytes"`
	RepliesNotAllowed uint64 `json:"replies_not_allowed"`
	RepliesNoListener uint64 `json:"replies_no_listener"`
	RepliesOverShare  uint64 `json:"replies_over_share"`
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
