//go:build lab

package lab_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab/censor"
)

// The loaded rhythm check (TP-337; TP-304's Notes, "Gate 1", step 3): does
// a reality link that coalesces show WireGuard's rekeys as small records in
// bulk more often than one that writes a record per packet?

const (
	// rhythmLoadOn is how long each transfer of the duty-cycled load runs.
	rhythmLoadOn = 2 * time.Second
	// rhythmLoadQuiet is the least between two transfers: the second
	// between them that the design asks for, and room for iperf3's own
	// start and end.
	rhythmLoadQuiet = 1300 * time.Millisecond
	// rhythmEdge is how far from its transfer's edges a rekey counts.
	rhythmEdge = 300 * time.Millisecond
	// rhythmHitWithin is how far from a rekey a small record in bulk is
	// its doing.
	rhythmHitWithin = time.Second
	// rhythmSmall is the length of the longest record the signal calls
	// small, 600 bytes with its header.
	rhythmSmall = 595
	// rhythmCounted is the least rekeys a run must count to be kept.
	rhythmCounted = 2
	// rhythmRuns is the runs kept per arm and load.
	rhythmRuns = 4
	// rhythmExtraBatches is how many batches may repeat runs.
	rhythmExtraBatches = 2
)

// rhythmLoad is a load of the check: iperf3's flags and, with mbit, the
// netem shaping under it.
type rhythmLoad struct {
	name string
	args []string
	mbit float64
	rtt  time.Duration
}

var rhythmLoads = []rhythmLoad{
	{name: "20M", args: []string{"-b", "20M"}, mbit: 50, rtt: 50 * time.Millisecond},
	{name: "saturating"},
}

// rhythmHoldRun is what one hold showed.
type rhythmHoldRun struct {
	load, arm string
	rekeys    []rekey
	flags     []string
	events    int // small records in bulk to the server, at 10 ms's grain
	back      int // the same from the server
}

// rekey is one of device-a's handshakes after the first: when WireGuard
// sent its first initiation, whether it counts, and whether a small record
// in bulk was within rhythmHitWithin of it, to the server (the way of the
// load and of the initiation) or either way.
type rekey struct {
	at                     time.Time
	counts, hit, hitEither bool
}

func (r rhythmHoldRun) counted() (n, hit, hitEither int) {
	for _, k := range r.rekeys {
		if !k.counts {
			continue
		}
		n++
		if k.hit {
			hit++
		}
		if k.hitEither {
			hitEither++
		}
	}
	return n, hit, hitEither
}

// TestCoalescingRekeysUnderLoad holds reality, device-a to server-1, under
// a load of 2 s on and over 1 s quiet through three of WireGuard's rekeys,
// with coalescing on and off, at 20 Mbit/s on a shaped path and
// saturating an unshaped one, against wireguard-rhythm at its defaults.
// Per load, over the kept runs, the share of counted rekeys with a small
// record in bulk within a second is no higher with coalescing than
// without. It is judged on small records either way, as the design has it,
// and on those to the server alone: the records of the inner TCP's acks
// coming back can be small records in bulk by themselves, in both arms,
// which would make the first comparison say nothing.
//
// A measurement (THINKPOL_LAB_COALESCE=1): 7.5 minutes a hold at real
// time, four holds at once, each batch one of every load and arm, so what
// else loads the machine falls on the arms alike.
func TestCoalescingRekeysUnderLoad(t *testing.T) {
	lab.LongTest(t)
	if os.Getenv("THINKPOL_LAB_COALESCE") == "" {
		t.Skip("a measurement: THINKPOL_LAB_COALESCE=1 runs it")
	}
	if wgTimerScaleErr != nil {
		t.Fatal(wgTimerScaleErr)
	}
	want := rhythmRuns
	if os.Getenv("THINKPOL_LAB_COALESCE_RUNS") != "" {
		want = coalesceRuns(t)
	}
	if wgTimerScale != 1 || want < rhythmRuns {
		t.Logf("a trial, not the gate: WireGuard's timers sped up by %d, %d runs an arm; the gate is THINKPOL_LAB_WG_TIMER_SCALE=1 and %d", wgTimerScale, want, rhythmRuns)
	}
	var kept []rhythmHoldRun
	has := func(load, arm string) (n int) {
		for _, r := range kept {
			if r.load == load && r.arm == arm {
				n++
			}
		}
		return n
	}
	for batch := range want + rhythmExtraBatches {
		var loads []rhythmLoad
		for _, l := range rhythmLoads {
			if min(has(l.name, "on"), has(l.name, "off")) < want {
				loads = append(loads, l)
			}
		}
		if len(loads) == 0 {
			break
		}
		var mu sync.Mutex
		t.Run(fmt.Sprintf("batch %d", batch+1), func(t *testing.T) {
			for _, l := range loads {
				for _, arm := range []string{"on", "off"} {
					t.Run(l.name+" "+arm, func(t *testing.T) {
						t.Parallel()
						r := holdUnderLoad(t, l, arm, batch)
						n, _, _ := r.counted()
						if n < rhythmCounted {
							t.Logf("TP337 %s %s: %d rekeys counted, want %d: the run is repeated", l.name, arm, n, rhythmCounted)
							return
						}
						mu.Lock()
						defer mu.Unlock()
						kept = append(kept, r)
					})
				}
			}
		})
		if t.Failed() {
			return
		}
	}
	for _, l := range rhythmLoads {
		for _, arm := range []string{"on", "off"} {
			if n := has(l.name, arm); n < want {
				t.Errorf("%s, coalescing %s: %d runs counted %d rekeys or more, want %d", l.name, arm, n, rhythmCounted, want)
			}
		}
		says, err := judgeRekeys(kept, l.name)
		t.Logf("TP337 %s: %s", l.name, says)
		if err != nil {
			t.Error(err)
		}
	}
}

