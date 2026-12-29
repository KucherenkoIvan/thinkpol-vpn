package android

import (
	"testing"
)

// Whoever sends to the phone itself through the TUN doesn't get at what only the phone's own
// apps may reach, and a VPN's connections end with it.
func TestDirectAtTheTUN(t *testing.T) {
	p, _ := newPhone(t)
	d := openTUN(t, p)
	got := reads(t, d)
	phone := newFakeTUN(t)
	made := madeOf(t, phone, "0.0.0.0/0")
	d.swap(made)
	for _, to := range []string{"127.0.0.1:9", "0.0.0.0:9", "224.0.0.1:9", "169.254.0.1:9"} {
		if _, err := phone.phone.Write(datagram("100.64.0.7:40000", to)); err != nil {
			t.Fatal(err)
		}
		next(t, got)
	}
	d.swap(madeOf(t, newFakeTUN(t), "0.0.0.0/0"))
	if made.direct.Take(datagram("100.64.0.7:40000", "192.0.2.1:9")) {
		t.Error("a packet of the VPN before goes direct")
	}
}
