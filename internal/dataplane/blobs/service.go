package blobs

import (
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const (
	MaxBlobSize = netmap.MaxBlobSize
	// MaxHeldSize bounds a device's blobs of the current map together.
	MaxHeldSize = 64 << 20
	// ServerMaxHeldSize bounds a server's: the header's whole set, held in
	// a worker's memory per space it serves.
	ServerMaxHeldSize = netmap.ServerMaxHeldSize
	// DefaultServeRate is bytes per second to all peers together.
	DefaultServeRate = 2 << 20
	// DefaultMinRate is the slowest average, in bytes per second, before a
	// transfer is given up.
	DefaultMinRate = 16 << 10
)

// Zero fields take the defaults (withDefaults).
type Limits struct {
	// MaxBlob bounds one blob, MaxHeld the current map's blobs together:
	// larger ones, and those past the bound in the map's order, are skipped.
	MaxBlob, MaxHeld int64
	// ServeRate is bytes per second to all peers together. MinRate is the
	// average rate below which a transfer is abandoned, either way.
	ServeRate, MinRate int64
	// Past either bound on the connections served at once, a request is
	// answered busy.
	MaxConns, MaxConnsPerPeer int
	// RetryMin doubles to RetryMax between rounds of fetching while a blob is
	// missing. ListenRetry is how soon a listener that couldn't open is tried
	// again.
	RetryMin, RetryMax, ListenRetry time.Duration
	// DialTimeout's default leaves room for WireGuard's handshake. IdleTimeout
	// bounds any wait for the other end during a transfer.
	DialTimeout, IdleTimeout time.Duration
}

func (l Limits) withDefaults() Limits {
	def := func(v *int64, d int64) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&l.MaxBlob, MaxBlobSize)
	def(&l.MaxHeld, MaxHeldSize)
	def(&l.ServeRate, DefaultServeRate)
	def(&l.MinRate, DefaultMinRate)
	defInt := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	defInt(&l.MaxConns, 16)
	defInt(&l.MaxConnsPerPeer, 2)
	defDur := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	defDur(&l.RetryMin, 2*time.Second)
	defDur(&l.RetryMax, time.Minute)
	defDur(&l.ListenRetry, 5*time.Second)
	defDur(&l.DialTimeout, 15*time.Second)
	defDur(&l.IdleTimeout, 30*time.Second)
	l.RetryMax = max(l.RetryMax, l.RetryMin)
	return l
}

func (l Limits) transferTimeout(n uint64, rate int64) time.Duration {
	return l.DialTimeout + time.Duration(float64(n)/float64(rate)*float64(time.Second))
}

// Store keeps the blobs a node uses (named in its section) across its restarts;
// the set a server only passes on stays in memory. The Service checks what the
// store returns before using it, and calls it from one goroutine at a time.
type Store interface {
	// Load returns nil if the store has nothing for ref.
	Load(ref netmap.BlobRef) []byte
	// Save gets only checked, named blobs.
	Save(ref netmap.BlobRef, data []byte) error
	Prune(keep []netmap.BlobRef) error
	// Index is what the store holds, as named when saved: where the
	// previous version of a list comes from after a restart.
	Index() []netmap.BlobRef
}

type Options struct {
	// Store may be nil: blobs are held in memory only.
	Store  Store
	Log    *slog.Logger
	Limits Limits
	// TakeMap gets the envelope of a map newer than the plan's that a peer
	// handed over, checked against the plan's: once per version, whatever it
	// returns. Nil: the service takes no maps.
	TakeMap func(envelope []byte) error
	// Answers are the kinds of question this node answers. One that answers for
	// blobs, a server, asks for none by itself.
	Answers []Answer
}

// Peer is a WireGuard peer, reached at its overlay addresses (tried in order).
type Peer struct {
	ID    netmap.NodeID
	Addrs []netip.Addr
	// Sleeps: it is asked for no lists and maps.
	Sleeps bool
}

