package folder

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

const ConnectRecordFile = "connect"

// ConnectRecord is ConnectRecordFile in Dir, the host lock's directory, stamped with the
// boot session, which Boot says.
type ConnectRecord struct {
	Dir  string
	Boot func() (string, error)
}

// Load makes nothing: a missing directory or file, or a record of another boot,
// is none.
func (r ConnectRecord) Load() (bool, bool, error) {
	boot, err := r.Boot()
	if err != nil {
		return false, false, err
	}
	d, err := trusteddir.Open(r.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	defer func() { _ = d.Close() }()
	body, err := trusteddir.ReadRecord(d, ConnectRecordFile, boot)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, trusteddir.ErrOtherBoot):
		return false, false, nil
	case err != nil:
		return false, false, err
	}
	connect, err := parseConnectRecord(body)
	if err != nil {
		return false, false, err
	}
	return connect, true, nil
}

// Save's caller holds the host lock or runs the node that does.
func (r ConnectRecord) Save(connect bool) error {
	boot, err := r.Boot()
	if err != nil {
		return err
	}
	d, err := trusteddir.Make(r.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return trusteddir.WriteRecord(d, ConnectRecordFile, connectRecordHeader, boot, connectRecordBody(connect))
}

// Forget leaves none for this boot.
func (r ConnectRecord) Forget() error {
	d, err := trusteddir.Open(r.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return trusteddir.Remove(d, ConnectRecordFile)
}

const connectRecordHeader = "# thinkpol agent: the device's connect choice for this boot: its first start's, then each local API request"

var (
	connectLine    = []byte("request connect\n")
	disconnectLine = []byte("request disconnect\n")
)

func connectRecordBody(connect bool) []byte {
	if connect {
		return connectLine
	}
	return disconnectLine
}

func parseConnectRecord(body []byte) (bool, error) {
	switch {
	case bytes.Equal(body, connectLine):
		return true, nil
	case bytes.Equal(body, disconnectLine):
		return false, nil
	}
	return false, fmt.Errorf("connect record: unexpected body %q", body)
}