// judgeRekeys compares the arms' pooled shares of hit rekeys at a load.
func judgeRekeys(runs []rhythmHoldRun, load string) (string, error) {
	var n, hit, either [2]int // on, off
	for _, r := range runs {
		if r.load != load {
			continue
		}
		i := 0
		if r.arm == "off" {
			i = 1
		}
		c, h, e := r.counted()
		n[i], hit[i], either[i] = n[i]+c, hit[i]+h, either[i]+e
	}
	says := fmt.Sprintf("rekeys hit to the server, on %d of %d, off %d of %d; either way, on %d of %d, off %d of %d",
		hit[0], n[0], hit[1], n[1], either[0], n[0], either[1], n[1])
	switch {
	case n[0] == 0 || n[1] == 0:
		return says, fmt.Errorf("%s: not decided, an arm counted no rekey: %s", load, says)
	case either[0]*n[1] > either[1]*n[0], hit[0]*n[1] > hit[1]*n[0]:
		return says, fmt.Errorf("%s: coalescing shows a larger share of rekeys as small records in bulk: %s", load, says)
	}
	return says, nil
}

// rhythmPeriod is the duty cycle's period at WireGuard's rekey period r: the
// shortest over on and quiet that divides r, so that every rekey, r and a
// round trip after the one before, comes at about the same point of its
// transfer, the one the run's first is set to.
func rhythmPeriod(r time.Duration) time.Duration {
	return r / (r / (rhythmLoadOn + rhythmLoadQuiet))
}

// rhythmOffset is how far into a transfer the run's first rekey is due:
// spread over the transfer's middle by batch, the same for both arms.
func rhythmOffset(batch int) time.Duration {
	return 500*time.Millisecond + time.Duration(batch%4)*250*time.Millisecond
}

// rhythmLoader runs iperf3 to $4 with the rest of its arguments for 2 s at
// each $1 + n × $2 (µs since the epoch) until $3, each line of its output
// after its time. A transfer that overran skips the ones it covered.
const rhythmLoader = `next=$1 period=$2 end=$3 to=$4; shift 4
while (( next < end )); do
  now=${EPOCHREALTIME/./}
  if (( next < now )); then next=$((next+period)); continue; fi
  sleep "$(printf '%d.%06d' $(((next-now)/1000000)) $(((next-now)%1000000)))"
  timeout 20 iperf3 -c "$to" --forceflush -f m -t 2 "$@" 2>&1 | while IFS= read -r l; do echo "$EPOCHREALTIME $l"; done
done`