type Plan struct {
	// Map is the one the node runs, which its peers may have (nil: none).
	Map *netmap.Map
	// Want is in priority order. Only blobs the header lists, with the same
	// kind and size, belong here.
	Want []netmap.BlobRef
	// Peers are in the order to try them.
	Peers []Peer
	// Local are the sources of fetches.
	Local []netip.Addr
	// Listen is empty on a node nobody asks anything: most devices.
	Listen []netip.Addr
	// KeepsMap, KeepsNews: a question for the map, or for news, is refused, as of a kind
	// the node doesn't answer.
	KeepsMap, KeepsNews bool
	// Waiting, on a node with places, is who waits there (ServerNews); its
	// channel is closed once that changes.
	Waiting func() (map[netmap.NodeID]SealedRequest, <-chan struct{})
	// Linked, unless nil, is whether any peer can be reached now. Until one can, nothing is
	// asked for again.
	Linked func() bool
	// Interface is the overlay's TUN, to which every socket is bound.
	Interface string
	// Skipped is for the log.
	Skipped []Skipped
}

type Skipped struct {
	Ref    netmap.BlobRef
	Reason string
}

// Status is counts only, nothing from the map or about peers, so it may go into
// telemetry.
type Status struct {
	// StandIns are previous versions held while their successors aren't,
	// Skipped blobs over a limit, Failed blobs the map names wrongly (they
	// match their reference but don't decode).
	Wanted, Held, StandIns, Skipped, Failed int
	// Rejected is what peers sent that didn't check, StoreRejected what the
	// store had that didn't. Abandoned counts transfers given up as too slow
	// or overtaken by a new map.
	Fetched, Loaded, Rejected, StoreRejected, Abandoned uint64
	// NotPeer counts connections from no peer, closed unanswered.
	Served, ServedBytes, NotHere, Busy, NotPeer uint64
}

// Net replaces the node's network for a service (tests and labs) with a loopback
// overlay. The zero value is the node's real network.
type Net struct {
	Listen func(addr netip.AddrPort) (net.Listener, error)
	Dial   func(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error)
}

type Service struct {
	store  Store
	limits Limits
	log    *slog.Logger
	net    Net
	rate   *limiter

	answer map[[3]byte]Answer // by kind

	// loading is held while the store is read, and taken before mu.
	loading sync.Mutex

	mu   sync.Mutex
	plan Plan
	// By overlay address, built with the plan: who may be served (admit, and
	// every chunk after).
	peerOf  map[netip.Addr]string
	gen     uint64
	want    map[[32]byte]netmap.BlobRef
	skipped int
	// held are checked blobs: the current plan's, and stand-ins (blobs no
	// longer wanted, kept until their successor is held).
	held map[[32]byte]netmap.BlobRef
	data map[[32]byte][]byte
	// failed are wanted blobs that match their reference and don't
	// decode: not fetched again for this plan.
	failed map[[32]byte]bool
	// stored are wanted blobs already looked for in the store under this
	// plan.
	stored   map[[32]byte]bool
	standIns uint64 // the generation whose stand-ins were looked for
	// cancelFetch ends the transfer under way when the plan changes.
	cancelFetch context.CancelFunc
	conns       map[string]int
	nconns      int
	maps        mapState
	st          Status
	subscribers []chan struct{}
	questions   questions
	// askAgain is closed, and replaced, at each Update and by AskAgain.
	askAgain chan struct{}
	records  records

	wakeFetch, wakeListen, wakeMaps chan struct{}

	listening atomic.Pointer[[]netip.AddrPort] // by listenLoop
}

func New(o Options) *Service {
	return NewOnNet(o, Net{})
}

