package localapi

import "github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"

// The route table's re-applies split by trigger and its routing events by
// kind, counted as ReappliesPrefix+<trigger> and EventsPrefix+<kind>, in
// the order the status shows them. One list for the counters, the text
// status and the lab.
const (
	ReappliesPrefix = "route_table.reapplies."
	EventsPrefix    = "route_table.events."
)

var routeTableTriggers = []struct {
	name string
	of   func(dataplane.RouteTableTriggers) uint64
}{
	{"change", func(t dataplane.RouteTableTriggers) uint64 { return t.Change }},
	{"backstop", func(t dataplane.RouteTableTriggers) uint64 { return t.Backstop }},
	{"retry", func(t dataplane.RouteTableTriggers) uint64 { return t.Retry }},
	{"resume", func(t dataplane.RouteTableTriggers) uint64 { return t.Resume }},
	{"guard", func(t dataplane.RouteTableTriggers) uint64 { return t.Guard }},
}

var routeTableEvents = []struct {
	name string
	of   func(dataplane.RouteTableEvents) uint64
}{
	{"links", func(e dataplane.RouteTableEvents) uint64 { return e.Links }},
	{"addresses", func(e dataplane.RouteTableEvents) uint64 { return e.Addresses }},
	{"routes", func(e dataplane.RouteTableEvents) uint64 { return e.Routes }},
	{"own_routes", func(e dataplane.RouteTableEvents) uint64 { return e.OwnRoutes }},
	{"rules", func(e dataplane.RouteTableEvents) uint64 { return e.Rules }},
	{"lost", func(e dataplane.RouteTableEvents) uint64 { return e.Lost }},
}

// RouteTableTriggers names the route table's re-apply triggers.
func RouteTableTriggers() []string {
	names := make([]string, len(routeTableTriggers))
	for i, t := range routeTableTriggers {
		names[i] = t.name
	}
	return names
}

// RouteTableEvents names the kinds of routing events the route table's
// watcher counts.
func RouteTableEvents() []string {
	names := make([]string, len(routeTableEvents))
	for i, e := range routeTableEvents {
		names[i] = e.name
	}
	return names
}

// routeTableSplitCounters are the route table's counters by trigger and
// by event kind, as dataPlaneCounters lists counters.
func routeTableSplitCounters() []dataPlaneCounter {
	var cs []dataPlaneCounter
	for _, t := range routeTableTriggers {
		cs = append(cs, dataPlaneCounter{ReappliesPrefix + t.name, routeTableCounter,
			func(dp *dataplane.Status) uint64 { return t.of(dp.RouteTable.ReappliesBy) }})
	}
	for _, e := range routeTableEvents {
		cs = append(cs, dataPlaneCounter{EventsPrefix + e.name, routeTableCounter,
			func(dp *dataplane.Status) uint64 { return e.of(dp.RouteTable.Events) }})
	}
	return cs
}
