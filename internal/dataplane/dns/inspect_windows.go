package dns

import (
	"context"
	"errors"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

func Inspect(context.Context) HostReport {
	return HostReport{Sources: []HostSource{
		inspectRules("name rules", nameRules),
		inspectRules("Group Policy name rules", policyNameRules),
		inspectAdapters(),
	}}
}

// inspectRules has each rule's names as Domains.
func inspectRules(name, path string) HostSource {
	src := HostSource{Name: name}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.READ)
	if errors.Is(err, registry.ErrNotExist) {
		return src
	}
	if err != nil {
		src.Unreadable = winhost.Err(`RegOpenKeyEx HKLM\`+path, err).Error()
		return src
	}
	defer func() { _ = k.Close() }()
	ids, err := k.ReadSubKeyNames(-1)
	if err != nil {
		src.Unreadable = winhost.Err(`RegEnumKeyEx HKLM\`+path, err).Error()
		return src
	}
	src.Present = true
	for _, id := range ids {
		r, err := readNameRule(path + `\` + id)
		if err != nil {
			src.Unreadable = err.Error()
			return src
		}
		src.Resolvers = append(src.Resolvers, HostResolver{Domains: r.names, Servers: strings.FieldsFunc(r.servers, func(c rune) bool { return c == ';' }),
			NodeWritten: strings.EqualFold(path+`\`+id, ownNameRule)})
	}
	return src
}

func inspectAdapters() HostSource {
	src := HostSource{Name: "network adapters"}
	all, err := winipcfg.GetAdaptersAddresses(windows.AF_UNSPEC, winipcfg.GAAFlagSkipUnicast|winipcfg.GAAFlagSkipAnycast|winipcfg.GAAFlagSkipMulticast)
	if err != nil {
		src.Unreadable = winhost.Err("GetAdaptersAddresses", err).Error()
		return src
	}
	src.Present = true
	for _, a := range all {
		if a.OperStatus != winipcfg.IfOperStatusUp || a.FirstDNSServerAddress == nil {
			continue
		}
		r := HostResolver{Interface: a.FriendlyName()}
		if s := a.DNSSuffix(); s != "" {
			r.Search = []string{s}
		}
		for d := a.FirstDNSServerAddress; d != nil; d = d.Next {
			r.Servers = append(r.Servers, d.Address.IP().String())
		}
		src.Resolvers = append(src.Resolvers, r)
	}
	return src
}
