package reality

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
)

// table is a peer table as reality reads it; refused says why, by short id.
type table struct {
	links    map[shortID]transport.PeerLink
	refused  map[shortID]error
	rejected []transport.PeerError
}

// newTable drops every link sharing a short id (refused ones included), not one guessed.
// The exception keeps one space's map from knocking out another's link: when they belong
// to different spaces and one of them, alone in its space, was in prev, that one stays.
func newTable(t *Transport, links []transport.PeerLink, prev map[shortID]transport.PeerLink) table {
	tab := table{links: make(map[shortID]transport.PeerLink, len(links)), refused: map[shortID]error{}}
	var order []shortID
	usable := map[shortID][]transport.PeerLink{}
	claims := map[shortID][]transport.SpaceID{} // every entry's space, refused ones too
	for _, pl := range links {
		id, err := linksettings.ParseShortID(pl.Verifier)
		if err == nil {
			err = t.CheckInbound(pl)
		}
		if err != nil {
			if len(pl.Verifier) == ShortIDSize {
				if len(claims[id]) == 0 {
					order = append(order, id)
				}
				claims[id] = append(claims[id], pl.Peer.Space)
				tab.refused[id] = err
			}
			tab.rejected = append(tab.rejected, transport.PeerError{Peer: pl.Peer, Err: err})
			continue
		}
		if len(claims[id]) == 0 {
			order = append(order, id)
		}
		claims[id] = append(claims[id], pl.Peer.Space)
		usable[id] = append(usable[id], pl)
	}
	errShared := invalid("a short id another peer link has too")
	for _, id := range order {
		group := usable[id]
		if len(group) == 1 && len(claims[id]) == 1 {
			tab.links[id] = group[0]
			continue
		}
		kept, keep := incumbent(group, claims[id], prev, id)
		for _, pl := range group {
			if keep && pl.Peer == kept.Peer {
				tab.links[id] = pl
				continue
			}
			tab.rejected = append(tab.rejected, transport.PeerError{Peer: pl.Peer, Err: errShared})
		}
		if keep {
			delete(tab.refused, id) // another space's refused entry: not this link's
		}
	}
	return tab
}

// incumbent is the link of group that was prev's and is its space's only claim on id, if
// any.
func incumbent(group []transport.PeerLink, spaces []transport.SpaceID, prev map[shortID]transport.PeerLink, id shortID) (transport.PeerLink, bool) {
	old, ok := prev[id]
	if !ok {
		return transport.PeerLink{}, false
	}
	same := 0
	for _, s := range spaces {
		if s == old.Peer.Space {
			same++
		}
	}
	if same != 1 {
		return transport.PeerLink{}, false
	}
	for _, pl := range group {
		if pl.Peer == old.Peer {
			return pl, true
		}
	}
	return transport.PeerLink{}, false
}
