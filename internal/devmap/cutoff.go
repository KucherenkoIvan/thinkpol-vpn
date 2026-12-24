package devmap

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// mapShape is what the builder keeps of a map to compare the next one with.
// Nodes go by id.
type mapShape struct {
	Nodes map[string]nodeShape `json:"nodes"`
	Dials []string             `json:"dials"` // "<dialer> <dialed>"
	// Paths are those a map can travel over: between a device, which asks, and a
	// server, which answers.
	Paths [][]string `json:"paths"`
}

type nodeShape struct {
	Name        string     `json:"name"`
	Server      bool       `json:"server"`
	IPv4        netip.Addr `json:"ipv4"`
	IPv6        netip.Addr `json:"ipv6"`
	Endpoints   []string   `json:"endpoints,omitempty"`
	ServerNames []string   `json:"server-names,omitempty"`
}

func (p *planner) shape() *mapShape {
	m := &mapShape{Nodes: map[string]nodeShape{}}
	for i, n := range p.s.Nodes {
		ns := nodeShape{Name: n.Name, Server: n.Kind == netmap.NodeServer, IPv4: p.ipv4[i], IPv6: p.ipv6[i]}
		for _, e := range n.Endpoints {
			ns.Endpoints = append(ns.Endpoints, e.String())
		}
		if n.Reality != nil {
			ns.ServerNames = n.Reality.ServerNames
		}
		m.Nodes[p.ids[i].String()] = ns
	}
	for _, l := range p.links {
		m.Dials = append(m.Dials, p.ids[l.From].String()+" "+p.ids[l.To].String())
	}
	for _, path := range p.s.Paths {
		var ids []string
		for _, n := range path.Nodes {
			ids = append(ids, p.ids[n].String())
		}
		if m.Nodes[ids[0]].Server != m.Nodes[ids[len(ids)-1]].Server {
			m.Paths = append(m.Paths, ids)
		}
	}
	return m
}

func (m *mapShape) wellFormed() bool {
	return m == nil || !slices.ContainsFunc(m.Paths, func(p []string) bool { return len(p) < 2 })
}

func (m *mapShape) hasPath(path []string) bool {
	back := slices.Clone(path)
	slices.Reverse(back)
	return slices.ContainsFunc(m.Paths, func(p []string) bool { return slices.Equal(p, path) || slices.Equal(p, back) })
}

func (m *mapShape) hasName(name string) bool {
	for _, n := range m.Nodes {
		if n.Name == name {
			return true
		}
	}
	return false
}

// change is why a path doesn't work between nodes on two maps in a row.
type change struct{ what, instead string }

// breaks returns nil if a map can travel over m's path whichever of the two maps
// each of its nodes has.
func (m *mapShape) breaks(next *mapShape, path []string) *change {
	for _, id := range path {
		if _, ok := next.Nodes[id]; ok {
			continue
		}
		name := m.Nodes[id].Name
		if next.hasName(name) {
			return &change{name + " gets new keys", "keep its keys, or bring this map by hand"}
		}
		return &change{name + " leaves the spec", "keep it in this map beside what replaces it, remove it in the next map"}
	}
	// Nodes ask each other for maps at their IPv4 addresses in the space.
	for _, id := range []string{path[0], path[len(path)-1]} {
		if was := m.Nodes[id]; was.IPv4 != next.Nodes[id].IPv4 {
			return &change{was.Name + "'s address in the space changes", fmt.Sprintf("keep ipv4: %v for it", was.IPv4)}
		}
	}
	for i := 1; i < len(path); i++ {
		from, to := path[i-1], path[i]
		if !slices.Contains(m.Dials, from+" "+to) {
			from, to = to, from
		}
		was, now := m.Nodes[to], next.Nodes[to]
		if slices.Contains(next.Dials, to+" "+from) {
			return &change{fmt.Sprintf("%s dials %s now, not the other way round", was.Name, m.Nodes[from].Name),
				fmt.Sprintf("keep %s before %s in the spec", m.Nodes[from].Name, was.Name)}
		}
		same := slices.DeleteFunc(slices.Clone(was.Endpoints), func(e string) bool { return !slices.Contains(now.Endpoints, e) })
		if len(same) == 0 {
			return &change{was.Name + "'s address changes", "keep the old address too, remove it in the next map"}
		}
		namesFit := knowsAsked(was, now) && knowsAsked(now, was)
		works := func(e string) bool { return namesFit || !strings.HasPrefix(e, reality.Name+"://") }
		if !slices.ContainsFunc(same, works) {
			return &change{was.Name + "'s reality server name changes",
				"add the new name after the old one, put it first in the next map, remove the old one in the map after"}
		}
	}
	if !next.hasPath(path) {
		return &change{fmt.Sprintf("%s and %s have no path to each other any more", m.Nodes[path[0]].Name, m.Nodes[path[len(path)-1]].Name),
			"keep the path, and a chain that uses it if it leads to an exit, beside what replaces it, remove it in the next map"}
	}
	return nil
}

