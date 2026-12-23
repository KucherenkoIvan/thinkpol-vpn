//go:build linux && !android

package netcfg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

// Policy rules go through raw RTM_*RULE messages: vishvananda/netlink's rule
// dump drops a rule's action, and its delete sends none (which matches any).

// fibRuleHdrLen is the size of struct fib_rule_hdr: family, dst_len, src_len,
// tos, table, two reserved bytes, action, flags.
const fibRuleHdrLen = 12

type rawRule struct {
	protocol netlink.RouteProtocol
	// action is the header's (FR_ACT_*); rule.Action is its display name.
	action uint8
	rule   HostRule
	// msg is the rule's message, to delete the rule or add it back with every
	// field the kernel holds.
	msg []byte
}

// ruleSocketTimeout bounds each receive on a rule socket.
const ruleSocketTimeout = 5 * time.Second

// newRuleSocket's socket stays in the namespace it was opened in, whatever
// thread uses it; netns.None() is the calling thread's.
func newRuleSocket(ns netns.NsHandle) (*nl.SocketHandle, error) {
	s, err := nl.GetNetlinkSocketAt(ns, netns.None(), unix.NETLINK_ROUTE)
	if err != nil {
		return nil, err
	}
	tv := unix.NsecToTimeval(ruleSocketTimeout.Nanoseconds())
	if err := s.SetReceiveTimeout(&tv); err != nil {
		s.Close()
		return nil, err
	}
	if err := s.SetSendTimeout(&tv); err != nil {
		s.Close()
		return nil, err
	}
	return &nl.SocketHandle{Socket: s}, nil
}

func dumpAllRules(s *nl.SocketHandle) ([]rawRule, error) {
	return dumpFamilies(s, dumpRules)
}

func dumpFamilies(s *nl.SocketHandle, dump func(*nl.SocketHandle, int) ([]rawRule, error)) ([]rawRule, error) {
	var out []rawRule
	for _, fam := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		rules, err := dump(s, fam)
		if err != nil {
			return nil, err
		}
		out = append(out, rules...)
	}
	return out, nil
}

// dumpRules doesn't trust one dump. The kernel resumes a dump that spans
// several reads at an index into the rule list and never sets NLM_F_DUMP_INTR
// for rules, so a rule inserted or deleted meanwhile silently repeats or skips
// another. A repeat could delete our only copy; a miss would add it again and
// fail with ErrConflict. Two dumps that agree mean no such change raced them,
// unless two changes produced the same error twice (RR55).
func dumpRules(s *nl.SocketHandle, fam int) ([]rawRule, error) {
	rules, err := dumpUntilAgreed(func() ([]rawRule, error) { return dumpRulesOnce(s, fam) }, time.Sleep)
	if err != nil {
		return nil, fmt.Errorf("%w (family %d)", err, fam)
	}
	return rules, nil
}

// dumpUntilAgreed ignores order and the flags the kernel only reports: neither
// changes what callers decide. It sleeps a growing while (1, 2, 4, 8 ms)
// before each dump but the first, so that a burst of someone else's changes
// can end.
func dumpUntilAgreed(dump func() ([]rawRule, error), sleep func(time.Duration)) ([]rawRule, error) {
	var prev []string // the last whole dump's messages, sorted
	havePrev := false
	for i := range dumpRetries {
		if i > 0 {
			sleep(time.Millisecond << (i - 1))
		}
		rules, err := dump()
		if errors.Is(err, errDumpInterrupted) {
			havePrev = false
			continue
		}
		if err != nil {
			return nil, err
		}
		msgs := make([]string, len(rules))
		for i, r := range rules {
			msgs[i] = string(withoutReportedFlags(r.msg))
		}
		slices.Sort(msgs)
		if havePrev && slices.Equal(prev, msgs) {
			return rules, nil
		}
		prev, havePrev = msgs, true
	}
	return nil, fmt.Errorf("%w: %d dumps", errDumpsDisagree, dumpRetries)
}

var (
	errDumpInterrupted = errors.New("netcfg: list rules: the dump was interrupted (the rules changed while they were read)")
	errDumpsDisagree   = errors.New("netcfg: list rules: no two dumps in a row agreed (the rules kept changing while they were read)")
)

// dumpRulesOnce skips a reply left on the socket by an earlier request that
// timed out: answers are matched by sequence number.
func dumpRulesOnce(s *nl.SocketHandle, fam int) ([]rawRule, error) {
	req := nl.NewNetlinkRequest(unix.RTM_GETRULE, unix.NLM_F_DUMP)
	req.Sockets = map[int]*nl.SocketHandle{unix.NETLINK_ROUTE: s}
	hdr := make([]byte, fibRuleHdrLen)
	hdr[0] = byte(fam)
	req.AddRawData(hdr)
	var out []rawRule
	var perr error
	err := req.ExecuteIter(unix.NETLINK_ROUTE, unix.RTM_NEWRULE, func(m []byte) bool {
		r, err := parseRawRule(m)
		if err != nil {
			perr = err
			return false
		}
		out = append(out, r)
		return true
	})
	if err := dumpErr(err); err != nil {
		return nil, err
	}
	if perr != nil {
		return nil, perr
	}
	return out, nil
}

