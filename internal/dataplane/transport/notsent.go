package transport

// NotSentAuto, given as a stream transport's unsent bound, sets each
// link's bound from the path layer's view of the link (NotSentFor).
const NotSentAuto = -1

// The bounds NotSentFor keeps to. A link starts at the lower one until it
// is measured. Below 16 KiB a fast writer may not refill the socket before
// the kernel has sent it all. Past 4 MiB the bound holds seconds at the
// rates where it still matters.
const (
	NotSentAutoMin = 16 << 10
	NotSentAutoMax = 4 << 20
)

// NotSentFor is the unsent bound for a link that path sees as v, where cur
// is the bound set now (0: none yet). The bound is a quarter of the link's
// bandwidth-delay product (v.SendRate × v.MinRTT), clamped to
// NotSentAutoMin–NotSentAutoMax, and NotSentAutoMin until both are
// measured. A quarter adds at most a quarter of the round trip at the
// link's rate to a packet's wait, and leaves the kernel room for the
// bursts the outer TCP sends after it backs off. cur is kept while the new
// value is within a step of it (more than 2/3 and less than 3/2 of cur),
// so the option is set again only when the estimate moves.
func NotSentFor(cur int, v PathView) int {
	want := NotSentAutoMin
	if v.SendRate > 0 && v.MinRTT > 0 {
		bdp := float64(v.SendRate) * v.MinRTT.Seconds()
		want = int(min(max(bdp/4, NotSentAutoMin), NotSentAutoMax))
	}
	if cur > 0 && 3*want > 2*cur && 2*want < 3*cur {
		return cur
	}
	return want
}