// NewOnNet is New on n instead of the node's real network. n sets both functions
// or neither.
func NewOnNet(o Options, n Net) *Service {
	if (n.Listen == nil) != (n.Dial == nil) {
		panic("blobs: a Net sets both Listen and Dial, or neither")
	}
	s := &Service{
		store:  o.Store,
		limits: o.Limits.withDefaults(),
		log:    o.Log,
		net:    n,

		answer: map[[3]byte]Answer{},

		want:       map[[32]byte]netmap.BlobRef{},
		held:       map[[32]byte]netmap.BlobRef{},
		data:       map[[32]byte][]byte{},
		failed:     map[[32]byte]bool{},
		stored:     map[[32]byte]bool{},
		conns:      map[string]int{},
		questions:  questions{},
		askAgain:   make(chan struct{}),
		records:    records{changed: make(chan struct{})},
		wakeFetch:  make(chan struct{}, 1),
		wakeListen: make(chan struct{}, 1),
		wakeMaps:   make(chan struct{}, 1),
	}
	for _, a := range o.Answers {
		s.answer[a.kind] = a
	}
	s.maps.take = o.TakeMap
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	s.rate = newLimiter(s.limits.ServeRate, time.Now)
	return s
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Subscribe returns a channel of its own, signalled (coalescing) whenever what Get
// or Latest return changes, a held blob renamed by a new map included.
func (s *Service) Subscribe() <-chan struct{} {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.subscribers = append(s.subscribers, ch)
	s.mu.Unlock()
	return ch
}

func (s *Service) changedLocked() {
	for _, ch := range s.subscribers {
		signal(ch)
	}
}

func (s *Service) dropLocked(sha [32]byte) {
	delete(s.held, sha)
	delete(s.data, sha)
	s.changedLocked()
}

// Update replaces the plan. Blobs the previous plan held stay held, and served,
// until every blob of the new one is held. A transfer under way is abandoned.
func (s *Service) Update(p Plan) {
	p.Want = slices.Clone(p.Want)
	p.Peers = slices.Clone(p.Peers)
	p.Local = slices.Clone(p.Local)
	p.Listen = slices.Clone(p.Listen)
	for _, sk := range p.Skipped {
		s.log.Warn("blob left out of the plan", "blob", short(sk.Ref), "kind", sk.Ref.Kind, "name", sk.Ref.Name, "reason", sk.Reason)
	}
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		signal(s.wakeFetch)
		signal(s.wakeListen)
		signal(s.wakeMaps)
	}()
	if s.cancelFetch != nil {
		s.cancelFetch()
		s.cancelFetch = nil
	}
	s.plan = p
	s.peerOf = peersByAddr(p.Peers)
	s.gen++
	previous := s.want
	s.want = map[[32]byte]netmap.BlobRef{}
	s.failed = map[[32]byte]bool{}
	s.stored = map[[32]byte]bool{}
	s.skipped = 0
	s.wantLocked(p.Want)
	s.dropUnwantedLocked(previous)
	s.updateMapLocked()
	s.askAgainLocked()
}

// peersByAddr gives an address two peers list to the first one.
func peersByAddr(peers []Peer) map[netip.Addr]string {
	byAddr := map[netip.Addr]string{}
	for _, peer := range peers {
		for _, a := range peer.Addrs {
			if _, dup := byAddr[a.Unmap()]; !dup {
				byAddr[a.Unmap()] = peer.ID.String()
			}
		}
	}
	return byAddr
}

// wantLocked skips blobs over the limits, and gives what is held of refs their
// current kind and name.
func (s *Service) wantLocked(refs []netmap.BlobRef) {
	var total int64
	for _, ref := range refs {
		if _, dup := s.want[ref.SHA256]; dup {
			continue
		}
		size := int64(min(ref.Size, uint64(s.limits.MaxBlob)+1))
		switch {
		case size > s.limits.MaxBlob:
			s.skipped++
			s.log.Warn("blob skipped: larger than a node holds", "blob", short(ref), "kind", ref.Kind, "size", ref.Size, "limit", s.limits.MaxBlob)
			continue
		case total+size > s.limits.MaxHeld:
			s.skipped++
			s.log.Warn("blob skipped: the map's blobs together are more than this node holds", "blob", short(ref), "kind", ref.Kind, "size", ref.Size, "limit", s.limits.MaxHeld)
			continue
		}
		total += size
		s.want[ref.SHA256] = ref
		old, ok := s.held[ref.SHA256]
		switch {
		case !ok || old == ref:
		case old.Kind != ref.Kind && Check(ref, s.data[ref.SHA256]) != nil:
			// The same bytes under another kind are checked as that kind.
			s.dropLocked(ref.SHA256)
		default:
			s.held[ref.SHA256] = ref
			s.changedLocked()
		}
	}
}

