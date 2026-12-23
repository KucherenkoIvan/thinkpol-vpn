package routetable

import (
	"context"
	"log/slog"
	"net/netip"
	"runtime"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
)

// ClearWith is Clear with the owner's configurator from open.
func ClearWith(open func() (netcfg.Configurator, error), g Guard) error { return clearWith(open, g) }

// Config is LayoutOf's Config.
func Config(w Want, s netcfg.Survey) netcfg.Config { return LayoutOf(runtime.GOOS, w, s).Config }

// Ahead is LayoutOf's Ahead.
func Ahead(w Want, s netcfg.Survey) int { return LayoutOf(runtime.GOOS, w, s).Ahead }

// NodeRouting is nodeRouting: a RouteScopeOverlay Want's Linux layout.
func NodeRouting(w Want, s netcfg.Survey) netcfg.Config { return nodeRouting(w, s) }

// NodeRoutes is nodeRoutes: a RouteScopeOverlay Want's macOS layout and
// the foreign routes holding node addresses.
func NodeRoutes(w Want, s netcfg.Survey) (netcfg.Config, int) { return nodeRoutes(w, s) }

// OverlayAhead is LayoutOf's OverlayAhead.
func OverlayAhead(w Want, s netcfg.Survey) int { return LayoutOf(runtime.GOOS, w, s).OverlayAhead }

// OpenWithClock is OpenWithGuard with now as the warn rate limit's clock.
func OpenWithClock(c netcfg.Configurator, g Guard, log *slog.Logger, now func() time.Time) *Enforcer {
	return openWithClock(c, g, log, now)
}

// GuardApply is e's applyGuard of w's guard.
func GuardApply(ctx context.Context, e *Enforcer, w Want) { e.applyGuard(ctx, GuardFor(w)) }

// GuardBetween is guardFor: the guard for the routes in place (held)
// and the rules (want).
func GuardBetween(held, want Want) Exempt { return guardFor(held, want) }

// IntersectUpstreams is intersectUpstreams.
func IntersectUpstreams(a, b []netip.AddrPort) []netip.AddrPort { return intersectUpstreams(a, b) }

// WarnEvery is how far apart a failure's warns are.
const WarnEvery = warnEvery

// WarnTexts is how many distinct failures one site warns a window.
const WarnTexts = warnTexts

// PauseWatching stops e's watcher, so a test drives its steps alone.
func PauseWatching(e *Enforcer) { e.pauseWatching() }

// Subscribe is e's subscribe to the routes' changes.
func Subscribe(ctx context.Context, e *Enforcer) { e.subscribe(ctx, &watches{}) }

// SubscribeGuard is e's subscribe to the guard's changes.
func SubscribeGuard(ctx context.Context, e *Enforcer) { e.subscribeGuard(ctx, &watches{}) }

// Reapply is e's re-apply of the last Want, as after a change.
func Reapply(ctx context.Context, e *Enforcer) { e.reapply(ctx, TriggerChange) }