// holdUnderLoad holds one tunnel under load with coalescing as arm says and
// reports what the censor saw of its rekeys.
func holdUnderLoad(t *testing.T, load rhythmLoad, arm string, batch int) rhythmHoldRun {
	l := lab.StartOwnSlot(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.Server1, lab.Camouflage))
	router, dev, server := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1)
	devIf, serverIf := dev.Interface(lab.NetDevices), server.Interface(lab.NetRelay)
	if load.mbit > 0 {
		// netem queues and drops a path's packets, not GSO's (newSendQueueLab).
		dev.MustExec(t, "ip", "link", "set", "dev", devIf, "gso_max_segs", "1")
		server.MustExec(t, "ip", "link", "set", "dev", serverIf, "gso_max_segs", "1")
		shapeLink(t, router, []string{router.Interface(lab.NetDevices), router.Interface(lab.NetRelay)}, load.mbit, load.rtt)
	}
	camouflage := lab.StartCamouflage(t, l)
	space := newM0SpaceOn(t, router, server, lab.NetRelay)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	envelope, version := space.build(t)
	space.install(t, dev, "device-a", envelope)
	space.install(t, server, "server-1", envelope)
	target, _ := space.overlay(1)
	configure(t, server, containerIsolation, coalesceConfig(arm))
	// WireGuard's handshakes are in the debug log.
	configure(t, dev, coalesceConfig(arm), `{"log_level": "debug"}`)
	serverUp := startUp(t, server)
	waitStatus(t, server, inMode("server"), mapApplied(version))
	waitLog(t, serverUp, workerApplied(version))
	server.Start(t, "iperf3", "-s", "-B", target.String())
	waitListeners(t, server, 5201, 1)

	// Every record the signal calls small; the rest only counted.
	settings := map[string]any{"trace": rhythmTrace, "traceUpTo": rhythmSmall}
	if wgTimerScale > 1 {
		settings["rekey"] = rekeyAfter().String()
	}
	b, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	c := startCensor(t, l, []censor.ModuleConfig{{Name: "wireguard-rhythm", Settings: b}})
	up := startUp(t, dev)
	waitStatus(t, dev, mapApplied(version), linkUp)
	start := time.Now()
	ping(t, dev, target)
	var first time.Time
	lab.Eventually(t, 10*time.Second, func() error {
		hs, err := handshakesIn(up.Output())
		if err != nil || len(hs) == 0 || hs[0].done.IsZero() {
			return fmt.Errorf("no handshake in device-a's debug log yet: %v (%v)", hs, err)
		}
		first = hs[0].done
		return nil
	})

	// The first rekey is due rekeyAfter after the first handshake: the
	// cycle is set so that it comes rhythmOffset into a transfer, iperf3's
	// own setup, about five round trips, before it.
	period := rhythmPeriod(rekeyAfter())
	begin := first.Add(rekeyAfter() - rhythmOffset(batch) - 5*load.rtt)
	for begin.After(time.Now().Add(period)) {
		begin = begin.Add(-period)
	}
	hold := rhythmHold(wgTimerScale)
	before := writtenBy(t, dev)
	loader := dev.Start(t, slices.Concat([]string{"env", "LC_ALL=C", "bash", "-c", rhythmLoader, "loader",
		strconv.FormatInt(begin.UnixMicro(), 10), strconv.FormatInt(period.Microseconds(), 10),
		strconv.FormatInt(start.Add(hold).UnixMicro(), 10), target.String()}, load.args)...)
	select {
	case <-loader.Done():
	case <-time.After(hold + time.Minute):
		t.Fatalf("the load didn't end %v after the hold", time.Minute)
	}
	wrote := writtenBy(t, dev)

	transfers, mbit := transfersIn(loader.Output())
	hs, err := handshakesIn(up.Output())
	if err != nil {
		t.Fatal(err)
	}
	tr, err := readRhythmTrace(router)
	if err != nil {
		t.Fatal(err)
	}
	r := rhythmHoldRun{load: load.name, arm: arm, rekeys: judgeHold(hs, transfers, tr)}
	for _, f := range tr.flags {
		r.flags = append(r.flags, fmt.Sprintf("%.1fs: %s", f.at.Sub(start).Seconds(), f.reason))
	}
	for _, e := range tr.events {
		if e.toServer {
			r.events++
		} else {
			r.back++
		}
	}
	var says []string
	var off []time.Duration
	for _, k := range r.rekeys {
		near := "no small record to the server near it"
		if d, ok := nearestAfter(tr.small, k.at); ok && d <= rhythmHitWithin {
			near = fmt.Sprintf("a small record to the server %v after it", d.Round(time.Millisecond))
			off = append(off, d)
		} else if arm == "off" {
			// Each handshake has a record of its own there: one the trace
			// lacks says the log doesn't time what the censor sees.
			t.Errorf("the rekey device-a logged at %.1fs has no small record in the trace within %v: the rekeys aren't timed", k.at.Sub(start).Seconds(), rhythmHitWithin)
		}
		says = append(says, fmt.Sprintf("%.2fs %s (counts %v, hit %v, either way %v)", k.at.Sub(start).Seconds(), near, k.counts, k.hit, k.hitEither))
	}
	stats, err := c.stats()
	if err != nil {
		t.Error(err)
	}
	t.Logf("TP337 %s %s: %d transfers, median %.0f Mbit/s; rekeys %s; flags %q; small records in bulk %d to the server and %d from it (10 ms each); the log leads the trace by %v; device-a wrote %s, on its latest link %s; the queue dropped %d and the censor's socket %d",
		load.name, arm, len(transfers), medianOf(mbit), strings.Join(says, ", "), r.flags, r.events, r.back, off,
		wrote.since(before), wrote, stats.QueueDropped-c.start.QueueDropped, stats.UserDropped-c.start.UserDropped)
	if len(tr.unframed) > 0 {
		t.Errorf("the censor couldn't frame %v: what it missed there is unknown", tr.unframed)
	}
	// A flag ends its link's trace; without one, the trace has what the
	// device wrote.
	if len(tr.flags) == 0 && tr.records < int(wrote.records)*99/100 {
		t.Errorf("the trace has %d records to the server of %d the link wrote", tr.records, wrote.records)
	}
	return r
}

