//go:build lab

package lab_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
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
	// rhythmDirectWithin is the direct measure's: a small record in bulk
	// from rhythmDirectLead before the initiation to this after it, plus
	// the censor's worst lag near it, is its record.
	rhythmDirectWithin = 100 * time.Millisecond
	// rhythmDirectLead is how far the censor's record may come before the
	// device logged the initiation: the log is written after the write it
	// reports (the trace led it by up to 8 ms).
	rhythmDirectLead = 10 * time.Millisecond
	// rhythmMaxLag is the most the censor may read a packet late in a
	// kept hold (by TCP timestamps): the signal's 20 ms windows, the
	// direct measure's 100 ms and the timing of rekeys all assume it reads
	// records about when they cross.
	rhythmMaxLag = 100 * time.Millisecond
	// rhythmFullRecord is a full record's size on the wire: 16,384 bytes
	// of plaintext, its type, its tag and its header.
	rhythmFullRecord = 16384 + 1 + 16 + 5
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
	events    int // small records in bulk to the server
	back      int // the same from the server
	causes    smallCauses
	mb        float64       // what device-a's link wrote over the hold, in MB
	lag       time.Duration // the most the censor read a packet late
	cpu       time.Duration // censord's CPU time over the hold
	// unhealthy: the censor's health failed the hold (censorTrusted), and
	// nothing else did; a hold that failed otherwise, its checks of the
	// trace included, ends the run.
	unhealthy bool
}

// rekey is one of device-a's handshakes after the first: when WireGuard
// sent its first initiation, whether it counts, and whether a small record
// in bulk was within rhythmHitWithin of it, to the server (the way of the
// load and of the initiation) or either way; direct and directEither are
// the same from rhythmDirectLead before it to rhythmDirectWithin plus lag
// after it. A rekey after the censor cut a link of the hold is hit every
// way: the cut is what the censor saw, and until the link's next
// connection is traced the trace shows only part of the rekey.
type rekey struct {
	at                     time.Time
	counts, hit, hitEither bool
	direct, directEither   bool
	cut                    bool
	lag                    time.Duration // the most within rhythmHitWithin of it
}