// dropUnwantedLocked keeps stand-ins: a named blob while the plan wants one of its
// kind and name, an unnamed one (a server's) for one plan. previous is what the
// plan before wanted.
func (s *Service) dropUnwantedLocked(previous map[[32]byte]netmap.BlobRef) {
	for sha, ref := range s.held {
		if _, ok := s.want[sha]; ok {
			continue
		}
		_, wasWanted := previous[sha]
		if ref.Name != "" && s.wantsNameLocked(ref.Kind, ref.Name) || ref.Name == "" && wasWanted {
			continue
		}
		s.dropLocked(sha)
	}
}

func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); s.fetchLoop(ctx) }()
	go func() { defer wg.Done(); s.listenLoop(ctx) }()
	go func() { defer wg.Done(); s.mapLoop(ctx) }()
	wg.Wait()
}

// Get's caller must not modify the blob.
func (s *Service) Get(sha [32]byte) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data[sha]
	return d, ok
}

// Latest returns the blob the current plan names name, or, while that one isn't
// held yet, the one of that kind and name held before: a list in use is replaced
// only once its successor is verified.
func (s *Service) Latest(kind netmap.BlobKind, name string) (netmap.BlobRef, []byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var fallback netmap.BlobRef
	found := false
	for sha, ref := range s.held {
		if ref.Kind != kind || ref.Name != name {
			continue
		}
		if _, current := s.want[sha]; current {
			return ref, s.data[sha], true
		}
		fallback, found = ref, true
	}
	if !found {
		return netmap.BlobRef{}, nil, false
	}
	return fallback, s.data[fallback.SHA256], true
}

func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	st.Wanted, st.Skipped, st.Failed = len(s.want), s.skipped, len(s.failed)
	for sha := range s.held {
		if _, ok := s.want[sha]; ok {
			st.Held++
		} else {
			st.StandIns++
		}
	}
	return st
}

func short(ref netmap.BlobRef) string { return hex.EncodeToString(ref.SHA256[:6]) }

// missing is what the plan of generation gen still needs, in the plan's order.
// Failed blobs aren't in refs, but keep the plan incomplete.
func (s *Service) missing() (refs []netmap.BlobRef, gen uint64, complete bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	complete = len(s.failed) == 0
	for _, ref := range s.plan.Want {
		w, ok := s.want[ref.SHA256]
		if !ok || w != ref || slices.ContainsFunc(refs, func(r netmap.BlobRef) bool { return r.SHA256 == ref.SHA256 }) {
			continue
		}
		if _, held := s.held[ref.SHA256]; held || s.failed[ref.SHA256] {
			continue
		}
		refs = append(refs, ref)
		complete = false
	}
	return refs, s.gen, complete
}

func (s *Service) current(gen uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen == gen
}

// hold applies count in the same critical section: a blob Get returns is already
// counted in Status.
func (s *Service) hold(ref netmap.BlobRef, data []byte, count func(st *Status)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.want[ref.SHA256]
	if !ok || w.Kind != ref.Kind {
		return false
	}
	count(&s.st)
	s.held[ref.SHA256], s.data[ref.SHA256] = w, data
	// It replaces any stand-in of its kind and name.
	for sha, old := range s.held {
		if _, wanted := s.want[sha]; !wanted && w.Name != "" && old.Kind == w.Kind && old.Name == w.Name {
			delete(s.held, sha)
			delete(s.data, sha)
		}
	}
	s.changedLocked()
	return true
}

// holdStandIn holds nothing if the plan changed since gen, or something of that
// kind and name is held already.
func (s *Service) holdStandIn(gen uint64, ref netmap.BlobRef, data []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen || !s.wantsNameLocked(ref.Kind, ref.Name) {
		return false
	}
	if _, wanted := s.want[ref.SHA256]; wanted {
		return false // the store is asked for wanted blobs directly
	}
	for _, h := range s.held {
		if h.Kind == ref.Kind && h.Name == ref.Name {
			return false
		}
	}
	s.held[ref.SHA256], s.data[ref.SHA256] = ref, data
	s.changedLocked()
	return true
}

