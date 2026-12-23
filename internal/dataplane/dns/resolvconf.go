package dns

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

type SystemConfig struct {
	// Interface is the overlay TUN.
	Interface string
	Servers   []netip.Addr
	// Search are the domains short names are tried in. The OS's own are left out
	// while the node runs, so a name is never retried under a domain the rules
	// send elsewhere.
	Search []string
	// Routed are domains that aren't searched. systemd-resolved has to be told of
	// them, or another link's "~." shares their names.
	Routed []string
	// Supplemental sends the names under Search alone to Servers, beside the
	// OS's own resolvers, which keep every other name (a device in network mode,
	// beside another VPN that may own them). On Linux nothing is set without
	// systemd-resolved. Other resolvers are no Problem: they are meant to stay.
	Supplemental bool
	// Upstreams is told the resolvers the OS would use on its own whenever
	// another program changes them. It is called without the configuration's
	// lock held, from the configuration's own goroutine or from Update's caller.
	Upstreams func([]netip.Addr)
	// UpstreamsUnknown: the caller's own read of the OS's resolvers failed. The
	// first good read tells Upstreams, and until then Problem reports
	// ErrUpstreamsStale. Read when the configuration is first set.
	UpstreamsUnknown bool
	Log              *slog.Logger
}

// System's methods are safe from any goroutine.
type System interface {
	// Update leaves no moment the OS's own configuration is back. While another
	// program's write of it settles (Linux's resolv.conf), the new one waits,
	// and a failure then shows in Problem, not here.
	Update(SystemConfig) error
	// Problem says why names may still be resolved outside the node's resolver.
	// It may also report ErrUpstreamsStale, ErrNoSystemUpstream or
	// ErrNamesUnresolved, which are not unprotected.
	Problem() error
	Restore() error
}

// Deferred says s holds a configuration it hasn't applied yet (System.Update).
// Problem reports unprotected meanwhile.
func Deferred(s System) bool {
	d, ok := s.(interface{ deferred() bool })
	return ok && d.deferred()
}

// ErrUnprotected marks the Problems where the OS doesn't resolve only through
// the node's resolver.
var ErrUnprotected = errors.New("dns: names may be resolved outside the node")

// ErrUpstreamsStale: the direct upstreams are the ones read before, so
// `direct` names may not resolve, but the OS still resolves through the node:
// not unprotected. Wrap a cause in it with %v: a %w'd cause is a part of its
// own, and an untagged part is unprotected.
var ErrUpstreamsStale = errors.New("dns: the direct upstreams may be stale")

// ErrNoSystemUpstream: the resolver keeps asking the previous direct
// upstreams, which the OS no longer names. Not unprotected either.
var ErrNoSystemUpstream = errors.New("dns: the system names no resolver")

// ErrNamesUnresolved: a Supplemental configuration isn't in effect, so the
// names under Search may not resolve; no other name is touched. Not unprotected
// either.
var ErrNamesUnresolved = errors.New("dns: the space's names may not resolve")

func staleUpstreams(untold bool) error {
	if !untold {
		return nil
	}
	return fmt.Errorf("%w: no read of the system's resolvers has worked since one failed", ErrUpstreamsStale)
}

// startsUntold: the caller has no read of its own, so the first good one is
// told whatever it found.
func startsUntold(c SystemConfig) bool {
	return c.UpstreamsUnknown && c.Upstreams != nil
}

// Unprotected counts anything it doesn't know: a System that reports a problem
// it doesn't name must never read as protected. A joined problem is
// unprotected if any of its parts is, so a stale part doesn't hide an untagged
// one.
func Unprotected(problem error) bool {
	if problem == nil {
		return false
	}
	if errors.Is(problem, ErrUnprotected) {
		return true
	}
	switch e := problem.(type) {
	case interface{ Unwrap() []error }:
		parts := 0
		for _, part := range e.Unwrap() {
			if part == nil {
				continue
			}
			parts++
			if Unprotected(part) {
				return true
			}
		}
		if parts > 0 {
			return false
		}
	case interface{ Unwrap() error }:
		if inner := e.Unwrap(); inner != nil {
			return Unprotected(inner)
		}
	}
	return !errors.Is(problem, ErrUpstreamsStale) && !errors.Is(problem, ErrNoSystemUpstream) && !errors.Is(problem, ErrNamesUnresolved)
}

