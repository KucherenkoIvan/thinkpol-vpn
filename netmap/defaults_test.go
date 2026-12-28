package netmap

import (
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"
)

// Each default is there or not on its own, an "off" and a zero included.
func TestDefaultsComeThrough(t *testing.T) {
	for name, d := range map[string]Defaults{
		"none": {},
		"all": {
			KillSwitch: new(true), AllowLocalNetwork: new(true), ConnectOnBoot: new(true), SplitTunnel: SplitTunnelDomesticDirect, Apps: []string{"org.example.mail", "org.example.app_2"},
			DNSUpstreams:   []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53"), netip.MustParseAddrPort("[2001:db8::53]:5353")},
			RedialInterval: new(1500 * time.Millisecond), SuspendIdleLinks: new(true),
			Links: map[string]LinkTiming{
				"udp":     {WakeupLimit: new(8 * time.Second), IdleCheck: &IdleCheck{5 * time.Second, 10 * time.Minute}},
				"reality": {WakeupLimit: new(time.Duration(0))},
				"pigeon":  {IdleCheck: &IdleCheck{time.Minute, time.Minute}},
			},
		},
		"off and zero": {KillSwitch: new(false), AllowLocalNetwork: new(false), ConnectOnBoot: new(false), RedialInterval: new(time.Duration(0)), SuspendIdleLinks: new(false)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, 1, 1)
			f.contents.Recipients[1].Section.Node.Defaults = d
			got, err := f.verify(t, f.build(t)).Open(f.keys[1])
			if err != nil || !reflect.DeepEqual(got.Node.Defaults, d) {
				t.Errorf("%+v, %v, want %+v", got.Node.Defaults, err, d)
			}
		})
	}
}

// A value no node can use never gets into a map, and in one that has it costs the node
// that value alone.
func TestDefaultsNoNodeCanUse(t *testing.T) {
	addr := netip.MustParseAddrPort
	for name, tc := range map[string]struct {
		bad  Defaults
		keys []string
	}{
		"split tunnel":           {Defaults{SplitTunnel: "everything"}, []string{"split_tunnel"}},
		"app":                    {Defaults{Apps: []string{"org.example.mail", "mail"}}, []string{"apps"}},
		"no address":             {Defaults{DNSUpstreams: []netip.AddrPort{addr("192.0.2.53:53"), {}}}, []string{"dns.upstream"}},
		"no port":                {Defaults{DNSUpstreams: []netip.AddrPort{addr("192.0.2.53:0")}}, []string{"dns.upstream"}},
		"redial interval":        {Defaults{RedialInterval: new(time.Hour + time.Millisecond)}, []string{"link_redial_interval_ms"}},
		"wakeup limit":           {Defaults{Links: map[string]LinkTiming{"udp": {WakeupLimit: new(31 * time.Second)}}}, []string{"transports.udp.wakeup_limit_seconds"}},
		"idle check too often":   {Defaults{Links: map[string]LinkTiming{"udp": {IdleCheck: &IdleCheck{4 * time.Second, time.Minute}}}}, []string{"transports.udp.idle_check"}},
		"idle check too seldom":  {Defaults{Links: map[string]LinkTiming{"udp": {IdleCheck: &IdleCheck{time.Minute, 601 * time.Second}}}}, []string{"transports.udp.idle_check"}},
		"idle check, min on top": {Defaults{Links: map[string]LinkTiming{"udp": {IdleCheck: &IdleCheck{time.Minute, 30 * time.Second}}}}, []string{"transports.udp.idle_check"}},
		"transport":              {Defaults{Links: map[string]LinkTiming{"Ärger": {}}}, []string{"transports.Ärger"}},
		"two of them": {Defaults{SplitTunnel: "x", Links: map[string]LinkTiming{"udp": {WakeupLimit: new(time.Minute), IdleCheck: &IdleCheck{}}}},
			[]string{"split_tunnel", "transports.udp.wakeup_limit_seconds", "transports.udp.idle_check"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, 1, 1)
			env := f.build(t)
			h := f.verify(t, env).Header()
			section := f.contents.Recipients[1].Section
			section.Node.Defaults = tc.bad
			section.Node.Defaults.KillSwitch = new(true)

			crafted := seal(t, f.keys[1].Public(), pad(marshal(t, sectionToProto(&section, &h)), minSectionSize))
			got, err := f.replaceSections(t, env, f.keys[1], crafted).Open(f.keys[1])
			if err != nil {
				t.Fatalf("the reader refused the map: %v", err)
			}
			d, keys := got.Node.Defaults.Usable()
			if !slices.Equal(keys, tc.keys) || d.KillSwitch == nil || !*d.KillSwitch {
				t.Errorf("left out %v, kill switch %v, want %v and on", keys, d.KillSwitch, tc.keys)
			}
			if _, again := d.Usable(); again != nil {
				t.Errorf("%v left in", again)
			}

			f.contents.Recipients[1].Section = section
			if _, err := Build(f.signing, f.contents); err == nil {
				t.Error("Build let it in")
			}
		})
	}
}