// dumpErr: EAFNOSUPPORT is a kernel without the family's policy rules (booted
// with ipv6.disable=1, or built without IPV6_MULTIPLE_TABLES), so it has none.
// The errno comes in NLMSG_DONE (older kernels: NLMSG_ERROR); netlink reads both.
func dumpErr(err error) error {
	switch {
	case err == nil, errors.Is(err, unix.EAFNOSUPPORT):
		return nil
	case errors.Is(err, nl.ErrDumpInterrupted):
		return errDumpInterrupted
	}
	return fmt.Errorf("netcfg: list rules: %w", err)
}

// sendRule waits for the kernel's answer. A delete removes the first rule in
// the kernel's list that matches every field msg sets. A selector msg doesn't
// carry matches any value, and the invert flag isn't compared, so an earlier
// rule with the same fields and more can go instead (RR54).
func sendRule(s *nl.SocketHandle, typ, flags int, msg []byte) error {
	if len(msg) < fibRuleHdrLen {
		return errors.New("netcfg: a rule message too short")
	}
	req := nl.NewNetlinkRequest(typ, flags|unix.NLM_F_ACK)
	req.Sockets = map[int]*nl.SocketHandle{unix.NETLINK_ROUTE: s}
	req.AddRawData(withoutReportedFlags(msg))
	_, err := req.Execute(unix.NETLINK_ROUTE, 0)
	return err
}

// withoutReportedFlags clears the flags the kernel only reports (a detached
// iif or oif, an unresolved goto): an add would keep them.
func withoutReportedFlags(msg []byte) []byte {
	body := slices.Clone(msg)
	ruleFlags := binary.NativeEndian.Uint32(body[8:12])
	ruleFlags &^= unix.FIB_RULE_IIF_DETACHED | unix.FIB_RULE_OIF_DETACHED | unix.FIB_RULE_UNRESOLVED
	binary.NativeEndian.PutUint32(body[8:12], ruleFlags)
	return body
}

// ruleMsg sends a mark with its whole mask, as the kernel would set it, so
// that parseRawRule reads the kernel's copy as r again.
func ruleMsg(r Rule, proto netlink.RouteProtocol) []byte {
	b := make([]byte, fibRuleHdrLen)
	b[0] = unix.AF_INET
	if r.Family == IPv6 {
		b[0] = unix.AF_INET6
	}
	if r.Dst.IsValid() {
		b[1] = byte(r.Dst.Bits())
	}
	if r.Src.IsValid() {
		b[2] = byte(r.Src.Bits())
	}
	b[7] = unix.FR_ACT_TO_TBL
	if r.Invert {
		binary.NativeEndian.PutUint32(b[8:12], unix.FIB_RULE_INVERT)
	}
	u32 := func(v uint32) []byte { return binary.NativeEndian.AppendUint32(nil, v) }
	put := func(typ int, v []byte) { b = append(b, nl.NewRtAttr(typ, v).Serialize()...) }
	put(unix.FRA_PRIORITY, u32(uint32(r.Priority)))
	put(unix.FRA_TABLE, u32(uint32(kernelTable(r.Table))))
	if r.Dst.IsValid() {
		put(unix.FRA_DST, r.Dst.Addr().AsSlice())
	}
	if r.Src.IsValid() {
		put(unix.FRA_SRC, r.Src.Addr().AsSlice())
	}
	// Ranges of one.
	if r.Proto != 0 {
		put(unix.FRA_IP_PROTO, []byte{r.Proto})
	}
	port := func(p uint16) []byte {
		return binary.NativeEndian.AppendUint16(binary.NativeEndian.AppendUint16(nil, p), p)
	}
	if r.SrcPort != 0 {
		put(unix.FRA_SPORT_RANGE, port(r.SrcPort))
	}
	if r.DstPort != 0 {
		put(unix.FRA_DPORT_RANGE, port(r.DstPort))
	}
	if r.UID != 0 {
		put(unix.FRA_UID_RANGE, append(u32(r.UID), u32(r.UID)...))
	}
	if r.Oif != "" {
		put(unix.FRA_OIFNAME, nl.ZeroTerminated(r.Oif))
	}
	if r.Mark != 0 {
		put(unix.FRA_FWMARK, u32(r.Mark))
		put(unix.FRA_FWMASK, u32(math.MaxUint32))
	}
	if r.SuppressDefaultRoutes {
		put(unix.FRA_SUPPRESS_PREFIXLEN, u32(0))
	}
	put(unix.FRA_PROTOCOL, []byte{uint8(proto)})
	return b
}

// Linux 6.15 and later report a whole mask with a rule's port; x/sys doesn't
// name them.
const (
	fraSportMask = 28
	fraDportMask = 29
)