// NotUnprotected is the parts of problem Unprotected doesn't count. It is a
// Supplemental configuration's problem, where names resolving outside the node
// are meant and a failure to publish its resolver leaks none.
func NotUnprotected(problem error) error {
	if problem == nil {
		return nil
	}
	if j, ok := problem.(interface{ Unwrap() []error }); ok {
		var keep []error
		for _, part := range j.Unwrap() {
			if p := NotUnprotected(part); p != nil {
				keep = append(keep, p)
			}
		}
		return errors.Join(keep...)
	}
	if Unprotected(problem) {
		return nil
	}
	return problem
}

// A managed resolv.conf keeps what it replaced in comment lines, so it can be
// put back even after a crash or a reboot, with nothing kept anywhere else.
const (
	resolvConfHeader = "# thinkpol: generated while the node runs; the original below is put back when it stops."
	originalLine     = "#thinkpol-original "
	originalLink     = "#thinkpol-original-symlink "
)

type managedResolvConf struct {
	managed  bool
	original []byte
	symlink  string // the original was a symlink to this
}

func parseResolvConf(content []byte) managedResolvConf {
	if !bytes.HasPrefix(content, []byte(resolvConfHeader+"\n")) {
		return managedResolvConf{original: content}
	}
	m := managedResolvConf{managed: true}
	var orig bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(content))
	for sc.Scan() {
		line := sc.Text()
		if target, ok := strings.CutPrefix(line, originalLink); ok {
			m.symlink = target
		} else if text, ok := strings.CutPrefix(line, originalLine); ok {
			orig.WriteString(text + "\n")
		}
	}
	m.original = orig.Bytes()
	return m
}

// render leaves out the original's search domains and keeps its options.
func render(c SystemConfig, original []byte, symlink string) []byte {
	var b bytes.Buffer
	b.WriteString(resolvConfHeader + "\n")
	for _, s := range c.Servers {
		fmt.Fprintf(&b, "nameserver %s\n", s.WithZone(""))
	}
	var options []string
	for _, f := range directives(original) {
		if f[0] == "options" {
			options = append(options, f[1:]...)
		}
	}
	if len(c.Search) > 0 {
		fmt.Fprintf(&b, "search %s\n", strings.Join(c.Search, " "))
	}
	if len(options) > 0 {
		fmt.Fprintf(&b, "options %s\n", strings.Join(options, " "))
	}
	if symlink != "" {
		b.WriteString(originalLink + symlink + "\n")
	}
	sc := bufio.NewScanner(bytes.NewReader(original))
	for sc.Scan() {
		b.WriteString(originalLine + sc.Text() + "\n")
	}
	return b.Bytes()
}

func directives(content []byte) [][]string {
	var out [][]string
	sc := bufio.NewScanner(bytes.NewReader(content))
	for sc.Scan() {
		line := sc.Text()
		if i := strings.IndexAny(line, "#;"); i >= 0 {
			line = line[:i]
		}
		if f := strings.Fields(line); len(f) > 0 {
			out = append(out, f)
		}
	}
	return out
}

func nameservers(content []byte) []netip.Addr {
	var out []netip.Addr
	for _, f := range directives(content) {
		if f[0] != "nameserver" || len(f) < 2 {
			continue
		}
		if a, err := netip.ParseAddr(f[1]); err == nil {
			out = append(out, a)
		}
	}
	return out
}

// An original parsed back from the managed file always ends in a newline, one
// read from a file may not, and that is not a change.
func originalEqual(a, b []byte) bool {
	return string(originalLines(a)) == string(originalLines(b))
}

func originalLines(b []byte) []byte {
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return []byte(strings.Join(lines, "\n"))
}

func originalResolvConf(path string) ([]byte, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseResolvConf(content).original, nil
}

