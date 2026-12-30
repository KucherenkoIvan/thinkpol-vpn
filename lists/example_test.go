package lists_test

import (
	"crypto/sha256"
	"fmt"
	"log"
	"net/netip"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

func Example() {
	var b lists.Builder
	for _, p := range []string{"192.0.2.128/25", "192.0.2.0/25", "2001:db8::/32"} {
		if err := b.AddPrefix(netip.MustParsePrefix(p)); err != nil {
			log.Fatal(err)
		}
	}
	set, stats := b.Build()
	fmt.Println(set.Prefixes(), stats.Addresses4)
	fmt.Println(set.Contains(netip.MustParseAddr("192.0.2.77")), set.Contains(netip.MustParseAddr("198.51.100.1")))

	// The same addresses, collected another way, have the same blob.
	var other lists.Builder
	if err := other.AddRange(netip.MustParseAddr("192.0.2.0"), netip.MustParseAddr("192.0.2.255")); err != nil {
		log.Fatal(err)
	}
	decoded, err := lists.Decode(set.Blob())
	if err != nil {
		log.Fatal(err)
	}
	v4, _ := other.Build()
	other.AddSet(decoded)
	again, _ := other.Build()
	fmt.Println(sha256.Sum256(again.Blob()) == sha256.Sum256(set.Blob()))
	fmt.Println(set.Minus(v4).Prefixes())
	// Output:
	// [192.0.2.0/24 2001:db8::/32] 256
	// true false
	// true
	// [2001:db8::/32]
}

// A database that somebody downloaded, here of three lines and made up.
func ExampleBuildFile() {
	dir, err := os.MkdirTemp("", "lists")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	source := filepath.Join(dir, "countries.csv")
	csv := "192.0.2.0,192.0.2.127,NL\n192.0.2.128,192.0.2.255,NL\n198.51.100.0,198.51.100.255,SE\n"
	if err := os.WriteFile(source, []byte(csv), 0o600); err != nil {
		log.Fatal(err)
	}

	format, built, err := lists.BuildFile(source, "", []string{"nl"}, filepath.Join(dir, "out"))
	if err != nil {
		log.Fatal(err)
	}
	for _, l := range built {
		fmt.Println(l.Name, l.Set.Prefixes())
	}
	fmt.Println(format.Attribution())
	// Output:
	// nl [192.0.2.0/24]
	// IP Geolocation by DB-IP (CC BY 4.0): https://db-ip.com
}