// smallCauses sorts a hold's small records in bulk to the server by what
// most likely wrote them: a full record's last frame's tail written alone
// (the record before it full), else one within rhythmDirectWithin after
// device-a logged a WireGuard handshake message or keepalive (from
// rhythmDirectLead before it, the log's own lag), else lone
// (a liveness frame, or anything else written alone); control is the
// liveness frames device-a wrote over the hold, all of them.
type smallCauses struct {
	tails, handshakes, keepalives, lone int
	control                             uint64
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

// countedDirect is counted with the direct measure.
func (r rhythmHoldRun) countedDirect() (n, hit, hitEither int) {
	for _, k := range r.rekeys {
		if !k.counts {
			continue
		}
		n++
		if k.direct {
			hit++
		}
		if k.directEither {
			hitEither++
		}
	}
	return n, hit, hitEither
}

// rhythmArmTally is what became of a load and arm's holds: run, repeated
// for too few rekeys, repeated for the censor's health, or failed
// otherwise, which ends the run.
type rhythmArmTally struct {
	run, fewRekeys, failed, broken int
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
// which would make the first comparison say nothing. The same comparison
// with a hit only 0 to 100 ms after the initiation, the direct measure,
// is reported beside it and judges nothing.
//
// A hold fails, and isn't kept, if the censor read a packet more than
// rhythmMaxLag late or its trace has no lag at all, the queue dropped one,
// or the censor lost a stream: the next batch runs it again. A hold that
// fails anything else, the off arm's timing of rekeys or the trace's count
// of records included, ends the run: those say the check's own reading is
// wrong, and a rerun would keep only the holds where it happened to hold.
// A load at which the off arm hits every rekey is not decided (ceiling).
//
// THINKPOL_LAB_COALESCE_LOADS, a comma-separated list of the loads' names
// (20M, saturating), runs only those.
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
	loadsRun, err := rhythmLoadsNamed(os.Getenv("THINKPOL_LAB_COALESCE_LOADS"))
	if err != nil {
		t.Fatal(err)
	}
	var kept []rhythmHoldRun
	tally := map[[2]string]*rhythmArmTally{}
	for _, l := range loadsRun {
		for _, arm := range []string{"on", "off"} {
			tally[[2]string{l.name, arm}] = &rhythmArmTally{}
		}
	}
	has := func(load, arm string) (n int) {
		for _, r := range kept {
			if r.load == load && r.arm == arm {
				n++
			}
		}
		return n
	}
	ended := false
	for batch := range want + rhythmExtraBatches {
		var loads []rhythmLoad
		for _, l := range loadsRun {
			if min(has(l.name, "on"), has(l.name, "off")) < want {
				loads = append(loads, l)
			}
		}
		if len(loads) == 0 {
			break
		}
		var mu sync.Mutex
		failed, broken := 0, 0
		t.Run(fmt.Sprintf("batch %d", batch+1), func(t *testing.T) {
			for _, l := range loads {
				for _, arm := range []string{"on", "off"} {
					t.Run(l.name+" "+arm, func(t *testing.T) {
						t.Parallel()
						n := 0
						var r rhythmHoldRun
						// A hold the censor's health failed (lag, drops,
						// a lost stream) isn't kept: the next batch runs
						// it again. One that failed otherwise, before it
						// returned too, ends the run.
						defer func() {
							mu.Lock()
							defer mu.Unlock()
							a := tally[[2]string{l.name, arm}]
							a.run++
							switch {
							case t.Failed() && r.unhealthy:
								a.failed++
								failed++
							case t.Failed():
								a.broken++
								broken++
							case n < rhythmCounted:
								a.fewRekeys++
							default:
								kept = append(kept, r)
							}
						}()
						r = holdUnderLoad(t, l, arm, batch)
						n, _, _ = r.counted()
						if n < rhythmCounted {
							t.Logf("TP337 %s %s: %d rekeys counted, want %d: the run is repeated", l.name, arm, n, rhythmCounted)
						}
					})
				}
			}
		})
		if broken > 0 {
			t.Errorf("batch %d: %d holds failed on more than the censor's health: the run ends, nothing judged", batch+1, broken)
			ended = true
			break
		}
		// Every hold failing is the lab or the check, not chance: running
		// the batch again would fail alike.
		if failed == 2*len(loads) {
			t.Errorf("every hold of batch %d failed: no more batches", batch+1)
			break
		}
	}
	for _, l := range loadsRun {
		for _, arm := range []string{"on", "off"} {
			if n := has(l.name, arm); n < want && !ended {
				t.Errorf("%s, coalescing %s: %d runs kept, want %d", l.name, arm, n, want)
			}
			t.Logf("TP337 %s %s: %s", l.name, arm, armSummary(kept, l.name, arm, *tally[[2]string{l.name, arm}]))
		}
		if ended {
			t.Logf("TP337 %s: not judged, the run ended", l.name)
			continue
		}
		says, err := judgeRekeys(kept, l.name)
		t.Logf("TP337 %s: %s", l.name, says)
		if err != nil {
			t.Error(err)
		}
		t.Logf("TP337 %s, the direct measure (judges nothing): %s", l.name, judgeDirect(kept, l.name))
	}
}

// rhythmLoadsNamed is the loads names lists, comma-separated, in
// rhythmLoads' order; every load for "".
func rhythmLoadsNamed(names string) ([]rhythmLoad, error) {
	if names == "" {
		return rhythmLoads, nil
	}
	want := strings.Split(names, ",")
	for _, n := range want {
		if !slices.ContainsFunc(rhythmLoads, func(l rhythmLoad) bool { return l.name == n }) {
			return nil, fmt.Errorf("THINKPOL_LAB_COALESCE_LOADS=%q: no load %q (20M, saturating)", names, n)
		}
	}
	var out []rhythmLoad
	for _, l := range rhythmLoads {
		if slices.Contains(want, l.name) {
			out = append(out, l)
		}
	}
	return out, nil
}

// armSummary is what a load and arm's kept holds showed, and how many
// were run, repeated for counting too few rekeys or for the censor's
// health, or failed otherwise.
func armSummary(runs []rhythmHoldRun, load, arm string, a rhythmArmTally) string {
	var tails, hs, kas, lone, control, lag, cpu []float64
	for _, r := range runs {
		if r.load != load || r.arm != arm {
			continue
		}
		mb := max(r.mb, 1e-9)
		tails = append(tails, float64(r.causes.tails)/mb)
		hs = append(hs, float64(r.causes.handshakes)/mb)
		kas = append(kas, float64(r.causes.keepalives)/mb)
		lone = append(lone, float64(r.causes.lone)/mb)
		control = append(control, float64(r.causes.control)/mb)
		lag = append(lag, float64(r.lag.Milliseconds()))
		cpu = append(cpu, r.cpu.Seconds())
	}
	span := func(v []float64, f string) string {
		if len(v) == 0 {
			return "none"
		}
		return fmt.Sprintf(f+"–"+f, slices.Min(v), slices.Max(v))
	}
	return fmt.Sprintf("%d holds run, %d repeated for fewer than %d counted rekeys, %d failed the censor's health and were repeated, %d failed otherwise; per MB written, small records in bulk to the server: tails %s, handshakes %s, keepalives %s, lone %s (liveness frames written %s); the censor's lag %s ms, its CPU %s s a hold",
		a.run, a.fewRekeys, rhythmCounted, a.failed, a.broken, span(tails, "%.2f"), span(hs, "%.3f"), span(kas, "%.3f"), span(lone, "%.2f"), span(control, "%.2f"), span(lag, "%.0f"), span(cpu, "%.0f"))
}

// judgeRekeys compares the arms' pooled shares of hit rekeys at a load.
func judgeRekeys(runs []rhythmHoldRun, load string) (string, error) {
	return judgeShares(runs, load, rhythmHoldRun.counted)
}

// judgeDirect is judgeRekeys on the direct measure, as a line to report.
func judgeDirect(runs []rhythmHoldRun, load string) string {
	says, err := judgeShares(runs, load, rhythmHoldRun.countedDirect)
	if err != nil {
		return "fails: " + err.Error()
	}
	return "passes: " + says
}

func judgeShares(runs []rhythmHoldRun, load string, count func(rhythmHoldRun) (n, hit, hitEither int)) (string, error) {
	var n, hit, either [2]int // on, off
	for _, r := range runs {
		if r.load != load {
			continue
		}
		i := 0
		if r.arm == "off" {
			i = 1
		}
		c, h, e := count(r)
		n[i], hit[i], either[i] = n[i]+c, hit[i]+h, either[i]+e
	}
	says := fmt.Sprintf("rekeys hit to the server, on %d of %d, off %d of %d; either way, on %d of %d, off %d of %d",
		hit[0], n[0], hit[1], n[1], either[0], n[0], either[1], n[1])
	switch {
	case n[0] == 0 || n[1] == 0:
		return says, fmt.Errorf("%s: not decided, an arm counted no rekey: %s", load, says)
	case either[0]*n[1] > either[1]*n[0], hit[0]*n[1] > hit[1]*n[0]:
		return says, fmt.Errorf("%s: coalescing shows a larger share of rekeys as small records in bulk: %s", load, says)
	case either[1] == n[1]:
		// The off arm hits every rekey, either way (to the server too, a
		// hit there being one either way): no share of the on arm's can be
		// above it, so a pass would say nothing.
		return says, fmt.Errorf("%s: not decided (ceiling), coalescing off hits every rekey: %s", load, says)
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
	cpuBefore, err := censordCPU(router)
	if err != nil {
		t.Fatal(err)
	}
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
	controlBefore := controlSent(t, dev)
	loader := dev.Start(t, slices.Concat([]string{"env", "LC_ALL=C", "bash", "-c", rhythmLoader, "loader",
		strconv.FormatInt(begin.UnixMicro(), 10), strconv.FormatInt(period.Microseconds(), 10),
		strconv.FormatInt(start.Add(hold).UnixMicro(), 10), target.String()}, load.args)...)
	select {
	case <-loader.Done():
	case <-time.After(hold + time.Minute):
		t.Fatalf("the load didn't end %v after the hold", time.Minute)
	}
	wrote := writtenBy(t, dev)
	control := controlSent(t, dev) - controlBefore
	cpuAfter, err := censordCPU(router)
	if err != nil {
		t.Fatal(err)
	}

	transfers, mbit := transfersIn(loader.Output())
	hs, err := handshakesIn(up.Output())
	if err != nil {
		t.Fatal(err)
	}
	sends, err := sendsIn(up.Output())
	if err != nil {
		t.Fatal(err)
	}
	tr, err := readRhythmTrace(router)
	if err != nil {
		t.Fatal(err)
	}
	r := rhythmHoldRun{load: load.name, arm: arm, rekeys: judgeHold(hs, transfers, tr), mb: float64(wrote.since(before).bytes) / 1e6, cpu: cpuAfter - cpuBefore}
	r.causes = causesOf(tr.events, sends)
	r.causes.control = control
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
	for _, x := range tr.lags {
		r.lag = max(r.lag, x.lag)
	}
	var says []string
	var off []time.Duration
	// checks are the hold's own reading failing: they end the run.
	var checks []error
	for _, k := range r.rekeys {
		near := "no small record to the server near it"
		if d, ok := nearestAfter(tr.small, k.at); ok && d <= rhythmHitWithin {
			near = fmt.Sprintf("a small record to the server %v after it", d.Round(time.Millisecond))
			off = append(off, d)
		} else if arm == "off" {
			// Each handshake has a record of its own there: one the trace
			// lacks says the log doesn't time what the censor sees.
			checks = append(checks, fmt.Errorf("the rekey device-a logged at %.1fs has no small record in the trace within %v: the rekeys aren't timed", k.at.Sub(start).Seconds(), rhythmHitWithin))
		}
		says = append(says, fmt.Sprintf("%.2fs %s, the censor's lag %v (counts %v, hit %v, either way %v, within 100 ms %v, either way %v, cut %v)",
			k.at.Sub(start).Seconds(), near, k.lag, k.counts, k.hit, k.hitEither, k.direct, k.directEither, k.cut))
	}
	stats, err := c.stats()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("TP337 %s %s: %d transfers, median %.0f Mbit/s; rekeys %s; flags %q; small records in bulk %d to the server and %d from it; to the server by cause: %d tails, %d after a handshake message, %d after a keepalive, %d lone, beside %d liveness frames written; the log leads the trace by %v; the censor's lag at most %v, its CPU %v over the hold; device-a wrote %s, on its latest link %s; the queue dropped %d → %d, the censor's socket %d → %d",
		load.name, arm, len(transfers), medianOf(mbit), strings.Join(says, ", "), r.flags, r.events, r.back,
		r.causes.tails, r.causes.handshakes, r.causes.keepalives, r.causes.lone, control, off, r.lag, r.cpu,
		wrote.since(before), wrote, c.start.QueueDropped, stats.QueueDropped, c.start.UserDropped, stats.UserDropped)
	if len(r.flags) > 0 {
		keepRhythmTrace(t, router, fmt.Sprintf("TP337-%s-%s-batch%d", load.name, arm, batch+1))
	}
	// A flag ends its link's trace; without one, the trace has what the
	// device wrote.
	if len(tr.flags) == 0 && tr.records < int(wrote.records)*99/100 {
		checks = append(checks, fmt.Errorf("the trace has %d records to the server of %d the link wrote", tr.records, wrote.records))
	}
	health := censorTrusted(c.start, stats, r.lag, len(tr.lags) > 0, tr.unframed)
	for _, err := range health {
		t.Errorf("the censor's health (the hold is run again): %v", err)
	}
	for _, err := range checks {
		t.Errorf("the check (the run ends): %v", err)
	}
	r.unhealthy = rerunFor(health, checks)
	return r
}

// rerunFor says a failed hold is run again: the censor's health failed it
// and none of the hold's checks did.
func rerunFor(health, checks []error) bool {
	return len(health) > 0 && len(checks) == 0
}

// censorTrusted is what makes a hold's censor untrustworthy: the kernel
// dropped packets on their way to it (from to to), it read a packet more
// than rhythmMaxLag late, its trace has no lag (sampled false: no TCP
// timestamps, so the bound checked nothing), or it couldn't follow a
// link's stream.
func censorTrusted(from, to censor.QueueStats, lag time.Duration, sampled bool, unframed []string) []error {
	var errs []error
	if to.QueueDropped > from.QueueDropped || to.UserDropped > from.UserDropped {
		errs = append(errs, fmt.Errorf("the kernel dropped packets on their way to the censor (queue %d → %d, socket %d → %d): what it judged is incomplete",
			from.QueueDropped, to.QueueDropped, from.UserDropped, to.UserDropped))
	}
	if lag > rhythmMaxLag {
		errs = append(errs, fmt.Errorf("the censor read a packet %v late, more than %v: its records' times are off by as much", lag, rhythmMaxLag))
	}
	if !sampled {
		errs = append(errs, fmt.Errorf("the trace has no lag: without TCP timestamps how late the censor read is unknown"))
	}
	if len(unframed) > 0 {
		errs = append(errs, fmt.Errorf("the censor couldn't frame %v: what it missed there is unknown", unframed))
	}
	return errs
}

// controlSent is how many liveness frames device-a has written.
func controlSent(t *testing.T, dev *lab.Node) uint64 {
	t.Helper()
	st, err := readStatus(dev, pollTimeout)
	if err != nil {
		t.Fatal(err)
	}
	n, ok := st.counter("path.control_sent")
	if !ok {
		t.Fatalf("device-a's status has no path.control_sent:\n%s", st.raw)
	}
	return n
}

// censordCPU is the CPU time censord has used in the router, user and
// system.
func censordCPU(router *lab.Node) (time.Duration, error) {
	out, err := execRead(router, pollTimeout, "sh", "-c",
		`for p in /proc/[0-9]*; do [ "$(cat "$p/comm" 2>/dev/null)" = censord ] && { getconf CLK_TCK; cat "$p/stat"; }; done; exit 0`)
	if err != nil {
		return 0, err
	}
	return parseCPU(out)
}

// parseCPU reads censordCPU's output: the clock's ticks a second, then a
// /proc/<pid>/stat line, whose 14th and 15th fields are utime and stime.
func parseCPU(out string) (time.Duration, error) {
	tick, stat, ok := strings.Cut(strings.TrimSpace(out), "\n")
	_, rest, ok2 := strings.Cut(stat, ") ")
	f := strings.Fields(rest)
	hz, err := strconv.Atoi(strings.TrimSpace(tick))
	if !ok || !ok2 || err != nil || hz <= 0 || len(f) < 13 || strings.Contains(rest, "\n") {
		return 0, fmt.Errorf("censord's CPU time: no single process in %q", out)
	}
	u, err1 := strconv.ParseInt(f[11], 10, 64)
	s, err2 := strconv.ParseInt(f[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, fmt.Errorf("censord's CPU time in %q: %v, %v", stat, err1, err2)
	}
	return time.Duration(u+s) * time.Second / time.Duration(hz), nil
}

// keepRhythmTrace copies the trace out of the router, gzipped, into
// THINKPOL_LAB_TRACES as name.jsonl.gz.
func keepRhythmTrace(t *testing.T, router *lab.Node, name string) {
	dir := os.Getenv("THINKPOL_LAB_TRACES")
	if dir == "" {
		t.Logf("the censor cut the hold; THINKPOL_LAB_TRACES would keep its trace")
		return
	}
	out, err := execRead(router, 5*time.Minute, "gzip", "-c", rhythmTrace)
	if err == nil {
		err = os.MkdirAll(dir, 0o755)
	}
	path := filepath.Join(dir, name+".jsonl.gz")
	if err == nil {
		err = os.WriteFile(path, []byte(out), 0o644)
	}
	if err != nil {
		t.Errorf("keeping the trace of a cut hold: %v", err)
		return
	}
	t.Logf("the trace of the cut hold is kept in %s", path)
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

// wgSend is a WireGuard message device-a logged sending: a handshake
// message (initiation or response) or a keepalive.
type wgSend struct {
	at        time.Time
	keepalive bool
}

var sendLog = regexp.MustCompile(`(?m)^.*?\btime=(\S+) .*Sending (handshake initiation|handshake response|keepalive packet).*$`)

// sendsIn reads the WireGuard messages a node logged sending.
func sendsIn(log string) ([]wgSend, error) {
	var out []wgSend
	for _, m := range sendLog.FindAllStringSubmatch(log, -1) {
		at, err := time.Parse(time.RFC3339Nano, m[1])
		if err != nil {
			return nil, err
		}
		out = append(out, wgSend{at, m[2] == "keepalive packet"})
	}
	return out, nil
}

// causesOf sorts the small records in bulk to the server by cause
// (smallCauses), but for the liveness frames written.
func causesOf(events []tracedEvent, sends []wgSend) smallCauses {
	var c smallCauses
	for _, e := range events {
		if !e.toServer {
			continue
		}
		after := func(keepalive bool) bool {
			return slices.ContainsFunc(sends, func(s wgSend) bool {
				d := e.at.Sub(s.at)
				return s.keepalive == keepalive && d >= -rhythmDirectLead && d <= rhythmDirectWithin
			})
		}
		switch {
		case e.prev == rhythmFullRecord:
			c.tails++
		case after(false):
			c.handshakes++
		case after(true):
			c.keepalives++
		default:
			c.lone++
		}
	}
	return c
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
	lags     []tracedLag
	flags    []tracedFlag
	records  int      // all records to the server
	unframed []string // flows the module or the censor gave up on
}

type tracedEvent struct {
	at       time.Time
	toServer bool
	prev     int // the size on the wire of the record before it the same way
}

// tracedLag is the most the censor read a packet of a flow late in a
// tenth of a second.
type tracedLag struct {
	at  time.Time // to 100 ms
	lag time.Duration
}

type tracedFlag struct {
	at     time.Time
	reason string
}

// readRhythmTrace reads the trace in the router: the node picks its small
// records, merging repeats to the server in one 10 ms, the most lag of each
// flow's 100 ms, and counts every record to the server, those the trace
// left out included.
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
exec awk '
function val(k,   v) {
  if (!match($0, "\"" k "\":")) return ""
  v = substr($0, RSTART + RLENGTH)
  if (substr(v, 1, 1) == "\"") { v = substr(v, 2); return substr(v, 1, index(v, "\"") - 1) }
  match(v, /^[0-9]+/)
  return substr(v, 1, RLENGTH)
}
function cut(t, n,   i) {
  i = index(t, ".")
  if (i == 0) return t
  return substr(substr(t, 1, length(t) - 1), 1, i + n) "Z"
}
function flush(f) { if (f in lm) print "lag", lb[f], lm[f], f; delete lm[f] }
{
  flow = val("flow"); end = val("end"); size = val("size") + 0; lag = val("lagMs")
  out = flow ~ /:443$/
  if (val("smallInBulk") != "") print "event", end, val("prev") + 0, flow
  if (out && size > 0 && size <= 595 && cut(end, 2) != last) { last = cut(end, 2); print "small", last, flow }
  if (out) n += (size > 0) + val("skipped")
  if (lag != "") {
    if (cut(end, 1) != lb[flow]) { flush(flow); lb[flow] = cut(end, 1) }
    if (!(flow in lm) || lag + 0 > lm[flow]) lm[flow] = lag + 0
  }
}
END { for (f in lm) print "lag", lb[f], lm[f], f; print "records", n + 0 }' "$1"`

// readLinkVerdicts reads off the verdict log what the censor did to the
// links' flows: each connection's cut (the trace lacks those of the signals
// that judge a record once it has traced it), once, not again as its other
// direction's next packet is dropped, and the streams it couldn't follow or
// lost.
func readLinkVerdicts(tr *rhythmTraced, log string) error {
	cut := map[censor.FlowKey]bool{}
	_, err := matchVerdicts(log, func(e verdictLine) bool {
		link := e.Key.Proto == censor.ProtoTCP && (e.Key.DstPort == 443 || e.Key.SrcPort == 443)
		if link && e.Event == censor.EventDecision && e.Verdict != censor.Accept && !cut[e.Key] {
			cut[e.Key], cut[e.Key.Reverse()] = true, true
			tr.flags = append(tr.flags, tracedFlag{e.Time, e.Reason})
		}
		if link && (censorLost(e) || e.Event == censor.EventTag && strings.HasSuffix(e.Reason, "stream not framed")) {
			tr.unframed = append(tr.unframed, e.Flow)
		}
		return false
	})
	return err
}

// censorLost says the entry is the censor losing a stream: its
// out-of-order buffer was full and it dropped bytes it will never read.
func censorLost(e verdictLine) bool {
	return e.Event == censor.EventIgnore && e.Reason == censor.IgnoreEvicted
}

// parsePicked reads readRhythmTrace's picked lines.
func parsePicked(out string) (rhythmTraced, error) {
	var tr rhythmTraced
	for line := range strings.Lines(out) {
		line = strings.TrimSuffix(line, "\n")
		f := strings.SplitN(line, " ", 4)
		bad := func(err error) (rhythmTraced, error) { return tr, fmt.Errorf("picked line %q: %v", line, err) }
		if f[0] == "records" && len(f) == 2 {
			n, err := strconv.Atoi(f[1])
			if err != nil {
				return bad(err)
			}
			tr.records = n
			continue
		}
		if len(f) < 3 {
			return bad(nil)
		}
		at, err := time.Parse(time.RFC3339Nano, f[1])
		if err != nil {
			return bad(err)
		}
		switch {
		case f[0] == "small":
			if strings.HasSuffix(strings.Join(f[2:], " "), ":443") {
				tr.small = append(tr.small, at)
			}
		case f[0] == "event" && len(f) == 4:
			prev, err := strconv.Atoi(f[2])
			if err != nil {
				return bad(err)
			}
			tr.events = append(tr.events, tracedEvent{at, strings.HasSuffix(f[3], ":443"), prev})
		case f[0] == "lag" && len(f) == 4:
			ms, err := strconv.Atoi(f[2])
			if err != nil {
				return bad(err)
			}
			tr.lags = append(tr.lags, tracedLag{at, time.Duration(ms) * time.Millisecond})
		default:
			return bad(nil)
		}
	}
	return tr, nil
}

// judgeHold is the handshakes after the first as rekeys: one counts if it
// falls in a transfer, from its start for rhythmLoadOn, rhythmEdge or more
// from its edges; one after a cut of the hold is hit, every way, since the
// censor saw something there (from the cut until the link's next
// connection is traced; simplest, every later rekey). The direct measure's
// window reaches past the rekey rhythmDirectWithin plus the censor's worst
// lag within rhythmHitWithin of it.
func judgeHold(hs []handshake, transfers []time.Time, tr rhythmTraced) []rekey {
	var out []rekey
	for i, h := range hs {
		if i == 0 {
			continue
		}
		k := rekey{at: h.sent}
		for _, x := range transfers {
			into := h.sent.Sub(x)
			if into < rhythmEdge || into > rhythmLoadOn-rhythmEdge {
				continue
			}
			k.counts = true
		}
		k.cut = slices.ContainsFunc(tr.flags, func(f tracedFlag) bool { return f.at.Before(h.sent) })
		for _, x := range tr.lags {
			if x.at.Sub(h.sent).Abs() <= rhythmHitWithin {
				k.lag = max(k.lag, x.lag)
			}
		}
		for _, e := range tr.events {
			if d := e.at.Sub(h.sent); d.Abs() <= rhythmHitWithin {
				k.hitEither = true
				k.hit = k.hit || e.toServer
				if d >= -rhythmDirectLead && d <= rhythmDirectWithin+k.lag {
					k.directEither = true
					k.direct = k.direct || e.toServer
				}
			}
		}
		if k.cut {
			k.hit, k.hitEither, k.direct, k.directEither = true, true, true, true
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
// the server once per 10 ms, events both ways each with the record before
// it, the most lag of each flow's 100 ms, a lag of 0 too (a line without
// one has none), and every record to the server counted, those left out of
// the trace included; records from the server and lines of no record
// aren't. The pick runs in a Linux node.
func TestRhythmPick(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the pick runs in a Linux node: its awk, sed and bash")
	}
	const trace = `{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:00.201Z","size":507,"lagMs":3}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:00.209Z","size":507,"lagMs":9}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:00.25Z","size":595,"skipped":40,"lagMs":4}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:00.3Z","size":596,"flagged":"why"}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:00.201Z","size":0,"smallInBulk":512,"prev":16406}
{"flow":"tcp 203.0.113.9:443-\u003e192.0.2.1:40000","end":"2026-12-01T10:02:01Z","size":0,"smallInBulk":512,"prev":1452}
{"flow":"tcp 203.0.113.9:443-\u003e192.0.2.1:40000","end":"2026-12-01T10:02:01Z","size":507,"skipped":9,"lagMs":120}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:02Z","size":0,"skipped":1000,"lagMs":2}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:03Z","size":0,"lagMs":0}
{"flow":"tcp 192.0.2.1:40000-\u003e203.0.113.9:443","end":"2026-12-01T10:02:04Z","size":0}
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
	slices.SortFunc(tr.lags, func(a, b tracedLag) int { return a.at.Compare(b.at) })
	if err != nil || tr.records != 1044 || !slices.Equal(tr.small, []time.Time{at(200), at(250)}) ||
		!slices.Equal(tr.events, []tracedEvent{{at(201), true, 16406}, {at(1000), false, 1452}}) ||
		!slices.Equal(tr.lags, []tracedLag{{at(200), 9 * time.Millisecond}, {at(1000), 120 * time.Millisecond}, {at(2000), 2 * time.Millisecond}, {at(3000), 0}}) {
		t.Errorf("got %+v, %v, from %q", tr, err, out)
	}
}

// TestParsePicked: the picked trace's events with the record before each,
// small records by way and time, lags, and the count of all; a line of
// another shape is an error.
func TestParsePicked(t *testing.T) {
	tr, err := parsePicked(`event 2026-12-01T10:02:00.20Z 16406 tcp 192.0.2.1:40000->203.0.113.9:443
event 2026-12-01T10:02:00Z 0 tcp 203.0.113.9:443->192.0.2.1:40000
small 2026-12-01T10:02:00.2Z tcp 192.0.2.1:40000->203.0.113.9:443
small 2026-12-01T10:02:00.3Z tcp 203.0.113.9:443->192.0.2.1:40000
lag 2026-12-01T10:02:00.2Z 35 tcp 192.0.2.1:40000->203.0.113.9:443
records 42
`)
	base := time.Date(2026, 12, 1, 10, 2, 0, 0, time.UTC)
	at := base.Add(200 * time.Millisecond)
	if err != nil || tr.records != 42 || !slices.Equal(tr.events, []tracedEvent{{at, true, 16406}, {base, false, 0}}) ||
		!slices.Equal(tr.small, []time.Time{at}) || !slices.Equal(tr.lags, []tracedLag{{at, 35 * time.Millisecond}}) {
		t.Errorf("got %+v, %v", tr, err)
	}
	for _, bad := range []string{"records \n", "records\n", "event now 1 tcp a->b\n", "event 2026-12-01T10:02:00Z x tcp a->b\n",
		"event 2026-12-01T10:02:00Z 5\n", "lag 2026-12-01T10:02:00Z x tcp a->b\n", "other 2026-12-01T10:02:00Z x\n", "{\n"} {
		if tr, err := parsePicked(bad); err == nil {
			t.Errorf("%q: %+v, want an error", bad, tr)
		}
	}
}

// TestSendsIn: the handshake messages and keepalives a node logged
// sending, nothing it received.
func TestSendsIn(t *testing.T) {
	const log = `time=2026-12-01T10:00:00.100Z level=DEBUG msg="peer(AAAA…AAAA) - Sending handshake initiation" service=thinkpol
time=2026-12-01T10:00:00.150Z level=DEBUG msg="peer(AAAA…AAAA) - Received handshake response" service=thinkpol
time=2026-12-01T10:00:00.151Z level=DEBUG msg="peer(AAAA…AAAA) - Sending keepalive packet" service=thinkpol
time=2026-12-01T10:02:00.200Z level=DEBUG msg="peer(AAAA…AAAA) - Received handshake initiation" service=thinkpol
time=2026-12-01T10:02:00.201Z level=DEBUG msg="peer(AAAA…AAAA) - Sending handshake response" service=thinkpol
`
	at := func(m, s, ms int) time.Time { return time.Date(2026, 12, 1, 10, m, s, ms*1e6, time.UTC) }
	got, err := sendsIn(log)
	if want := []wgSend{{at(0, 0, 100), false}, {at(0, 0, 151), true}, {at(2, 0, 201), false}}; err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v, want %v", got, err, want)
	}
}

// TestCausesOf: a small record in bulk to the server after a full record
// is a tail, whatever else is near; else one from 10 ms before to 100 ms
// after a handshake message, else after a keepalive; else lone; those from
// the server don't count.
func TestCausesOf(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	ms := func(n int) time.Time { return base.Add(time.Duration(n) * time.Millisecond) }
	sends := []wgSend{{ms(1000), false}, {ms(5000), true}}
	got := causesOf([]tracedEvent{
		{ms(1010), true, rhythmFullRecord},     // a tail by a handshake
		{ms(1000), true, 1452},                 // with the handshake
		{ms(1100), true, 1452},                 // 100 ms after
		{ms(1101), true, 1452},                 // 101 ms after: lone
		{ms(990), true, 1452},                  // 10 ms before: the log's lag
		{ms(989), true, 1452},                  // 11 ms before: lone
		{ms(5050), true, 1452},                 // after the keepalive
		{ms(5050), true, rhythmFullRecord - 1}, // not full: after the keepalive
		{ms(1000), false, rhythmFullRecord},    // from the server
	}, sends)
	if want := (smallCauses{tails: 1, handshakes: 3, keepalives: 2, lone: 2}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// TestParseCPU: censord's user and system time from its stat line, at the
// clock's ticks a second; no process, two, or a short line is an error.
func TestParseCPU(t *testing.T) {
	const stat = "7 (censord) S 1 7 7 0 -1 4194560 1000 0 0 0 250 130 0 0 20 0 9 0 100 1000 100 18446744073709551615\n"
	if got, err := parseCPU("100\n" + stat); err != nil || got != 3800*time.Millisecond {
		t.Errorf("got %v, %v, want 3.8s", got, err)
	}
	if got, err := parseCPU("250\n" + stat); err != nil || got != 1520*time.Millisecond {
		t.Errorf("at 250 Hz: got %v, %v, want 1.52s", got, err)
	}
	for _, bad := range []string{"", "100\n", "100\n" + stat + "100\n" + stat, "100\n7 (censord) S 1 7", "0\n" + stat, "x\n" + stat} {
		if got, err := parseCPU(bad); err == nil {
			t.Errorf("%q: %v, want an error", bad, got)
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
// transfer to 300 ms before its end; each is hit by a small record in bulk
// within a second, and directly by one from 10 ms before it to 100 ms and
// the most lag within a second of it after, whose way it went kept apart;
// one after a cut of the hold is hit every way, in a later transfer too;
// the most lag within a second of it is kept.
func TestJudgeHold(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	ms := func(n int) time.Time { return start.Add(time.Duration(n) * time.Millisecond) }
	cut := rekey{counts: true, hit: true, hitEither: true, direct: true, directEither: true, cut: true}
	for _, c := range []struct {
		name   string
		sent   time.Time
		events []tracedEvent
		flags  []tracedFlag
		lags   []tracedLag
		want   rekey
	}{
		{"in the middle", ms(1000), nil, nil, nil, rekey{counts: true}},
		{"300 ms in", ms(300), nil, nil, nil, rekey{counts: true}},
		{"299 ms in", ms(299), nil, nil, nil, rekey{}},
		{"300 ms before the end", ms(1700), nil, nil, nil, rekey{counts: true}},
		{"299 ms before the end", ms(1701), nil, nil, nil, rekey{}},
		{"in the quiet", ms(2500), nil, nil, nil, rekey{}},
		{"in the second transfer", ms(4333), nil, nil, nil, rekey{counts: true}},
		{"hit a second after", ms(1000), []tracedEvent{{ms(2000), true, 0}}, nil, nil, rekey{counts: true, hit: true, hitEither: true}},
		{"hit a second before", ms(1000), []tracedEvent{{ms(0), true, 0}}, nil, nil, rekey{counts: true, hit: true, hitEither: true}},
		{"missed by 1 ms", ms(1000), []tracedEvent{{ms(2001), true, 0}}, nil, nil, rekey{counts: true}},
		{"missed by 1 ms before", ms(1000), []tracedEvent{{ms(-1), true, 0}}, nil, nil, rekey{counts: true}},
		{"hit from the server", ms(1000), []tracedEvent{{ms(1110), false, 0}}, nil, nil, rekey{counts: true, hitEither: true}},
		{"hit both ways", ms(1000), []tracedEvent{{ms(1105), true, 0}, {ms(1110), false, 0}}, nil, nil, rekey{counts: true, hit: true, hitEither: true}},
		{"hit directly with it", ms(1000), []tracedEvent{{ms(1000), true, 0}}, nil, nil, rekey{counts: true, hit: true, hitEither: true, direct: true, directEither: true}},
		{"hit directly 100 ms after", ms(1000), []tracedEvent{{ms(1100), true, 0}}, nil, nil, rekey{counts: true, hit: true, hitEither: true, direct: true, directEither: true}},
		{"101 ms after", ms(1000), []tracedEvent{{ms(1101), true, 0}}, nil, nil, rekey{counts: true, hit: true, hitEither: true}},
		{"directly 1 ms before", ms(1000), []tracedEvent{{ms(999), true, 0}}, nil, nil, rekey{counts: true, hit: true, hitEither: true, direct: true, directEither: true}},
		{"directly from the server", ms(1000), []tracedEvent{{ms(1050), false, 0}}, nil, nil, rekey{counts: true, hitEither: true, directEither: true}},
		{"the cut it caused", ms(1000), nil, []tracedFlag{{ms(1010), "x"}}, nil, rekey{counts: true}},
		{"cut before it in the transfer", ms(1000), nil, []tracedFlag{{ms(900), "x"}}, nil, cut},
		{"cut in the transfer before", ms(4333), nil, []tracedFlag{{ms(900), "x"}}, nil, cut},
		{"cut, in the quiet", ms(2500), nil, []tracedFlag{{ms(900), "x"}}, nil, rekey{hit: true, hitEither: true, direct: true, directEither: true, cut: true}},
		{"directly 10 ms before", ms(1000), []tracedEvent{{ms(990), true, 0}}, nil, nil, rekey{counts: true, hit: true, hitEither: true, direct: true, directEither: true}},
		{"11 ms before", ms(1000), []tracedEvent{{ms(989), true, 0}}, nil, nil, rekey{counts: true, hit: true, hitEither: true}},
		{"directly 100 ms and the lag after", ms(1000), []tracedEvent{{ms(1140), true, 0}}, nil, []tracedLag{{ms(1500), 40 * time.Millisecond}},
			rekey{counts: true, hit: true, hitEither: true, direct: true, directEither: true, lag: 40 * time.Millisecond}},
		{"1 ms past the lag", ms(1000), []tracedEvent{{ms(1141), true, 0}}, nil, []tracedLag{{ms(1500), 40 * time.Millisecond}},
			rekey{counts: true, hit: true, hitEither: true, lag: 40 * time.Millisecond}},
		{"the lag near it", ms(1000), nil, nil, []tracedLag{{ms(0), 40 * time.Millisecond}, {ms(1500), 30 * time.Millisecond}, {ms(2001), 90 * time.Millisecond}, {ms(-1), 80 * time.Millisecond}},
			rekey{counts: true, lag: 40 * time.Millisecond}},
	} {
		got := judgeHold([]handshake{{sent: ms(1000)}, {sent: c.sent}}, []time.Time{ms(0), ms(3333)}, rhythmTraced{events: c.events, flags: c.flags, lags: c.lags})
		c.want.at = c.sent
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: %+v, want %+v alone", c.name, got, c.want)
		}
	}
}

// TestJudgeRekeys: the check passes while coalescing's share of hit rekeys,
// pooled over a load's runs, is at most the other arm's, to the server and
// either way; rekeys that don't count and other loads' are left out, and an
// arm without a counted rekey decides nothing, nor does an off arm that
// hits every rekey, either measure (ceiling). The direct measure judges its
// own hits alike.
func TestJudgeRekeys(t *testing.T) {
	// n rekeys counted, hit of them to the server and either of them
	// either way, and one hit that doesn't count; direct sets the direct
	// measure's hits instead.
	run := func(load, arm string, n, hit, either int, direct bool) rhythmHoldRun {
		r := rhythmHoldRun{load: load, arm: arm, rekeys: []rekey{{hit: true, hitEither: true, direct: true, directEither: true}}}
		for i := range n {
			k := rekey{counts: true, hit: i < hit, hitEither: i < either}
			if direct {
				k = rekey{counts: true, direct: i < hit, directEither: i < either}
			}
			r.rekeys = append(r.rekeys, k)
		}
		return r
	}
	for _, c := range []struct {
		name string
		runs func(direct bool) []rhythmHoldRun
		want string // in the error, "" for a pass
	}{
		{"fewer", func(d bool) []rhythmHoldRun {
			return []rhythmHoldRun{run("a", "on", 3, 0, 1, d), run("a", "off", 3, 2, 2, d)}
		}, ""},
		{"off hits every rekey", func(d bool) []rhythmHoldRun {
			return []rhythmHoldRun{run("a", "on", 3, 1, 1, d), run("a", "off", 3, 3, 3, d)}
		}, "not decided (ceiling)"},
		{"off hits every rekey either way", func(d bool) []rhythmHoldRun {
			return []rhythmHoldRun{run("a", "on", 3, 0, 1, d), run("a", "off", 3, 1, 3, d)}
		}, "not decided (ceiling)"},
		{"a larger share, off at the ceiling either way", func(d bool) []rhythmHoldRun {
			return []rhythmHoldRun{run("a", "on", 3, 2, 3, d), run("a", "off", 3, 1, 3, d)}
		}, "larger share"},
		{"as many", func(d bool) []rhythmHoldRun {
			return []rhythmHoldRun{run("a", "on", 3, 2, 2, d), run("a", "off", 3, 2, 2, d)}
		}, ""},
		{"a share, not a count", func(d bool) []rhythmHoldRun {
			return []rhythmHoldRun{run("a", "on", 3, 1, 1, d), run("a", "on", 3, 1, 1, d), run("a", "off", 3, 1, 1, d)}
		}, ""},
		{"a larger share of fewer", func(d bool) []rhythmHoldRun {
			return []rhythmHoldRun{run("a", "on", 2, 1, 1, d), run("a", "off", 3, 1, 1, d)}
		}, "larger share"},
		{"more to the server alone", func(d bool) []rhythmHoldRun {
			return []rhythmHoldRun{run("a", "on", 3, 1, 3, d), run("a", "off", 3, 0, 3, d)}
		}, "larger share"},
		{"more either way alone", func(d bool) []rhythmHoldRun {
			return []rhythmHoldRun{run("a", "on", 3, 0, 1, d), run("a", "off", 3, 0, 0, d)}
		}, "larger share"},
		{"more at another load", func(d bool) []rhythmHoldRun {
			return []rhythmHoldRun{run("a", "on", 3, 1, 1, d), run("a", "off", 3, 1, 1, d), run("b", "on", 3, 3, 3, d), run("b", "off", 3, 0, 0, d)}
		}, ""},
		{"none counted", func(d bool) []rhythmHoldRun {
			return []rhythmHoldRun{run("a", "on", 3, 0, 0, d), run("a", "off", 0, 0, 0, d)}
		}, "not decided"},
	} {
		says, err := judgeRekeys(c.runs(false), "a")
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %q, %v; want %q", c.name, says, err, c.want)
		}
		direct := judgeDirect(c.runs(true), "a")
		if pass := strings.HasPrefix(direct, "passes: "); pass != (c.want == "") || !strings.Contains(direct, c.want) {
			t.Errorf("%s, direct: %q; want %q", c.name, direct, c.want)
		}
		// Each measure reads its own hits: the other's are all misses.
		if says, err := judgeRekeys(c.runs(true), "a"); err != nil && c.want != "not decided" {
			t.Errorf("%s: the fixed rule read the direct hits: %q, %v", c.name, says, err)
		}
	}
}

// TestCensorTrusted: a hold's censor is trusted unless the kernel dropped a
// packet on its way to it, either counter, it read one over 100 ms late,
// its trace has no lag at all, or it couldn't follow a stream; counters
// that went down (a new queue) aren't drops.
func TestCensorTrusted(t *testing.T) {
	q := func(queue, user uint64) censor.QueueStats {
		return censor.QueueStats{QueueDropped: queue, UserDropped: user}
	}
	for _, c := range []struct {
		name     string
		from, to censor.QueueStats
		lag      time.Duration
		sampled  bool
		unframed []string
		want     []string
	}{
		{"none", q(3, 4), q(3, 4), 100 * time.Millisecond, true, nil, nil},
		{"the queue dropped", q(3, 4), q(4, 4), 0, true, nil, []string{"dropped"}},
		{"the socket dropped", q(3, 4), q(3, 5), 0, true, nil, []string{"dropped"}},
		{"counters down", q(3, 4), q(0, 0), 0, true, nil, nil},
		{"101 ms late", q(0, 0), q(0, 0), 101 * time.Millisecond, true, nil, []string{"late"}},
		{"no lag sampled", q(0, 0), q(0, 0), 0, false, nil, []string{"no lag"}},
		{"a stream lost", q(0, 0), q(0, 0), 0, true, []string{"tcp a->b"}, []string{"couldn't frame"}},
		{"all", q(0, 0), q(1, 1), time.Second, false, []string{"tcp a->b"}, []string{"dropped", "late", "no lag", "couldn't frame"}},
	} {
		errs := censorTrusted(c.from, c.to, c.lag, c.sampled, c.unframed)
		ok := len(errs) == len(c.want)
		for i := range errs {
			ok = ok && strings.Contains(errs[i].Error(), c.want[i])
		}
		if !ok {
			t.Errorf("%s: %v, want errors with %q", c.name, errs, c.want)
		}
	}
}

// TestRerunFor: a hold the censor's health failed is run again, unless a
// check of its own failed too; one only a check failed isn't.
func TestRerunFor(t *testing.T) {
	e := []error{fmt.Errorf("x")}
	for _, c := range []struct {
		health, checks []error
		want           bool
	}{{e, nil, true}, {e, e, false}, {nil, e, false}, {nil, nil, false}} {
		if got := rerunFor(c.health, c.checks); got != c.want {
			t.Errorf("health %v, checks %v: %v, want %v", c.health, c.checks, got, c.want)
		}
	}
}

// TestRhythmLoadsNamed: the loads a list names, in their own order; none
// listed is all; a name of no load is an error.
func TestRhythmLoadsNamed(t *testing.T) {
	names := func(ls []rhythmLoad) (out []string) {
		for _, l := range ls {
			out = append(out, l.name)
		}
		return out
	}
	for in, want := range map[string][]string{"": {"20M", "saturating"}, "20M": {"20M"}, "saturating,20M": {"20M", "saturating"}} {
		if got, err := rhythmLoadsNamed(in); err != nil || !slices.Equal(names(got), want) {
			t.Errorf("%q: %v, %v; want %v", in, names(got), err, want)
		}
	}
	for _, bad := range []string{"20m", "20M,", "20M,other"} {
		if got, err := rhythmLoadsNamed(bad); err == nil {
			t.Errorf("%q: %v, want an error", bad, names(got))
		}
	}
}
