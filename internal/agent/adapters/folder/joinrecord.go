package folder

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const joinFileLimit = 8 << 10

type joinJSON struct {
	Link         string `json:"link,omitempty"`
	Node         string `json:"node_id,omitempty"`
	Name         string `json:"name,omitempty"`
	LAN          bool   `json:"lan"`
	Tunnel       bool   `json:"tunnel"`
	KillSwitch   bool   `json:"kill_switch"`
	MapKey       string `json:"map_private_key"`
	WireGuardKey string `json:"wireguard_private_key"`
	Kept         bool   `json:"kept"`

	ConnectOnBoot     *bool `json:"connect_on_boot,omitempty"`
	AllowLocalNetwork *bool `json:"allow_local_network,omitempty"`
}

func (f Folder) joinPath() string { return filepath.Join(f.Data, JoinFile) }

// OutsideSpace: the machine is no node yet. Without a map a join record means that the
// joining isn't over, whatever it has saved already.
func (f Folder) OutsideSpace() bool {
	missing := func(path string) bool {
		_, err := os.Lstat(path)
		return errors.Is(err, fs.ErrNotExist)
	}
	return missing(f.Map) && (!missing(f.joinPath()) ||
		missing(filepath.Join(f.space(), NodeKeyFile)) && missing(filepath.Join(f.space(), TrustFile)))
}

// JoinRecord's error is fs.ErrNotExist where there is none.
func (f Folder) JoinRecord() (*domain.JoinRecord, error) { return f.readJoin(JoinFile) }

// StoppedJoin is the join record that was stopped last, as JoinRecord.
func (f Folder) StoppedJoin() (*domain.JoinRecord, error) { return f.readJoin(StoppedJoinFile) }

func (f Folder) readJoin(name string) (*domain.JoinRecord, error) {
	d, err := OpenDir(f.Data)
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	data, _, err := d.Read(name, joinFileLimit)
	if err != nil {
		return nil, err
	}
	// A key read as nothing would send the join request with a switch the member didn't
	// turn off.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var j joinJSON
	if err := dec.Decode(&j); err != nil {
		return nil, err
	}
	r := domain.JoinRecord{JoinRequest: domain.JoinRequest{Link: j.Link, Name: j.Name, LAN: j.LAN, Tunnel: j.Tunnel, KillSwitch: j.KillSwitch,
		ConnectOnBoot: j.ConnectOnBoot, AllowLocalNetwork: j.AllowLocalNetwork}, Kept: j.Kept}
	var errMap, errWireGuard error
	r.Map, errMap = netmap.ParseNodePrivateKey(j.MapKey)
	r.WireGuard, errWireGuard = netmap.ParseWireGuardPrivateKey(j.WireGuardKey)
	if errMap != nil || errWireGuard != nil {
		return nil, errors.New("its keys don't read") // never the values
	}
	if j.Link == "" {
		if r.Node, err = netmap.ParseNodeID(j.Node); err != nil {
			return nil, err
		}
	}
	return &r, nil
}

func (f Folder) SaveJoinRecord(r domain.JoinRecord) error {
	node := ""
	if r.Link == "" {
		node = r.Node.String()
	}
	data, err := json.Marshal(joinJSON{r.Link, node, r.Name, r.LAN, r.Tunnel, r.KillSwitch, hex.EncodeToString(r.Map[:]), hex.EncodeToString(r.WireGuard[:]), r.Kept, r.ConnectOnBoot, r.AllowLocalNetwork})
	if err != nil {
		return err
	}
	if err := write(f.joinPath(), data); err != nil {
		return err
	}
	_ = remove(filepath.Join(f.Data, StoppedJoinFile)) // saved it is; one left behind harms nothing
	return nil
}

func (f Folder) RemoveJoinRecord() error { return remove(f.joinPath()) }

// StopJoin puts the join record aside and removes the keys that a crash left without a map, which
// would keep the next start from running. The record goes last, so that one more crash changes
// nothing.
func (f Folder) StopJoin() error {
	for _, path := range []string{filepath.Join(f.space(), NodeKeyFile), filepath.Join(f.space(), TrustFile)} {
		if err := remove(path); err != nil {
			return err
		}
	}
	d, err := OpenDir(f.Data)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.putJoinAside()
}

func (d *Dir) putJoinAside() error {
	if err := d.rename(JoinFile, StoppedJoinFile); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