type resolvConf struct {
	path   string
	uplink string // systemd-resolved uplink resolv.conf for stub fallback
	timing resolvConfTiming

	mu       sync.Mutex
	cfg      SystemConfig
	original []byte // the last original seen
	seen     bool   // original is set
	err      error  // the last apply's
	// untold: the first good read is still owed (startsUntold).
	untold bool
	// owed: a change's read failed and a good read is owed; one that names no
	// server keeps the previous upstreams, as on a change.
	owed bool
	// noServer: the last good read named no server, so the previous upstreams
	// are kept.
	noServer bool
	// What the last apply left at path: any other content is another program's
	// write.
	written     []byte
	writtenInfo fs.FileInfo
	// failedWrite is the content of a rewrite in place that failed partway, nil
	// once a rewrite succeeds: path may hold part of it, cut anywhere. Meanwhile
	// no appended lines are taken, a prefix of it is the node's own
	// (ownPartial), and the original is original and originalLink, never parsed
	// from the file.
	failedWrite  []byte
	originalLink string // the symlink the original was, as last rendered
	// A field so tests can make a write fail partway.
	rewrite func(path string, f resolvConfFile, content []byte, capped bool) error
	// foreign is another program's write still settling, nil when there is none.
	// Update leaves the rewrite to the watch meanwhile.
	foreign *foreignWrite
	// Problem reports unprotected until heldUntil (resolvConfTiming.hold).
	heldUntil time.Time
	restored  bool          // Restore ran: there is no watch any more
	wake      chan struct{} // Update began a settle the watch must time
	stop      chan struct{}
	stopped   chan struct{}
}

type foreignWrite struct {
	began time.Time // when the settle began; it never runs past began+settleMax
	last  fileState // the file as last read
	// quietUntil is when the quiet timer fires, zero while it is stopped. For
	// tests.
	quietUntil time.Time
}

type resolvConfTiming struct {
	// check is the poll's period, besides the change notifications.
	check time.Duration
	// settle is how long another program's write in place must stay quiet before
	// it is read: such a writer truncates the file, then appends to it (the
	// package doc's "Linux: /etc/resolv.conf").
	settle time.Duration
	// settleMax bounds a settle from its start: a writer that never goes
	// quiet is taken back anyway.
	settleMax time.Duration
	// hold is how long Problem still reports unprotected after a take-back:
	// another program writing the file again within hold+settle is reported
	// without a gap.
	hold time.Duration
}

// The hold is twice the cap: a writer that re-asserts its file within 4.5 s of
// losing it (a settle and the hold) is reported for as long as it fights, and
// one write (a DHCP renewal) for at most the settle's cap and the hold, 6 s.
var resolvConfTimes = resolvConfTiming{check: 2 * time.Second, settle: 500 * time.Millisecond, settleMax: 2 * time.Second, hold: 4 * time.Second}

var errRestored = errors.New("dns: resolv.conf was restored")

// The first take-over reads the file as it is: with nothing written yet there
// is no telling another program's write in progress from a finished one
// (RESIDUAL-RISKS.md RR5).
func setResolvConfTimed(path, uplink string, c SystemConfig, timing resolvConfTiming) (*resolvConf, error) {
	r := &resolvConf{path: path, uplink: uplink, timing: timing, cfg: c, untold: startsUntold(c), rewrite: newRewrite,
		wake: make(chan struct{}, 1), stop: make(chan struct{}), stopped: make(chan struct{})}
	// Watched from before the take-over's read: another program's change
	// right after the take-over is seen at once, not at the poll.
	startWatch, closeWatch := watchResolvConf(r.path)
	r.mu.Lock()
	f, ferr := readResolvConfFile(r.path)
	tell, err := r.apply(f, ferr, false)
	// own keeps the take-over's own event from being signalled: that signal
	// would merge with the first rename after the start (withPending) and turn
	// its take-back at once into a settle.
	own := 0 // the take-over's own write, if it wrote (rewriteResolvConf)
	if err == nil && !bytes.Equal(r.written, f.content) {
		own = 1
	}
	if errors.Is(err, errChangedSinceRead) {
		// Settling from here, not from the watch's first pass: the caller
		// asks Problem and Deferred as soon as this returns.
		r.beginForeign(stateOf(f, ferr))
	}
	r.mu.Unlock()
	if err != nil && !errors.Is(err, errChangedSinceRead) {
		closeWatch()
		return nil, err
	}
	changes := startWatch(own)
	// inotify merges an event into the one queued just before it, so another
	// program's rename right after the take-over's own isn't counted: what is at
	// the path now says whether there was one.
	r.mu.Lock()
	now, nerr := readResolvConfFile(r.path)
	written := r.isWritten(now, nerr)
	r.mu.Unlock()
	go r.watch(tell, !written, changes, closeWatch)
	return r, nil
}

