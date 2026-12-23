package netcfg

// Inspect lists the routes on thinkpol's adapter that Windows didn't make
// itself: they are the route table's. Windows has no policy rules.
func Inspect() Inspection {
	c := newWindows(OwnerRouteTable, osKernel{}, nil)
	v, err := c.view()
	if err != nil {
		return Inspection{RoutesUnreadable: err.Error()}
	}
	return Inspection{Routes: c.hostRoutes(v)}
}