func (s *Service) wantsNameLocked(kind netmap.BlobKind, name string) bool {
	for _, ref := range s.want {
		if ref.Kind == kind && ref.Name == name {
			return true
		}
	}
	return false
}

// firstLook is true once per blob and plan, for the caller to ask the store.
func (s *Service) firstLook(gen uint64, ref netmap.BlobRef) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen || s.stored[ref.SHA256] {
		return false
	}
	s.stored[ref.SHA256] = true
	return true
}

func (s *Service) fail(gen uint64, ref netmap.BlobRef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen == gen {
		s.failed[ref.SHA256] = true
	}
}

// complete drops what the previous plans left, and returns what the store keeps
// (false: the plan changed meanwhile).
func (s *Service) complete(gen uint64) ([]netmap.BlobRef, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen {
		return nil, false
	}
	var keep []netmap.BlobRef
	for sha, ref := range s.held {
		if _, ok := s.want[sha]; !ok {
			s.dropLocked(sha)
		} else if ref.Name != "" {
			keep = append(keep, ref)
		}
	}
	return keep, true
}

func (s *Service) snapshot() Plan {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.plan
}

func (s *Service) count(f func(st *Status)) {
	s.mu.Lock()
	f(&s.st)
	s.mu.Unlock()
}

// fetchContext's context also ends when the plan of generation gen is replaced
// (false: it already was).
func (s *Service) fetchContext(ctx context.Context, gen uint64) (context.Context, context.CancelFunc, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen {
		return nil, nil, false
	}
	fctx, cancel := context.WithCancel(ctx)
	s.cancelFetch = cancel
	return fctx, cancel, true
}

// fetchLoop works in rounds. Rounds that leave something missing are repeated with
// backoff; a new plan starts one at once.
func (s *Service) fetchLoop(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var backoff time.Duration
	var pruned uint64 // the generation last pruned
	var linked <-chan struct{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wakeFetch:
			backoff = 0
		case <-timer.C:
			if linked = s.unlinked(); linked != nil {
				continue
			}
		case <-linked:
		}
		linked = nil
		refs, gen, _ := s.missing()
		if len(refs) > 0 {
			s.loadStandIns(gen)
		}
		for _, ref := range refs {
			if ctx.Err() != nil || !s.current(gen) {
				break
			}
			fctx, cancel, ok := s.fetchContext(ctx, gen)
			if !ok {
				break
			}
			s.obtain(fctx, gen, ref)
			cancel()
		}
		if ctx.Err() != nil {
			return
		}
		if !s.current(gen) {
			continue // the new plan's wake is pending
		}
		refs, _, complete := s.missing()
		if complete {
			timer.Stop()
			if pruned == gen {
				continue
			}
			if keep, ok := s.complete(gen); ok {
				pruned = gen
				if s.store != nil {
					if err := s.store.Prune(keep); err != nil {
						s.log.Warn("pruning stored blobs", "err", err)
					}
				}
			}
			continue
		}
		if len(refs) == 0 {
			continue // only failed blobs: nothing to retry until the map changes
		}
		backoff = min(max(2*backoff, s.limits.RetryMin), s.limits.RetryMax)
		timer.Reset(backoff)
		s.log.Debug("blobs missing, retrying", "missing", len(refs), "in", backoff)
	}
}

// unlinked is nil if a peer can be reached, else it is closed once one may be.
func (s *Service) unlinked() <-chan struct{} {
	s.mu.Lock()
	linked, again := s.plan.Linked, s.askAgain
	s.mu.Unlock()
	if linked == nil || linked() {
		return nil
	}
	return again
}