// isWritten: f is the file the last apply left, as it left it. r.mu is held.
func (r *resolvConf) isWritten(f resolvConfFile, ferr error) bool {
	return ferr == nil && f.read && bytes.Equal(f.content, r.written) &&
		f.info != nil && r.writtenInfo != nil && os.SameFile(f.info, r.writtenInfo)
}

// A variable so a test can see when the watch is set up and started.
var watchResolvConf = watchFile

// A variable so a test can write the file between the take-over's read and its
// rewrite.
var newRewrite = rewriteResolvConf

// apply writes the managed resolv.conf over f, keeping f as the original
// unless it is the node's own (left by a crash). Lines appended to the node's
// own file are another program's (an in-place writer still appending after its
// settle ended, or a hand edit) and join the original, except after a rewrite
// failed partway (failedWrite). tell, unless nil, is to be run after
// unlocking. r.mu is held.
func (r *resolvConf) apply(f resolvConfFile, ferr error, capped bool) (tell func(), err error) {
	defer func() {
		if !errors.Is(err, errChangedSinceRead) {
			r.err = err
		}
	}()
	if ferr != nil {
		return nil, ferr
	}
	m := parseResolvConf(f.content)
	symlink, read := f.symlink, f.read
	if r.failedWrite != nil {
		if m.managed || r.ownPartial(f) {
			m = managedResolvConf{managed: true, original: r.original, symlink: r.originalLink}
		}
	} else if appended, ok := bytes.CutPrefix(f.content, r.written); ok && len(r.written) > 0 && len(appended) > 0 {
		m = parseResolvConf(r.written)
		m.original = append(slices.Clip(m.original), appended...)
	}
	if m.managed {
		symlink = m.symlink
		if len(m.original) == 0 {
			// A missing and an empty original look the same in the managed file:
			// what the OS used before is unknown, not an empty answer.
			read = false
			if b, ok := r.linkedOriginal(symlink); ok {
				m.original, read = b, true
			}
		}
	}
	content := render(r.cfg, m.original, symlink)
	werr := r.rewrite(r.path, f, content, capped)
	if errors.Is(werr, errChangedSinceRead) {
		// f is stale, but at the take-over still what later changes are told
		// against, as the caller told what it read before.
		if !r.seen {
			r.original, r.seen = m.original, true
		}
		return nil, werr
	}
	tell = r.recordOriginal(m.original, read)
	r.originalLink = symlink
	if werr != nil {
		var partial partialWriteError
		if errors.As(werr, &partial) {
			r.failedWrite = content
		}
		return tell, werr
	}
	r.written, r.failedWrite = content, nil
	if bytes.Equal(content, f.content) {
		// Nothing was written (rewriteResolvConf): a stat now could find
		// another program's file renamed in since the read.
		r.writtenInfo = f.info
	} else if fi, err := os.Lstat(r.path); err == nil {
		r.writtenInfo = fi
	}
	return tell, nil
}

type resolvConfFile struct {
	info    fs.FileInfo // nil: there is no file
	content []byte
	symlink string // the file is a symlink to this
	read    bool   // content was read: the OS's own resolvers
}

// A missing file and a dangling link are no content, not an error.
func readResolvConfFile(path string) (resolvConfFile, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return resolvConfFile{}, nil
	}
	if err != nil {
		return resolvConfFile{}, err
	}
	f := resolvConfFile{info: fi}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		if f.symlink, err = os.Readlink(path); err != nil {
			return f, err
		}
		var rerr error
		if f.content, rerr = os.ReadFile(path); rerr == nil { // a dangling link is no original content
			f.read = true
		}
	case fi.Mode().IsRegular():
		if f.content, err = os.ReadFile(path); err != nil {
			return f, err
		}
		f.read = true
	default:
		return f, fmt.Errorf("dns: %s is not a file", path)
	}
	return f, nil
}