// handshake is one of WireGuard's: its first initiation and its answer,
// zero while it has none.
type handshake struct{ sent, done time.Time }

var logTime = regexp.MustCompile(`(?m)^.*?\btime=(\S+) .*(Sending handshake initiation|Received handshake response).*$`)

// handshakesIn reads the handshakes a node started from its debug log. An
// initiation before the last one's answer is a retry of the same.
func handshakesIn(log string) ([]handshake, error) {
	var out []handshake
	for _, m := range logTime.FindAllStringSubmatch(log, -1) {
		at, err := time.Parse(time.RFC3339Nano, m[1])
		if err != nil {
			return nil, err
		}
		open := len(out) > 0 && out[len(out)-1].done.IsZero()
		switch {
		case strings.HasPrefix(m[2], "Sending") && !open:
			out = append(out, handshake{sent: at})
		case strings.HasPrefix(m[2], "Received") && open:
			out[len(out)-1].done = at
		}
	}
	return out, nil
}

var (
	// iperf3's first report, at 1 s: it flushes nothing before it.
	transferStart = regexp.MustCompile(`(?m)^([0-9]+)\.([0-9]{6}) \[ *[0-9]+\] +0\.00-(1\.[0-9]+) +sec .* Mbits/sec`)
	transferRate  = regexp.MustCompile(`(?m) ([0-9.]+) Mbits/sec .*receiver$`)
)

// transfersIn reads rhythmLoader's output: when each transfer's data began
// to flow, and the rates its receiver saw, in Mbit/s.
func transfersIn(out string) ([]time.Time, []float64) {
	var ts []time.Time
	for _, m := range transferStart.FindAllStringSubmatch(out, -1) {
		us, _ := strconv.ParseInt(m[1]+m[2], 10, 64)
		sec, _ := strconv.ParseFloat(m[3], 64)
		ts = append(ts, time.UnixMicro(us).Add(-time.Duration(sec*float64(time.Second))))
	}
	var rates []float64
	for _, m := range transferRate.FindAllStringSubmatch(out, -1) {
		v, _ := strconv.ParseFloat(m[1], 64)
		rates = append(rates, v)
	}
	return ts, rates
}

// rhythmTraced is what the check reads of wireguard-rhythm's trace.
type rhythmTraced struct {
	events   []tracedEvent // small records in bulk
	small    []time.Time   // records of their size to the server, in bulk or not
	flags    []tracedFlag
	records  int      // all records to the server
	unframed []string // flows the module or the censor gave up on
}

type tracedEvent struct {
	at       time.Time // to 10 ms
	toServer bool
}

type tracedFlag struct {
	at     time.Time
	reason string
}

// readRhythmTrace reads the trace in the router: the node picks its small
// records, merging repeats of one size, way and 10 ms, and counts
// every record to the server, those the trace left out included.
func readRhythmTrace(router *lab.Node) (rhythmTraced, error) {
	out, err := execRead(router, 5*time.Minute, "env", "LC_ALL=C", "bash", "-c", rhythmPick, "pick", rhythmTrace)
	if err != nil {
		return rhythmTraced{}, fmt.Errorf("reading the trace: %w", err)
	}
	tr, err := parsePicked(out)
	if err != nil {
		return tr, err
	}
	log, err := execRead(router, pollTimeout, "cat", censorLogPath)
	if err != nil {
		return tr, err
	}
	err = readLinkVerdicts(&tr, completeLines(log))
	return tr, err
}

