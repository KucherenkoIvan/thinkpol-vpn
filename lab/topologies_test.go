//go:build lab

package lab_test

import "github.com/KucherenkoIvan/thinkpol-vpn/lab"

// Topologies several tests use.
var (
	// The single-tunnel tests.
	tunnelTopology = lab.Standard().Only(lab.Router, lab.DeviceA, lab.Server1)
	// Two devices, one server: the smallest space and the local API.
	twoDeviceTopology = lab.Standard().Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1)
	// Two devices, one server and the internet: DNS and a second agent.
	internetTopology = lab.Standard().Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Internet)
	// A domestic site (internet) and a foreign one (abroad), and a second
	// gateway for the devices (router-2, idle in the IPv6 leak test): the
	// route table's tests.
	abroadTopology = lab.Standard().With(
		lab.NodeSpec{Name: abroad, Networks: []string{lab.NetServers}, Gateway: lab.Router},
		lab.NodeSpec{Name: router2, Networks: []string{lab.NetDevices, lab.NetServers}, Forward: true},
	).Only(lab.Router, router2, lab.DeviceA, lab.Server1, lab.Internet, abroad)
	// The tests with a camouflage site.
	camouflageTopology = lab.Upstream().Only(lab.Router, lab.DeviceA, lab.Server1, lab.Camouflage)
)