// While untold, the original may have been a dangling link whose target has
// appeared since. A target that is the node's own managed file (a link to
// itself) holds no original, and an empty one is no read: the managed file
// can't tell an empty original from a missing one, so taking it would end the
// retries for good. r.mu is held.
func (r *resolvConf) linkedOriginal(symlink string) ([]byte, bool) {
	if !r.untold || symlink == "" {
		return nil, false
	}
	target := symlink
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(r.path), target)
	}
	b, err := os.ReadFile(target)
	if err != nil || len(b) == 0 || parseResolvConf(b).managed {
		return nil, false
	}
	return b, true
}

// read says original is the OS's own resolvers, read just now. tell is nil
// when there is nothing to tell Upstreams. r.mu is held.
func (r *resolvConf) recordOriginal(original []byte, read bool) (tell func()) {
	var ups []netip.Addr
	ok := true // nothing read: no answer to lose
	if read {
		var uerr error
		ups, uerr = upstreamsFromContent(original, r.uplink, r.cfg.Servers)
		ok = uerr == nil
	}
	// Behind the stub, an unreadable or empty uplink file is a failed read:
	// while untold it clears nothing, and on a change it makes a read owed,
	// since the changed original is recorded below and no later tick sees it
	// change.
	firstGoodRead := read && ok && r.untold
	owedRead := read && ok && r.owed
	changed := r.seen && !originalEqual(r.original, original)
	switch {
	case read && ok:
		r.untold, r.owed = false, false
		r.noServer = r.cfg.Upstreams != nil && len(ups) == 0
	case read && changed && r.cfg.Upstreams != nil:
		r.owed = true
	}
	r.original, r.seen = original, true
	upstreams := r.cfg.Upstreams
	if upstreams != nil && (changed || firstGoodRead || owedRead) {
		switch {
		case len(ups) > 0:
			tell = func() { upstreams(ups) }
		case firstGoodRead:
			tell = func() { upstreams(nil) }
		case r.cfg.Log != nil && !r.untold && !r.owed:
			log := r.cfg.Log
			tell = func() { log.Warn("DNS: no upstream to ask; set one with dns.upstream in config.json") }
		}
	}
	return tell
}

// rewriteResolvConf writes only over f: when the path holds anything else by
// the time content is ready, it returns errChangedSinceRead. capped writes
// over whatever is there: a writer that writes again within every rewrite
// (faster than the new file's sync) would otherwise never be taken back.
func rewriteResolvConf(path string, f resolvConfFile, content []byte, capped bool) error {
	if string(content) == string(f.content) {
		return nil
	}
	var still func() error
	if !capped {
		still = func() error { return stillAt(path, f) }
	}
	if f.info != nil && f.info.Mode().IsRegular() {
		return writeFile(path, content, still)
	}
	return replace(path, func(tmp string) error { return writeNew(tmp, content) }, still)
}

// errChangedSinceRead: nothing was written.
var errChangedSinceRead = errors.New("dns: resolv.conf changed since it was read")

func stillAt(path string, f resolvConfFile) error {
	now, err := readResolvConfFile(path)
	if err != nil {
		return err
	}
	same := (now.info == nil) == (f.info == nil) &&
		(now.info == nil || os.SameFile(now.info, f.info)) &&
		now.symlink == f.symlink && now.read == f.read && bytes.Equal(now.content, f.content)
	if !same {
		return errChangedSinceRead
	}
	return nil
}

// watch takes the file back whenever another program writes it: a file renamed
// into the path at once, any other write once it settles (resolvConfTiming).
// changed says the file changed before changes began.
func (r *resolvConf) watch(first func(), changed bool, changes <-chan bool, closeWatch func()) {
	defer close(r.stopped)
	defer closeWatch()
	if first != nil {
		first()
	}
	poll := time.NewTicker(r.timing.check)
	defer poll.Stop()
	// quiet fires once a settling write has been quiet, or at the settle's cap.
	quiet := time.NewTimer(r.timing.settle)
	quiet.Stop()
	for ; ; changed = false {
		renamed, quietEnded := false, false
		if !changed {
			select {
			case <-r.stop:
				return
			case renamed = <-changes:
				changed = true
			case <-r.wake:
				changed = true
			case <-poll.C:
			case <-quiet.C:
				quietEnded = true
			}
		}
		// Read under r.mu: an apply on a bind mount rewrites in place, and
		// its half-written file must not look like another program's.
		r.mu.Lock()
		ev, f, ferr := readJudged(func() (resolvConfFile, error) { return readResolvConfFile(r.path) },
			event{changed: changed, renamed: renamed, quietEnded: quietEnded}, changes)
		take, capped := r.decide(f, ferr, ev, quiet)
		if !take {
			r.mu.Unlock()
			continue
		}
		foreign := r.foreign
		r.foreign = nil
		quiet.Stop()
		prev := r.err
		tell, err := r.apply(f, ferr, capped)
		if errors.Is(err, errChangedSinceRead) {
			// A write that may still be going on: judged at the next wake (its
			// close's change event, or the poll), not retried at once.
			if r.foreign = foreign; r.foreign == nil {
				r.beginForeign(stateOf(f, ferr))
			}
			r.foreign.quietUntil = time.Time{} // quiet was stopped above
			r.mu.Unlock()
			continue
		}
		log := r.cfg.Log
		r.mu.Unlock()
		if err != nil && log != nil && (prev == nil || prev.Error() != err.Error()) {
			log.Error("DNS: taking back resolv.conf failed: names may be resolved outside the node", "path", r.path, "err", err)
		}
		if tell != nil {
			tell()
		}
	}
}