// rhythmPick picks from the trace $1 what parsePicked reads.
const rhythmPick = `[ -s "$1" ] || { echo "no trace in $1"; exit 1; }
t='s/^\{"flow":"([^"]*)","end":"([^".Z]*)(\.[0-9]{1,2})?[0-9]*Z"'
grep -E '"smallInBulk"' "$1" | sed -E "$t"',"size":0.*"smallInBulk":([0-9]+).*/event \2\3Z \1/' | uniq
grep -E ':443","end":"[^"]*","size":([0-9]|[0-9][0-9]|[1-4][0-9][0-9]|5[0-8][0-9]|59[0-5])[,}]' "$1" | grep -v '"size":0[,}]' | sed -E "$t"'.*/small \2\3Z \1/' | uniq
n=$(grep -cE ':443","end":"[^"]*","size":[1-9]' "$1")
while IFS= read -r s; do n=$((n+s)); done < <(sed -nE 's/^\{"flow":"[^"]*:443","end".*"skipped":([0-9]+).*/\1/p' "$1")
echo "records $n"
exit 0`

// readLinkVerdicts reads off the verdict log what the censor did to the
// links' flows: each connection's cut (the trace lacks those of the signals
// that judge a record once it has traced it), once, not again as its other
// direction's next packet is dropped, and the streams it couldn't follow.
func readLinkVerdicts(tr *rhythmTraced, log string) error {
	cut := map[censor.FlowKey]bool{}
	_, err := matchVerdicts(log, func(e verdictLine) bool {
		link := e.Key.Proto == censor.ProtoTCP && (e.Key.DstPort == 443 || e.Key.SrcPort == 443)
		if link && e.Event == censor.EventDecision && e.Verdict != censor.Accept && !cut[e.Key] {
			cut[e.Key], cut[e.Key.Reverse()] = true, true
			tr.flags = append(tr.flags, tracedFlag{e.Time, e.Reason})
		}
		if link && (e.Event == censor.EventIgnore && e.Reason == censor.IgnoreEvicted || e.Event == censor.EventTag && strings.HasSuffix(e.Reason, "stream not framed")) {
			tr.unframed = append(tr.unframed, e.Flow)
		}
		return false
	})
	return err
}

// parsePicked reads readRhythmTrace's picked lines.
func parsePicked(out string) (rhythmTraced, error) {
	var tr rhythmTraced
	for line := range strings.Lines(out) {
		line = strings.TrimSuffix(line, "\n")
		kind, rest, _ := strings.Cut(line, " ")
		if kind == "records" {
			n, err := strconv.Atoi(rest)
			if err != nil {
				return tr, fmt.Errorf("picked line %q: %w", line, err)
			}
			tr.records = n
			continue
		}
		when, flow, ok := strings.Cut(rest, " ")
		at, err := time.Parse(time.RFC3339Nano, when)
		if !ok || err != nil || kind != "event" && kind != "small" {
			return tr, fmt.Errorf("picked line %q: %v", line, err)
		}
		toServer := strings.HasSuffix(flow, ":443")
		if kind == "event" {
			tr.events = append(tr.events, tracedEvent{at, toServer})
		} else if toServer {
			tr.small = append(tr.small, at)
		}
	}
	return tr, nil
}

// judgeHold is the handshakes after the first as rekeys: one counts if it
// falls in a transfer, from its start for rhythmLoadOn, rhythmEdge or more from its edges, on a link the
// censor hadn't cut in that transfer before it, since no load crosses a
// cut link.
func judgeHold(hs []handshake, transfers []time.Time, tr rhythmTraced) []rekey {
	var out []rekey
	for i, h := range hs {
		if i == 0 {
			continue
		}
		k := rekey{at: h.sent}
		for _, x := range transfers {
			into := h.sent.Sub(x)
			cut := slices.ContainsFunc(tr.flags, func(f tracedFlag) bool { return !f.at.Before(x) && f.at.Before(h.sent) })
			if into >= rhythmEdge && into <= rhythmLoadOn-rhythmEdge && !cut {
				k.counts = true
			}
		}
		for _, e := range tr.events {
			if d := e.at.Sub(h.sent).Abs(); d <= rhythmHitWithin {
				k.hitEither = true
				k.hit = k.hit || e.toServer
			}
		}
		out = append(out, k)
	}
	return out
}

// nearestAfter is how long after at the first of times not before it is,
// the trace's 10 ms allowed for.
func nearestAfter(times []time.Time, at time.Time) (time.Duration, bool) {
	best, ok := time.Duration(0), false
	for _, x := range times {
		if d := x.Sub(at); d >= -10*time.Millisecond && (!ok || d < best) {
			best, ok = d, true
		}
	}
	return best, ok
}