// knowsAsked: a dialer asks for the first name of its map, a listener takes any
// of its own.
func knowsAsked(dialer, listener nodeShape) bool {
	return len(dialer.ServerNames) > 0 && slices.Contains(listener.ServerNames, dialer.ServerNames[0])
}

// groups labels the nodes: those that a map can reach from each other over the
// paths have one label.
func (m *mapShape) groups(works func(path []string) bool) map[string]string {
	group := map[string]string{}
	for id := range m.Nodes {
		group[id] = id
	}
	for _, path := range m.Paths {
		a, b := group[path[0]], group[path[len(path)-1]]
		if a == b || !works(path) {
			continue
		}
		for id, g := range group {
			if g == b {
				group[id] = a
			}
		}
	}
	return group
}

type cutNode struct{ name, reason, instead string }

// cutOff returns the nodes, of those in both maps, that next would separate from
// the others: neither next nor the map after it could reach them through the
// network. Those that nothing reached before either aren't among them.
func (m *mapShape) cutOff(next *mapShape, order []string) []cutNode {
	was := m.groups(func([]string) bool { return true })
	now := m.groups(func(path []string) bool { return m.breaks(next, path) == nil })
	order = slices.DeleteFunc(slices.Clone(order), func(id string) bool { return now[id] == "" })

	size, hasServer := map[string]int{}, map[string]bool{}
	for _, id := range order {
		size[now[id]]++
		hasServer[now[id]] = hasServer[now[id]] || m.Nodes[id].Server
	}
	// Of the groups that one falls into, the largest with a server is the
	// network; the rest are cut off from it.
	network := map[string]string{}
	for _, id := range order {
		if g := now[id]; hasServer[g] && size[g] > size[network[was[id]]] {
			network[was[id]] = g
		}
	}
	var cut []cutNode
	for _, id := range order {
		alone := !slices.ContainsFunc(m.Paths, func(p []string) bool { return otherEnd(p, id) != "" })
		if alone || now[id] == network[was[id]] {
			continue
		}
		cut = append(cut, m.explain(next, now, id))
	}
	return cut
}

func (m *mapShape) explain(next *mapShape, now map[string]string, id string) cutNode {
	c := cutNode{name: m.Nodes[id].Name, reason: "it is connected only through others that this map cuts off",
		instead: "do what is said for those, and it stays connected too"}
	var servers []string
	var why *change
	for _, path := range m.Paths {
		peer := otherEnd(path, id)
		if peer == "" {
			continue
		}
		if m.Nodes[peer].Server && !slices.Contains(servers, m.Nodes[peer].Name) {
			servers = append(servers, m.Nodes[peer].Name)
		}
		if why == nil && now[peer] != now[id] {
			why = m.breaks(next, path)
		}
	}
	if why == nil {
		return c
	}
	c.reason, c.instead = why.what, why.instead
	if !m.Nodes[id].Server && len(servers) == 1 {
		c.reason = servers[0] + " is its only server, and " + c.reason
	}
	return c
}

// otherEnd is empty if id isn't an end of path.
func otherEnd(path []string, id string) string {
	switch id {
	case path[0]:
		return path[len(path)-1]
	case path[len(path)-1]:
		return path[0]
	}
	return ""
}

func cutOffError(cut []cutNode) error {
	width := 0
	for _, c := range cut {
		width = max(width, len(c.name))
	}
	var b strings.Builder
	b.WriteString("this map would cut off:\n")
	for _, c := range cut {
		fmt.Fprintf(&b, "  %-*s   %s\n", width, c.name, c.reason)
		fmt.Fprintf(&b, "  %-*s   %s\n", width, "", c.instead)
	}
	b.WriteString("no map was written; dev map build -force writes it, and they need it by hand then")
	return errors.New(b.String())
}