type event struct {
	changed    bool // a change event, or Update's wake
	renamed    bool // the change events were renames into the path only
	quietEnded bool // the quiet timer fired
}

// A signal left pending past maxRereads wakes the watch again, with the lock
// let go.
const maxRereads = 8

// readJudged reads the file again after each change signal it takes, so every
// signal the decision absorbs came before the read it judges. A rename's event
// covers only the changes so far: a write into the renamed file that closed
// meanwhile makes the file read not the renamed one.
func readJudged(read func() (resolvConfFile, error), ev event, changes <-chan bool) (event, resolvConfFile, error) {
	f, ferr := read()
	for range maxRereads {
		next, took := withPending(ev, changes)
		if !took {
			break
		}
		ev = next
		f, ferr = read()
	}
	return ev, f, ferr
}

// A merged event is a rename only if every change was.
func withPending(ev event, changes <-chan bool) (event, bool) {
	select {
	case renamed := <-changes:
		ev.renamed = renamed && (ev.renamed || !ev.changed)
		ev.changed = true
		return ev, true
	default:
	}
	return ev, false
}

// decide starts or moves the quiet timer of a write still settling. capped is
// rewriteResolvConf's. r.mu is held.
func (r *resolvConf) decide(f resolvConfFile, ferr error, ev event, quiet *time.Timer) (take, capped bool) {
	now := stateOf(f, ferr)
	switch kind := r.classify(f, ferr, ev.renamed); {
	case kind == ownFile:
		// Applied again all the same: a settle that ends this way may have held an
		// Update's configuration, and a read may be owed. After a rewrite failed
		// partway, the change events are its own: it is retried on the poll, or
		// one that keeps failing would retry as fast as its own events come.
		return r.failedWrite == nil || !ev.changed, false
	case kind == wholeWrite:
		// Two programs fighting over the file by rename: each take-back's check
		// would find a newer rename, and never write.
		capped = r.foreign != nil && time.Since(r.foreign.began) >= r.timing.settleMax
	case r.foreign == nil: // a write begins
		r.beginForeign(now)
		r.restartQuiet(quiet)
		if log := r.cfg.Log; log != nil {
			log.Debug("DNS: another program is writing resolv.conf; taking it back once the write settles", "path", r.path)
		}
		return false, false
	case time.Since(r.foreign.began) >= r.timing.settleMax: // past the cap
		capped = true
	case ev.changed || now != r.foreign.last: // still being written
		r.foreign.last = now
		r.restartQuiet(quiet)
		return false, false
	case !ev.quietEnded: // a poll during a quiet settle
		return false, false
	default: // settled
	}
	r.heldUntil = time.Now().Add(r.timing.hold)
	return true, capped
}

// r.mu is held.
func (r *resolvConf) beginForeign(now fileState) {
	r.foreign = &foreignWrite{began: time.Now(), last: now}
}

type fileKind int

const (
	// ownFile is what the node last wrote, or part of a failed rewrite of its
	// own (ownPartial).
	ownFile fileKind = iota
	// wholeWrite is another program's file, complete: one renamed into the path,
	// or one that can't be read, which gives nothing to wait for.
	wholeWrite
	// inPlaceWrite may still be going on: into the file the node wrote, or into
	// a file created at the path (its event comes at the open, before its first
	// write), or one whose kind can't be told (the poll and Update have no
	// event).
	inPlaceWrite
)