// loadStandIns runs once per plan: after a restart, the previous versions in the
// store stand in until their successors are verified.
func (s *Service) loadStandIns(gen uint64) {
	s.loading.Lock()
	defer s.loading.Unlock()
	s.mu.Lock()
	first := s.standIns != gen
	s.standIns = gen
	s.mu.Unlock()
	if !first || s.store == nil {
		return
	}
	for _, ref := range s.store.Index() {
		if ref.Name == "" || !s.current(gen) {
			continue
		}
		s.mu.Lock()
		_, wanted := s.want[ref.SHA256]
		needed := !wanted && s.wantsNameLocked(ref.Kind, ref.Name)
		s.mu.Unlock()
		if !needed {
			continue
		}
		data := s.store.Load(ref)
		if data == nil || Check(ref, data) != nil {
			continue
		}
		if s.holdStandIn(gen, ref, data) {
			s.log.Info("previous blob in use until its successor is verified", "blob", short(ref), "kind", ref.Kind, "name", ref.Name)
		}
	}
}

// LoadStored returns once what the store has of the plan is held: a node that starts lays its
// first rules out with its lists.
func (s *Service) LoadStored() {
	refs, gen, _ := s.missing()
	s.loadStandIns(gen)
	for _, ref := range refs {
		s.load(gen, ref)
	}
}

// load is false if ref is to be fetched.
func (s *Service) load(gen uint64, ref netmap.BlobRef) bool {
	s.loading.Lock()
	defer s.loading.Unlock()
	if s.store == nil || !s.firstLook(gen, ref) {
		return false
	}
	data := s.store.Load(ref)
	if data == nil {
		return false
	}
	err := Check(ref, data)
	switch {
	case err == nil:
		if s.hold(ref, data, func(st *Status) { st.Loaded++ }) {
			s.log.Debug("blob loaded", "blob", short(ref), "kind", ref.Kind, "name", ref.Name)
		}
		return true
	case errors.Is(err, ErrUndecodable):
		s.fail(gen, ref)
		s.log.Error("the map names a blob that is not a valid one of its kind", "blob", short(ref), "kind", ref.Kind, "name", ref.Name, "err", err)
		return true
	}
	s.count(func(st *Status) { st.StoreRejected++ })
	s.log.Warn("stored blob rejected: it doesn't match the map; fetching it again", "blob", short(ref), "kind", ref.Kind, "name", ref.Name)
	return false
}

func (s *Service) obtain(ctx context.Context, gen uint64, ref netmap.BlobRef) {
	if s.load(gen, ref) {
		return
	}
	p := s.snapshot()
	for _, peer := range p.Peers {
		if peer.Sleeps {
			continue
		}
		if ctx.Err() != nil || !s.current(gen) {
			return
		}
		data, err := s.fetchFrom(ctx, p, peer, ref)
		if err == nil {
			err = Check(ref, data)
		}
		switch {
		case err == nil:
			if !s.hold(ref, data, func(st *Status) { st.Fetched++ }) {
				return
			}
			// Logged only after the save returns: whoever reads the line
			// may look for the blob in the store.
			stored := false
			if s.store != nil && ref.Name != "" {
				if err := s.store.Save(ref, data); err != nil {
					s.log.Warn("storing a blob", "blob", short(ref), "kind", ref.Kind, "name", ref.Name, "err", err)
				} else {
					stored = true
				}
			}
			s.log.Info("blob fetched", "blob", short(ref), "kind", ref.Kind, "name", ref.Name, "size", ref.Size, "peer", peer.ID, "stored", stored)
			return
		case errors.Is(err, ErrUndecodable):
			s.fail(gen, ref)
			s.log.Error("the map names a blob that is not a valid one of its kind", "blob", short(ref), "kind", ref.Kind, "name", ref.Name, "err", err)
			return
		case errors.Is(err, ErrMismatch), errors.Is(err, errProtocol):
			s.count(func(st *Status) { st.Rejected++ })
			s.log.Warn("blob rejected: the peer sent something else; trying another peer", "blob", short(ref), "kind", ref.Kind, "name", ref.Name, "peer", peer.ID, "err", err)
		case errors.Is(err, errTooSlow) || ctx.Err() != nil:
			s.count(func(st *Status) { st.Abandoned++ })
			s.log.Info("blob transfer abandoned", "blob", short(ref), "peer", peer.ID, "err", err)
		default:
			s.log.Debug("blob not fetched from peer", "blob", short(ref), "peer", peer.ID, "err", err)
		}
	}
}
