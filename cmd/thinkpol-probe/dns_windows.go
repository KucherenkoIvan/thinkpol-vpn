package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/sys/windows/registry"
)

// The name rule (NRPT) sends names under probeZone, which nobody uses, to the
// probe's own name server on this machine. So the DNS client can be watched, and
// kept from that one server, while every other name resolves as before.
const (
	probeZone    = probeName + ".internal"
	nameRules    = `SYSTEM\CurrentControlSet\Services\Dnscache\Parameters\DnsPolicyConfig`
	nameRule     = nameRules + `\{7470726f-6265-4b1d-9a41-3c528e17fffd}`
	policyRules  = `SOFTWARE\Policies\Microsoft\Windows NT\DNSClient\DnsPolicyConfig`
	dnscacheKey  = `SYSTEM\CurrentControlSet\Services\Dnscache`
	probeAddress = "192.0.2.53" // what every name under probeZone resolves to
)

func addNameRule() error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, nameRule, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer func() { _ = k.Close() }()
	return errors.Join(
		k.SetDWordValue("Version", 1),
		k.SetStringsValue("Name", []string{"." + probeZone}),
		k.SetStringValue("GenericDNSServers", dnsServer.Addr().String()),
		k.SetDWordValue("ConfigOptions", 8), // use GenericDNSServers
		flushNames())
}

func removeNameRule() error {
	err := registry.DeleteKey(registry.LOCAL_MACHINE, nameRule)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return flushNames()
}

func flushNames() error { return exec.Command(systemTool("ipconfig.exe"), "/flushdns").Run() }

// serveNames answers probeAddress to every query and counts them.
func serveNames(queries *atomic.Int32) (*dns.Server, error) {
	pc, err := net.ListenPacket("udp4", dnsServer.String())
	if err != nil {
		return nil, err
	}
	s := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		queries.Add(1)
		m := new(dns.Msg).SetReply(q)
		if len(q.Question) == 1 && q.Question[0].Qtype == dns.TypeA {
			m.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET}, A: net.ParseIP(probeAddress)}}
		}
		_ = w.WriteMsg(m)
	})}
	go func() { _ = s.ActivateAndServe() }()
	return s, nil
}

func checkDNS(r *report) {
	all, err := services()
	var beside []string
	for name, s := range all {
		if s.ProcessId != 0 && s.ProcessId == all["Dnscache"].ProcessId && name != "Dnscache" {
			beside = append(beside, name)
		}
	}
	r.ask("Does the DNS client service run alone in its process?", len(beside) == 0 && all["Dnscache"].ProcessId != 0, err,
		"with it: %v; its service SID type is %s (1 unrestricted, 3 restricted)", beside, value(dnscacheKey, "ServiceSidType"))
	r.printf("Name rules (NRPT) already here: %v; set by group policy, which overrides them: %v\n", subkeys(nameRules), subkeys(policyRules))
	r.table("DNS servers", "Get-DnsClientServerAddress | Where-Object ServerAddresses | Select-Object InterfaceIndex, InterfaceAlias, AddressFamily, ServerAddresses")
	r.table("DNS over HTTPS set on an adapter", `Get-ChildItem -Recurse 'HKLM:\`+dnscacheKey+`\InterfaceSpecificParameters' -ErrorAction SilentlyContinue | Where-Object Name -like '*Doh*' | Select-Object Name`)
	checkNameRule(r)
	r.ask("Is the name rule removed?", true, removeNameRule(), "")
}

func subkeys(path string) []string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.READ)
	if err != nil {
		return nil
	}
	defer func() { _ = k.Close() }()
	names, _ := k.ReadSubKeyNames(-1)
	return names
}

func checkNameRule(r *report) {
	const (
		rule    = "Does a name rule (NRPT) written to the registry send its names to our server?"
		blocked = "Does a block on the DNS client service's identity stop its queries, and only its?"
	)
	var queries atomic.Int32
	s, err := serveNames(&queries)
	if err != nil {
		err = fmt.Errorf("the probe's name server can't listen on %v: %w", dnsServer, err)
		r.unknown(rule, err)
		r.unknown(blocked, err)
		return
	}
	defer func() { _ = s.Shutdown() }()
	if err := addNameRule(); err != nil {
		r.unknown(rule, err)
		r.unknown(blocked, err)
		return
	}
	start := time.Now()
	resolved := false
	for time.Since(start) < 20*time.Second && !resolved {
		resolved = resolves("before", 3*time.Second)
	}
	r.answer(rule, resolved, "looked for %v, %d queries came", time.Since(start), queries.Load())
	if !resolved {
		r.unknown(blocked, errors.New("the rule above doesn't work, so its queries can't be watched"))
		return
	}
	fw, err := openFirewall()
	if err == nil {
		err = fw.add(fw.dies, filter{slot: slotA, block: true, weight: 12, dnsClient: true, to: []netip.Addr{dnsServer.Addr()}})
	}
	if err != nil {
		r.unknown(blocked, err)
		return
	}
	before := queries.Load()
	through := resolves("during", 8*time.Second)
	came := queries.Load() - before
	c, err := net.Dial("udp4", dnsServer.String())
	if err == nil {
		err = query(c)
		_ = c.Close()
	}
	closeErr := fw.dies.Close()
	again := resolves("after", 8*time.Second)
	r.answer(blocked, !through && came == 0 && err == nil && again, "blocked: %d queries came, resolved %v; this program's own query meanwhile: %s; unblocked: resolved %v %s",
		came, through, text(err), again, text(closeErr))
}

// resolves looks a fresh name up as any program would, through the DNS client.
func resolves(host string, limit time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	name := fmt.Sprintf("%s-%d.%s", strings.ToLower(host), time.Now().UnixNano(), probeZone)
	got, _ := net.DefaultResolver.LookupHost(ctx, name)
	return slices.Contains(got, probeAddress)
}
