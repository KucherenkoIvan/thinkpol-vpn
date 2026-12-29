package main

import (
	"cmp"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"text/template"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
)

var superuser = cmp.Or(map[string]string{"windows": "an administrator"}[runtime.GOOS], "root")

// refusals are the local API's by code: the exit, and what a person reads, a text/template
// over the refusal's details. A test fails on a code with no row here.
// The lab checks how some begin: both permission refusals with "permission denied",
// service_down's with "the thinkpol service". The rest may change.
var refusals = map[string]struct {
	exit  int
	words string
}{
	localapi.PermissionDenied:      {exitNoPerm, "permission denied: the local API is for " + superuser + " and the members of its group{{with .socket}} ({{.}}){{end}}"},
	localapi.RootOnly:              {exitNoPerm, "permission denied: only " + superuser + " may do that; the members of the local API's group get the status and the controls"},
	localapi.MembershipUnknown:     {exitTempFail, "the service couldn't find out from the OS whether you're in the local API's group: try again"},
	localapi.MembershipCheckFailed: {exitFailure, "the service couldn't ask the OS whether you're in the local API's group: the OS's directory service failed, and trying again won't help until it is fixed"},
	"closed_off":                   {exitFailure, "this node runs closed off (isolation in config.json): it serves its spaces whenever it runs"},
	"not_running":                  {exitUnavailable, "the node is not running"},
	"split_tunnel_unavailable":     {exitFailure, "this space can't build that split tunnel (no chain, or no domestic list): it is kept, and enforced failing closed"},
	"split_tunnel_not_enforced":    {exitFailure, "the choice is stored, but laying it out failed before the router took it: the router keeps the split tunnel it had until a retry succeeds (see the status)"},
	"split_tunnel_incomplete":      {exitFailure, "the choice is stored and in place, but laying out the rest of it (an exit node's device or the OS routing table) failed: retrying (see the status)"},
	"unknown_split_tunnel":         {exitUsage, "no such split tunnel: space, off or domestic-direct"},
	"apps_unsupported":             {exitFailure, "only a phone can have some of its apps outside the tunnel"},
	"names_unsupported":            {exitFailure, "this computer can't route by a site's name (Linux can from 5.2 on): it takes addresses and prefixes"},
	"bad_app":                      {exitUsage, "not an app's package name, like org.example.app"},
	"dns_not_protected":            {exitFailure, "connected, but DNS is not protected: the system may resolve names outside the tunnel; the tunnel stays up{{with .causes}} ({{.}}){{end}}"},
	"start_failed":                 {exitFailure, "starting the data plane failed at step {{printf \"%q\" .step}}"},
	"kill_switch_not_enforced":     {exitFailure, "the setting is kept, but the kill switch is not enforced: {{.reason}}"},
	"unknown_mode":                 {exitUsage, "no such mode: tunnel or lan"},
	"no_exit":                      {exitFailure, "this space gives this device no way out to the internet, so its mode can't be tunnel"},
	localapi.BadAddressRule:        {exitUsage, fmt.Sprintf("not a rule for addresses: want an address or a prefix like 192.0.2.0/24 (IPv4 as IPv4), or on a phone a site like example.net, and direct, tunnel or block; at most %d", rules.MaxLocalRules)},
	"host_not_restored":            {exitFailure, "some of what the service changed on this machine couldn't be put back ({{.left}}), so it runs on, disconnected: try again"},
	"no_space":                     {exitFailure, "this machine isn't in a space yet: `thinkpol join <join link>` joins one"},
	"already_in_space": {exitFailure, "this machine is in {{with or .name .space}}the space {{.}} already: to join it anew, `thinkpol leave {{.}}` first" +
		"{{else}}that space already: `thinkpol spaces` lists its spaces{{end}}"},
	"unknown_space":     {exitUsage, "this machine has no such space: `thinkpol spaces` lists its spaces"},
	"space_unreadable":  {exitFailure, "this machine's files of that space can't be read (the service's log says why): `thinkpol leave` removes them, and a new join link brings the machine back"},
	"space_not_active":  {exitFailure, "a map of a space that this machine isn't running now: `thinkpol space <name or id>` starts it"},
	"files_elsewhere":   {exitFailure, "this service was started with -map or -no-config, so it can't go on without its space: stop it and remove its files by hand"},
	"not_joining":       {exitFailure, "this machine isn't joining a space: `thinkpol join <join link>` starts it"},
	"bad_link":          {exitUsage, "this isn't a whole join link: copy it again, from thinkpol:// to its end"},
	"nothing_asked":     {exitUsage, "-lan and -tunnel are both off: leave at least one on"},
	"bad_name":          {exitUsage, "a name has 1 to 63 lowercase letters, digits and dashes, and starts and ends with a letter or digit"},
	"config_differs":    {exitFailure, "this machine's config.json doesn't fit: the join link's transport must be in it. Change or remove " + agent.DefaultConfigPath + ", then restart the service"},
	"map_refused":       {exitFailure, "not a map this node can use: another space's, or damaged"},
	"map_not_newer":     {exitFailure, "the node has a newer map, or another one with the same version"},
	"unknown_node":      {exitUsage, "no such node in this node's map"},
	"fallback_only":     {exitFailure, "the space keeps this transport for when the others fail"},
	"unknown_exit":      {exitUsage, "the space offers this device no such exit"},
	"unknown_transport": {exitUsage, "the space has no such transport to this node"},
	localapi.ServiceDown: {exitUnavailable, "the thinkpol service is not running{{with .socket}} (nothing listens at {{.}}){{end}}: " +
		"`thinkpol start` starts it; if it doesn't stay up, " + agent.ConfigCheckHint},
	localapi.ServiceNotAnswering: {exitUnavailable, "the thinkpol service is not answering ({{.why}}): the host was read without it"},
	localapi.ServiceRestarted: {exitUnavailable, "the thinkpol service came up while diag read the host " +
		"(an agent answers at {{.socket}} now, the host read as {{.read_as}}): the snapshot may hold what it put back"},
}

type saidError struct {
	error
	text string
}

func (e saidError) Error() string { return e.text }
func (e saidError) Unwrap() error { return e.error }

// said is err with the words for the refusal in it: where an error's text has a refusal, that
// is its code.
func said(err error) error {
	r := localapi.RefusalIn(err)
	if r.Code == "" || errors.As(err, new(saidError)) {
		return err
	}
	words := "refused: " + r.Code
	if known, ok := refusals[r.Code]; ok {
		var b strings.Builder
		_ = template.Must(template.New("").Option("missingkey=zero").Parse(known.words)).Execute(&b, r.Details)
		words = b.String()
	}
	return saidError{err, strings.Replace(err.Error(), r.Code, words, 1)}
}

// codeSuffix is the refusal's code in err, " [code]", for scripts to read from stderr.
func codeSuffix(err error) string {
	if code := localapi.RefusalIn(err).Code; code != "" {
		return " [" + code + "]"
	}
	return ""
}