// renamed says the change events since the last read were renames into the
// path only. On a bind mount every write is in place, so every write there
// settles. r.mu is held.
func (r *resolvConf) classify(f resolvConfFile, ferr error, renamed bool) fileKind {
	switch {
	case ferr != nil:
		return wholeWrite
	case f.read && r.written != nil && bytes.Equal(f.content, r.written), r.ownPartial(f):
		return ownFile
	case renamed && f.info != nil && r.writtenInfo != nil && !os.SameFile(f.info, r.writtenInfo):
		return wholeWrite
	}
	return inPlaceWrite
}

// ownPartial: f may be what a rewrite in place that failed partway left, empty
// included. r.mu is held.
func (r *resolvConf) ownPartial(f resolvConfFile) bool {
	return r.failedWrite != nil && f.read && f.symlink == "" && bytes.HasPrefix(r.failedWrite, f.content)
}

// r.mu is held.
func (r *resolvConf) restartQuiet(quiet *time.Timer) {
	d := r.quietFor()
	r.foreign.quietUntil = time.Now().Add(d)
	quiet.Reset(d)
}

// r.mu is held.
func (r *resolvConf) quietFor() time.Duration {
	return max(0, min(r.timing.settle, time.Until(r.foreign.began.Add(r.timing.settleMax))))
}

// fileState is compared to tell whether a write settled.
type fileState struct {
	exists  bool
	mode    fs.FileMode // the type bits
	symlink string
	read    bool
	content string
	err     string
}

func stateOf(f resolvConfFile, err error) fileState {
	if err != nil {
		return fileState{err: err.Error()}
	}
	if f.info == nil {
		return fileState{}
	}
	return fileState{exists: true, mode: f.info.Mode().Type(), symlink: f.symlink, read: f.read, content: string(f.content)}
}

// Update leaves c to the watch while another program may be writing the file.
func (r *resolvConf) Update(c SystemConfig) error {
	r.mu.Lock()
	if r.restored {
		r.mu.Unlock()
		return errRestored
	}
	r.cfg = c
	f, ferr := readResolvConfFile(r.path)
	if r.foreign == nil && r.classify(f, ferr, false) == inPlaceWrite {
		r.leaveToWatch(f, ferr)
	}
	if r.foreign != nil {
		r.mu.Unlock()
		return nil
	}
	tell, err := r.apply(f, ferr, false)
	if errors.Is(err, errChangedSinceRead) {
		r.leaveToWatch(f, ferr)
		err = nil
	}
	r.mu.Unlock()
	if tell != nil {
		tell()
	}
	return err
}

// The watch applies the configuration once the write settles. r.mu is held.
func (r *resolvConf) leaveToWatch(f resolvConfFile, ferr error) {
	r.beginForeign(stateOf(f, ferr))
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *resolvConf) deferred() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.foreign != nil
}

func (r *resolvConf) Problem() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var errs []error
	if r.err != nil {
		errs = append(errs, unprotected("rewriting "+r.path+" failed", fmt.Errorf("rewriting %s: %w", r.path, r.err)))
	}
	switch {
	case r.foreign != nil:
		errs = append(errs, unprotected("another program's "+r.path+" is taken back once its write settles",
			fmt.Errorf("another program's file has been at %s for %v", r.path, time.Since(r.foreign.began).Round(time.Millisecond))))
	case time.Now().Before(r.heldUntil):
		errs = append(errs, unprotected("another program wrote "+r.path+" moments ago; taken back, it may write it again",
			fmt.Errorf("another program wrote %s %v ago", r.path, (r.timing.hold-time.Until(r.heldUntil)).Round(time.Millisecond))))
	}
	if err := staleUpstreams(r.untold || r.owed); err != nil {
		errs = append(errs, err)
	}
	if r.noServer && r.cfg.Upstreams != nil {
		errs = append(errs, fmt.Errorf("%w: the last read of %s named none", ErrNoSystemUpstream, r.path))
	}
	return errors.Join(errs...)
}

