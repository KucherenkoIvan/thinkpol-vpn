package redact_test

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
)

// errHostUnreach stands for the kernel's error.
var errHostUnreach = errors.New("sendto: no route to host")

// Errors in logs say what failed, never where: a *net.OpError quotes both
// ends of a socket.
func TestRedactedErrorsQuoteNoAddress(t *testing.T) {
	for _, err := range []error{
		&net.OpError{Op: "write", Net: "udp", Source: net.UDPAddrFromAddrPort(netip.MustParseAddrPort("192.168.0.113:50123")),
			Addr: net.UDPAddrFromAddrPort(netip.MustParseAddrPort("203.0.113.7:4500")), Err: errHostUnreach},
		&net.OpError{Op: "read", Net: "udp", Source: net.UDPAddrFromAddrPort(netip.MustParseAddrPort("[fe80::1%en0]:50123")),
			Addr: net.UDPAddrFromAddrPort(netip.MustParseAddrPort("[2001:db8::7]:4500")), Err: errors.New("connection refused")},
		errors.New("dial udp 2001:db8::7: no route"),
	} {
		got := redact.Error(err)
		for _, addr := range []string{"192.168.0.113", "203.0.113.7", "50123", "4500", "fe80::1", "2001:db8::7"} {
			if strings.Contains(got, addr) {
				t.Errorf("%q quotes %s", got, addr)
			}
		}
		if !strings.Contains(got, "<addr>") {
			t.Errorf("%q: nothing redacted", got)
		}
	}
	if got := redact.Error(errHostUnreach); got != errHostUnreach.Error() {
		t.Errorf("an error without an address became %q", got)
	}
}

func TestRedactLeavesNoAddressDigits(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"peer ::ffff:192.0.2.1 timed out", "peer <addr> timed out"},
		{"dial [::ffff:192.0.2.1]:80: refused", "dial <addr>: refused"},
		{"send on fe80::1%en0 failed", "send on <addr> failed"},
		{"connect [2001:db8::1]:443: timeout", "connect <addr>: timeout"},
		{"route 192.0.2.1:443 unreachable", "route <addr> unreachable"},
		{"no path to 2001:db8::1", "no path to <addr>"},
	} {
		got := redact.Error(errors.New(tc.in))
		if got != tc.want {
			t.Errorf("redact(%q) = %q, want %q", tc.in, got, tc.want)
		}
		for _, digit := range []string{"192", "0.2", "2001", "db8", "fe80", "443", "80"} {
			if strings.Contains(got, digit) {
				t.Errorf("%q still quotes %s", got, digit)
			}
		}
	}
}

func TestTextNamesNoHost(t *testing.T) {
	for in, want := range map[string]string{
		`Get "https://relay.example.net/a?b=c": EOF`:                                         `Get "https://<name>": EOF`,
		"lookup relay.example.net on 192.0.2.53:53: no such host":                            "lookup <name> on <addr>: no such host",
		"lookup relay.example.net: i/o timeout":                                              "lookup <name> i/o timeout",
		"x509: certificate is valid for a.example.net, b.example.net, not relay.example.net": "x509: certificate is <name>",
		"x509: “relay.example.net” certificate is expired":                                   "x509: <name> certificate is expired",
		"the tunnel runs": "the tunnel runs",
	} {
		if got := redact.Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
}
