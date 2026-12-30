package keyfile_test

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
)

// The keys of two new nodes, and one of them read back.
func ExampleGenerateNodes() {
	dir, err := os.MkdirTemp("", "keys")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	made, err := keyfile.GenerateNodes(dir, []string{"laptop", "server"})
	if err != nil {
		log.Fatal(err)
	}

	path := filepath.Join(dir, keyfile.NodeKeyFile("laptop"))
	text, err := os.ReadFile(path)
	if err != nil {
		log.Fatal(err)
	}
	read, err := keyfile.ParseNodeKeys(path, text)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("read back whole:", read == made[0])

	// A second run replaces nothing.
	_, err = keyfile.GenerateNodes(dir, []string{"laptop"})
	fmt.Println("made again:", err == nil)
	// Output:
	// read back whole: true
	// made again: false
}

// A value of another kind is refused, and the error doesn't quote it.
func ExampleField_Value() {
	v, err := keyfile.NodeID().Value("tpnid:0011223344556677")
	fmt.Println(v, err)
	_, err = keyfile.MapPrivateKey().Value("tpmappk:00112233")
	fmt.Println(err)
	// Output:
	// 0011223344556677 <nil>
	// holds a map public key (tpmappk:), not a map private key (tpmapsk:)
}