// TestRhythmLoadCycle: the duty cycle's period divides the rekey period
// and leaves the quiet, at every timer scale, and a run's first rekey and
// the two after it, a round trip later each, fall where they count.
func TestRhythmLoadCycle(t *testing.T) {
	for scale := 1; scale <= 10; scale++ {
		r := 120 * time.Second / time.Duration(scale)
		p := rhythmPeriod(r)
		if off := r % p; p < rhythmLoadOn+rhythmLoadQuiet || off > time.Microsecond {
			t.Errorf("rekeys every %v: a period of %v, %v short of dividing them", r, p, off)
		}
	}
	for batch := range 8 {
		if o := rhythmOffset(batch); o < rhythmEdge || o+3*100*time.Millisecond > rhythmLoadOn-rhythmEdge {
			t.Errorf("batch %d: the first rekey %v into a transfer", batch, o)
		}
	}
}

// TestHandshakesIn: a handshake runs from its first initiation to its
// answer; a retry is the same one, and one without an answer stays open.
func TestHandshakesIn(t *testing.T) {
	const log = `time=2026-12-01T10:00:00.100Z level=DEBUG msg="peer(AAAA…AAAA) - Sending handshake initiation" service=thinkpol
time=2026-12-01T10:00:00.150Z level=DEBUG msg="peer(AAAA…AAAA) - Received handshake response" service=thinkpol
time=2026-12-01T10:00:10.000Z level=DEBUG msg="peer(AAAA…AAAA) - Sending keepalive packet" service=thinkpol
time=2026-12-01T10:02:00.200Z level=DEBUG msg="peer(AAAA…AAAA) - Sending handshake initiation" service=thinkpol
time=2026-12-01T10:02:05.300Z level=DEBUG msg="peer(AAAA…AAAA) - Sending handshake initiation" service=thinkpol
time=2026-12-01T10:02:05.400Z level=DEBUG msg="peer(AAAA…AAAA) - Received handshake response" service=thinkpol
time=2026-12-01T10:04:05.500Z level=DEBUG msg="peer(AAAA…AAAA) - Sending handshake initiation" service=thinkpol
`
	at := func(m, s, ms int) time.Time { return time.Date(2026, 12, 1, 10, m, s, ms*1e6, time.UTC) }
	want := []handshake{{at(0, 0, 100), at(0, 0, 150)}, {at(2, 0, 200), at(2, 5, 400)}, {sent: at(4, 5, 500)}}
	got, err := handshakesIn(log)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v, want %v", got, err, want)
	}
}

// TestTransfersIn: a transfer starts an interval before iperf3's first
// report, which its first lines wait for.
func TestTransfersIn(t *testing.T) {
	const out = `1700000001.250100 Connecting to host 10.1.0.1, port 5201
1700000001.250150 [  5] local 10.1.0.2 port 40000 connected to 10.1.0.1 port 5201
1700000001.260200 [  5]   0.00-1.01   sec  2.50 MBytes  21.0 Mbits/sec    0    300 KBytes
1700000002.310000 [  5]   0.00-2.00   sec  4.88 MBytes  20.5 Mbits/sec    0             sender
1700000002.310100 [  5]   0.00-2.05   sec  4.75 MBytes  19.4 Mbits/sec                  receiver
1700000003.400000 iperf3: error - unable to connect to server
`
	starts, rates := transfersIn(out)
	if !slices.Equal(starts, []time.Time{time.UnixMicro(1_700_000_000_250_200)}) || !slices.Equal(rates, []float64{19.4}) {
		t.Errorf("got %v and %v", starts, rates)
	}
}