// Restore leaves alone a resolv.conf another program wrote before Restore read
// it; one written between that read and the rename is renamed over
// (RESIDUAL-RISKS.md RR5). After a rewrite in place failed partway, the
// original in the file may be cut short: the one held in memory is put back
// instead.
func (r *resolvConf) Restore() error {
	select {
	case <-r.stop:
		return nil
	default:
	}
	close(r.stop)
	<-r.stopped
	r.mu.Lock()
	defer r.mu.Unlock()
	r.restored = true
	if r.failedWrite != nil {
		f, err := readResolvConfFile(r.path)
		if err == nil && (r.ownPartial(f) || parseResolvConf(f.content).managed) {
			return putBackOriginal(r.path, r.original, r.originalLink)
		}
	}
	return restoreResolvConf(r.path)
}

// restoreResolvConf leaves a file the node doesn't manage alone.
func restoreResolvConf(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !fi.Mode().IsRegular() {
		return err
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	m := parseResolvConf(content)
	if !m.managed {
		return nil
	}
	return putBackOriginal(path, m.original, m.symlink)
}

func putBackOriginal(path string, original []byte, symlink string) error {
	if symlink != "" {
		return replace(path, func(tmp string) error { return os.Symlink(symlink, tmp) }, nil)
	}
	return writeFile(path, original, nil)
}

// writeFile replaces the file atomically. One that can't be renamed over (a
// bind mount, as /etc/resolv.conf often is in containers: EBUSY, EXDEV) is
// rewritten in place, without asking still again.
func writeFile(path string, content []byte, still func() error) error {
	err := replace(path, func(tmp string) error { return writeNew(tmp, content) }, still)
	if errors.Is(err, syscall.EBUSY) || errors.Is(err, syscall.EXDEV) {
		return writeInPlace(path, content)
	}
	return err
}

func writeNew(path string, content []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func writeInPlace(path string, content []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return partialWriteError{err}
	}
	return nil
}

// partialWriteError is a rewrite in place that failed after it truncated
// the file. Any other failed rewrite left the path as it was.
type partialWriteError struct{ err error }

func (e partialWriteError) Error() string { return e.err.Error() }
func (e partialWriteError) Unwrap() error { return e.err }

// still, unless nil, is asked right before the rename: its error leaves the
// path alone. Asked any earlier, it would leave the new file's sync
// (milliseconds on a disk, longer under load) between its answer and the
// rename.
func replace(path string, create func(tmp string) error, still func() error) error {
	dir := filepath.Dir(path)
	tmp := filepath.Join(dir, "."+filepath.Base(path)+".thinkpol")
	_ = os.Remove(tmp)
	if err := create(tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if still != nil {
		if err := still(); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// resolvedStubs are systemd-resolved's local stub listeners.
var resolvedStubs = []netip.Addr{netip.MustParseAddr("127.0.0.53"), netip.MustParseAddr("127.0.0.54")}

func onlyStubs(servers []netip.Addr) bool {
	return len(servers) > 0 && !slices.ContainsFunc(servers, func(a netip.Addr) bool { return !slices.Contains(resolvedStubs, a) })
}

// An empty uplink is an error: it can't be told from a half-written file, and
// resolved's own writer writes its header comment even with no servers.
func readUplink(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("dns: reading resolved's uplink %s: %w", path, err)
	}
	if len(b) == 0 {
		return nil, fmt.Errorf("dns: resolved's uplink %s is empty", path)
	}
	return b, nil
}

// Behind resolved's stub the uplink file decides: a failed read of it is an
// error, not an empty answer.
func upstreamsFromContent(content []byte, uplink string, exclude []netip.Addr) ([]netip.Addr, error) {
	servers := nameservers(content)
	if onlyStubs(servers) {
		b, err := readUplink(uplink)
		if err != nil {
			return nil, err
		}
		servers = nameservers(b)
	}
	return slices.DeleteFunc(servers, func(a netip.Addr) bool {
		return slices.Contains(exclude, a) || slices.Contains(resolvedStubs, a)
	}), nil
}

// upstreamsFrom reads etc as it was before the node managed it. It never
// returns the stub or exclude.
func upstreamsFrom(etc, uplink string, exclude []netip.Addr) ([]netip.Addr, error) {
	content, err := originalResolvConf(etc)
	if err != nil {
		return nil, err
	}
	return upstreamsFromContent(content, uplink, exclude)
}