// parseRawRule marks a rule Other for anything netcfg never sets, attributes
// of newer kernels included.
func parseRawRule(b []byte) (rawRule, error) {
	if len(b) < fibRuleHdrLen {
		return rawRule{}, errors.New("netcfg: list rules: a rule message too short")
	}
	r := HostRule{Family: IPv4, Table: int(b[4]), Action: actionName(b[7]), SuppressPrefixlen: -1,
		Invert: binary.NativeEndian.Uint32(b[8:12])&unix.FIB_RULE_INVERT != 0}
	if b[0] == unix.AF_INET6 {
		r.Family = IPv6
	}
	unknown := b[3] != 0 // tos
	attrs, err := nl.ParseRouteAttr(b[fibRuleHdrLen:])
	if err != nil {
		return rawRule{}, fmt.Errorf("netcfg: list rules: %w", err)
	}
	out := rawRule{action: b[7], msg: slices.Clone(b)}
	u32 := func(v []byte) uint32 { return ruleValue(v, 4, &unknown, binary.NativeEndian.Uint32) }
	for _, at := range attrs {
		v := at.Value
		switch at.Attr.Type {
		case unix.FRA_PRIORITY:
			r.Priority = int(u32(v))
		case unix.FRA_TABLE:
			r.Table = int(u32(v))
		case unix.FRA_DST:
			if r.Dst, err = rulePrefix(r.Family, v, b[1]); err != nil {
				return rawRule{}, err
			}
		case unix.FRA_SRC:
			if r.Src, err = rulePrefix(r.Family, v, b[2]); err != nil {
				return rawRule{}, err
			}
		case unix.FRA_IP_PROTO:
			r.Proto = ruleValue(v, 1, &unknown, firstByte)
		case unix.FRA_SPORT_RANGE:
			r.SrcPort = ruleValue(oneOf(v), 2, &unknown, binary.NativeEndian.Uint16)
		case unix.FRA_DPORT_RANGE:
			r.DstPort = ruleValue(oneOf(v), 2, &unknown, binary.NativeEndian.Uint16)
		case fraSportMask, fraDportMask:
			unknown = unknown || !bytes.Equal(v, []byte{0xff, 0xff})
		case unix.FRA_UID_RANGE:
			r.UID = u32(oneOf(v))
		case unix.FRA_OIFNAME:
			r.Oif = strings.TrimRight(string(v), "\x00")
		case unix.FRA_FWMARK:
			r.Mark = u32(v)
		case unix.FRA_FWMASK:
			r.Mask = u32(v)
		case unix.FRA_SUPPRESS_PREFIXLEN:
			r.SuppressPrefixlen = int(int32(u32(v)))
		case unix.FRA_PROTOCOL:
			out.protocol = netlink.RouteProtocol(ruleValue(v, 1, &unknown, firstByte))
		default:
			unknown = true
		}
	}
	r.Other = unknown || !plainRule(r)
	out.rule = r
	return out, nil
}

// ruleValue is an attribute of size bytes; another size makes the rule unknown.
func ruleValue[T any](v []byte, size int, unknown *bool, read func([]byte) T) (none T) {
	if len(v) != size {
		*unknown = true
		return none
	}
	return read(v)
}

func firstByte(v []byte) byte { return v[0] }

// oneOf is the value of a range that holds only one; nil for another.
func oneOf(v []byte) []byte {
	if half := len(v) / 2; bytes.Equal(v[:half], v[half:]) {
		return v[:half]
	}
	return nil
}

// rulePrefix is an FRA_SRC's or FRA_DST's, of the length the header gives.
func rulePrefix(f Family, v []byte, bits byte) (netip.Prefix, error) {
	a, ok := netip.AddrFromSlice(v)
	want := 4
	if f == IPv6 {
		want = 16
	}
	if !ok || len(v) != want || int(bits) > 8*want {
		return netip.Prefix{}, fmt.Errorf("netcfg: list rules: a rule's source or destination of %d bytes, /%d", len(v), bits)
	}
	return netip.PrefixFrom(a, int(bits)), nil
}

// plainRule doesn't judge the selectors netcfg never sets (parseRawRule does)
// or the action (asRule does).
func plainRule(r HostRule) bool {
	return (r.SuppressPrefixlen == -1 || r.SuppressPrefixlen == 0) &&
		(r.Mark == 0 && r.Mask == 0 || r.Mark != 0 && r.Mask == math.MaxUint32)
}

func actionName(a uint8) string {
	switch a {
	case unix.FR_ACT_TO_TBL:
		return "lookup"
	case unix.FR_ACT_GOTO:
		return "goto"
	case unix.FR_ACT_NOP:
		return "nop"
	case unix.FR_ACT_BLACKHOLE:
		return "blackhole"
	case unix.FR_ACT_UNREACHABLE:
		return "unreachable"
	case unix.FR_ACT_PROHIBIT:
		return "prohibit"
	}
	return strconv.Itoa(int(a))
}