// TestRhythmPick: the node's pick of a trace, read back: small records to
// the server once per 10 ms and way, events both ways, and every record to
// the server counted, those left out of the trace included; records from
// the server and size-0 lines aren't.
func TestRhythmPick(t *testing.T) {
	const trace = `{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:00.201Z","size":507}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:00.209Z","size":507}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:00.25Z","size":595,"skipped":40}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:00.3Z","size":596,"flagged":"why"}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:00.201Z","size":0,"smallInBulk":512}
{"flow":"tcp 203.0.113.9:443-\u003e192.0.2.1:40000","end":"2026-12-01T10:02:01Z","size":0,"smallInBulk":512}
{"flow":"tcp 203.0.113.9:443-\u003e192.0.2.1:40000","end":"2026-12-01T10:02:01Z","size":507,"skipped":9}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:02Z","size":0}
`
	path := filepath.Join(t.TempDir(), "rhythm.jsonl")
	if err := os.WriteFile(path, []byte(trace), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", rhythmPick, "pick", path)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	tr, err := parsePicked(string(out))
	at := func(ms int) time.Time { return time.Date(2026, 12, 1, 10, 2, 0, ms*1e6, time.UTC) }
	if err != nil || tr.records != 44 || !slices.Equal(tr.small, []time.Time{at(200), at(250)}) ||
		!slices.Equal(tr.events, []tracedEvent{{at(200), true}, {at(1000), false}}) {
		t.Errorf("got %+v, %v, from %q", tr, err, out)
	}
}

// TestParsePicked: the picked trace's events and small records by way and
// time, and the count of all; a line of another shape is an error.
func TestParsePicked(t *testing.T) {
	tr, err := parsePicked(`event 2026-12-01T10:02:00.20Z tcp 192.0.2.1:40000->203.0.113.9:443
event 2026-12-01T10:02:00Z tcp 203.0.113.9:443->192.0.2.1:40000
small 2026-12-01T10:02:00.2Z tcp 192.0.2.1:40000->203.0.113.9:443
records 42
`)
	base := time.Date(2026, 12, 1, 10, 2, 0, 0, time.UTC)
	at := base.Add(200 * time.Millisecond)
	if err != nil || tr.records != 42 || !slices.Equal(tr.events, []tracedEvent{{at, true}, {base, false}}) || !slices.Equal(tr.small, []time.Time{at}) {
		t.Errorf("got %+v, %v", tr, err)
	}
	for _, bad := range []string{"records \n", "event now tcp a->b\n", "other 2026-12-01T10:02:00Z x\n", "{\n"} {
		if tr, err := parsePicked(bad); err == nil {
			t.Errorf("%q: %+v, want an error", bad, tr)
		}
	}
}

// TestReadLinkVerdicts: a connection's cut is read once, at its first
// direction's, and one after a redial again; a stream the censor lost or
// couldn't frame is read, and what isn't a link's is left out.
func TestReadLinkVerdicts(t *testing.T) {
	const log = `{"time":"2026-12-01T10:00:00Z","event":"decision","flow":"tcp 192.0.2.1:40000->203.0.113.9:443","verdict":"accept"}
{"time":"2026-12-01T10:06:00Z","event":"decision","flow":"tcp 192.0.2.1:40000->203.0.113.9:443","verdict":"drop","reason":"why"}
{"time":"2026-12-01T10:06:03Z","event":"decision","flow":"tcp 203.0.113.9:443->192.0.2.1:40000","verdict":"drop","reason":"why"}
{"time":"2026-12-01T10:07:00Z","event":"decision","flow":"tcp 203.0.113.9:443->192.0.2.1:40001","verdict":"reset","reason":"again"}
{"time":"2026-12-01T10:07:00Z","event":"decision","flow":"tcp 192.0.2.1:40002->203.0.113.9:80","verdict":"drop","reason":"not a link"}
{"time":"2026-12-01T10:08:00Z","event":"ignore","flow":"tcp 192.0.2.1:40003->203.0.113.9:443","verdict":"accept","reason":"out-of-order buffer full"}
{"time":"2026-12-01T10:08:00Z","event":"ignore","flow":"tcp 192.0.2.1:40004->203.0.113.9:443","verdict":"accept","reason":"bad checksum"}
{"time":"2026-12-01T10:08:00Z","event":"tag","flow":"tcp 203.0.113.9:443->192.0.2.1:40005","verdict":"accept","reason":"wireguard-rhythm: stream not framed"}
{"time":"2026-12-01T10:09:00Z","event":"summary","flow":"tcp 192.0.2.1:40006->203.0.113.9:443","verdict":"drop","reason":"why"}
`
	var tr rhythmTraced
	err := readLinkVerdicts(&tr, log)
	at := func(m int) time.Time { return time.Date(2026, 12, 1, 10, m, 0, 0, time.UTC) }
	if err != nil || !slices.Equal(tr.flags, []tracedFlag{{at(6), "why"}, {at(7), "again"}}) ||
		!slices.Equal(tr.unframed, []string{"tcp 192.0.2.1:40003->203.0.113.9:443", "tcp 203.0.113.9:443->192.0.2.1:40005"}) {
		t.Errorf("got %+v, %v", tr, err)
	}
}

// TestJudgeHold: the handshakes after the first count from 300 ms into a
// transfer to 300 ms before its end, unless the link was cut earlier in
// it; each is hit by a small record in bulk within a second, and whose way
// it went is kept apart.
func TestJudgeHold(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	ms := func(n int) time.Time { return start.Add(time.Duration(n) * time.Millisecond) }
	for _, c := range []struct {
		name   string
		sent   time.Time
		events []tracedEvent
		flags  []tracedFlag
		want   rekey
	}{
		{"in the middle", ms(1000), nil, nil, rekey{counts: true}},
		{"300 ms in", ms(300), nil, nil, rekey{counts: true}},
		{"299 ms in", ms(299), nil, nil, rekey{}},
		{"300 ms before the end", ms(1700), nil, nil, rekey{counts: true}},
		{"299 ms before the end", ms(1701), nil, nil, rekey{}},
		{"in the quiet", ms(2500), nil, nil, rekey{}},
		{"in the second transfer", ms(4333), nil, nil, rekey{counts: true}},
		{"hit a second after", ms(1000), []tracedEvent{{ms(2000), true}}, nil, rekey{counts: true, hit: true, hitEither: true}},
		{"hit a second before", ms(1000), []tracedEvent{{ms(0), true}}, nil, rekey{counts: true, hit: true, hitEither: true}},
		{"missed by 1 ms", ms(1000), []tracedEvent{{ms(2001), true}}, nil, rekey{counts: true}},
		{"missed by 1 ms before", ms(1000), []tracedEvent{{ms(-1), true}}, nil, rekey{counts: true}},
		{"hit from the server", ms(1000), []tracedEvent{{ms(1010), false}}, nil, rekey{counts: true, hitEither: true}},
		{"hit both ways", ms(1000), []tracedEvent{{ms(1005), true}, {ms(1010), false}}, nil, rekey{counts: true, hit: true, hitEither: true}},
		{"the cut it caused", ms(1000), nil, []tracedFlag{{ms(1010), "x"}}, rekey{counts: true}},
		{"cut before it in the transfer", ms(1000), nil, []tracedFlag{{ms(900), "x"}}, rekey{}},
		{"cut in the transfer before", ms(4333), nil, []tracedFlag{{ms(900), "x"}}, rekey{counts: true}},
	} {
		got := judgeHold([]handshake{{sent: ms(1000)}, {sent: c.sent}}, []time.Time{ms(0), ms(3333)}, rhythmTraced{events: c.events, flags: c.flags})
		c.want.at = c.sent
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: %+v, want %+v alone", c.name, got, c.want)
		}
	}
}

// TestJudgeRekeys: the check passes while coalescing's share of hit rekeys,
// pooled over a load's runs, is at most the other arm's, to the server and
// either way; rekeys that don't count and other loads' are left out, and an
// arm without a counted rekey decides nothing.
func TestJudgeRekeys(t *testing.T) {
	// n rekeys counted, hit of them to the server and either of them
	// either way, and one hit that doesn't count.
	run := func(load, arm string, n, hit, either int) rhythmHoldRun {
		r := rhythmHoldRun{load: load, arm: arm, rekeys: []rekey{{hit: true, hitEither: true}}}
		for i := range n {
			r.rekeys = append(r.rekeys, rekey{counts: true, hit: i < hit, hitEither: i < either})
		}
		return r
	}
	for _, c := range []struct {
		name string
		runs []rhythmHoldRun
		want string // in the error, "" for a pass
	}{
		{"fewer", []rhythmHoldRun{run("a", "on", 3, 0, 1), run("a", "off", 3, 3, 3)}, ""},
		{"as many", []rhythmHoldRun{run("a", "on", 3, 2, 2), run("a", "off", 3, 2, 2)}, ""},
		{"a share, not a count", []rhythmHoldRun{run("a", "on", 3, 1, 1), run("a", "on", 3, 1, 1), run("a", "off", 3, 1, 1)}, ""},
		{"a larger share of fewer", []rhythmHoldRun{run("a", "on", 2, 1, 1), run("a", "off", 3, 1, 1)}, "larger share"},
		{"more to the server alone", []rhythmHoldRun{run("a", "on", 3, 1, 3), run("a", "off", 3, 0, 3)}, "larger share"},
		{"more either way alone", []rhythmHoldRun{run("a", "on", 3, 0, 1), run("a", "off", 3, 0, 0)}, "larger share"},
		{"more at another load", []rhythmHoldRun{run("a", "on", 3, 1, 1), run("a", "off", 3, 1, 1), run("b", "on", 3, 3, 3), run("b", "off", 3, 0, 0)}, ""},
		{"none counted", []rhythmHoldRun{run("a", "on", 3, 0, 0), run("a", "off", 0, 0, 0)}, "not decided"},
	} {
		says, err := judgeRekeys(c.runs, "a")
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %q, %v; want %q", c.name, says, err, c.want)
		}
	}
}
