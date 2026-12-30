package folder

import (
	"bytes"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

// recordOf is of a joining of s that is under way.
func recordOf(t *testing.T, s Space) domain.JoinRecord {
	t.Helper()
	link, err := join.Link{
		Server: netmap.Endpoint{Transport: linksettings.UDP, Address: netip.MustParseAddrPort("192.0.2.1:443"), Credential: []byte("the secret of the place, in a link")},
		Space:  s.Trust.SpaceID, SigningKey: s.Trust.SigningKey, Admin: netmap.GenerateNodeKey().Public(), Until: time.Now().Add(time.Hour),
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return domain.JoinRecord{JoinRequest: domain.JoinRequest{Link: link}, JoinKeys: domain.JoinKeys{Map: s.Keys.Map, WireGuard: s.Keys.WireGuard}}
}

// spacesOf is the space in place, zero for none, and the others.
func spacesOf(t *testing.T, f Folder) (active netmap.SpaceID, others []netmap.SpaceID) {
	t.Helper()
	if !f.OutsideSpace() {
		c, err := f.Load(f.Seeds())
		if err != nil {
			t.Fatal(err)
		}
		active = c.Trust.SpaceID
	}
	others, err := f.Others()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range others {
		if c, err := f.Other(id).Load(f.Seeds()); err != nil || c.Trust.SpaceID != id {
			t.Errorf("the space %v beside it: %+v, %v", id, c, err)
		}
	}
	return active, others
}

// Whatever step a start was at as the machine lost power, the next one ends where the member
// asked for, with every space there, and the one after it changes nothing.
func TestAStartAfterACrashWhileTheSpacesChange(t *testing.T) {
	home, office := newSpace(t), newSpace(t)
	homeID, officeID := home.Trust.SpaceID, office.Trust.SpaceID
	in := func(s Space) func(Folder) error { return func(f Folder) error { return f.Save(s) } }
	beside := func(s Space) func(Folder) error {
		return func(f Folder) error { return f.Other(s.Trust.SpaceID).Save(s) }
	}
	to := func(s Space) func(Folder) error { return func(f Folder) error { return f.Activate(s.Trust.SpaceID) } }
	joining := func(s Space) func(Folder) error {
		return func(f Folder) error { return f.SaveJoinRecord(recordOf(t, s)) }
	}
	unfinished := func(s Space) func(Folder) error {
		return func(f Folder) error {
			return errors.Join(f.Save(s), os.Remove(f.Map), os.Remove(filepath.Join(f.space(), TrustFile)))
		}
	}
	for name, c := range map[string]struct {
		disk    []func(Folder) error
		active  netmap.SpaceID
		others  []netmap.SpaceID
		joining bool
	}{
		"nothing asked":                           {[]func(Folder) error{in(home), beside(office)}, homeID, []netmap.SpaceID{officeID}, false},
		"a switch, not begun":                     {[]func(Folder) error{in(home), beside(office), to(office)}, officeID, []netmap.SpaceID{homeID}, false},
		"a switch, the old one aside":             {[]func(Folder) error{beside(home), beside(office), to(office)}, officeID, []netmap.SpaceID{homeID}, false},
		"a switch, done but for the word":         {[]func(Folder) error{beside(home), in(office), to(office)}, officeID, []netmap.SpaceID{homeID}, false},
		"a joining, not begun":                    {[]func(Folder) error{in(home), joining(office)}, netmap.SpaceID{}, []netmap.SpaceID{homeID}, true},
		"a joining, the old one aside":            {[]func(Folder) error{beside(home), joining(office)}, netmap.SpaceID{}, []netmap.SpaceID{homeID}, true},
		"a joining, half its files there":         {[]func(Folder) error{beside(home), unfinished(office), joining(office)}, netmap.SpaceID{}, []netmap.SpaceID{homeID}, true},
		"a joining, done but for its record":      {[]func(Folder) error{beside(home), in(office), joining(office)}, officeID, []netmap.SpaceID{homeID}, false},
		"back from a joining, not begun":          {[]func(Folder) error{beside(home), unfinished(office), joining(office), to(home)}, homeID, nil, false},
		"back from a joining, but for its record": {[]func(Folder) error{in(home), joining(office), to(home)}, homeID, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFolder(t)
			for _, put := range c.disk {
				if err := put(f); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := f.PutInPlace(); err != nil {
					t.Fatal(err)
				}
				active, others := spacesOf(t, f)
				_, err := f.JoinRecord()
				if active != c.active || !slices.Equal(others, c.others) || (err == nil) != c.joining {
					t.Errorf("in %v, beside it %v, its join record: %v", active, others, err)
				}
			}
		})
	}
}

// A member switches to a space and leaves it before the service has gone there: it stays where
// it was, for good.
func TestLeavingTheSpaceThatIsNext(t *testing.T) {
	f, home, office := newFolder(t), newSpace(t), newSpace(t)
	if err := errors.Join(f.Save(home), f.Other(office.Trust.SpaceID).Save(office), f.Activate(office.Trust.SpaceID), f.LeaveOther(office.Trust.SpaceID, f.Seeds())); err != nil {
		t.Fatal(err)
	}
	if err := f.PutInPlace(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the first start: %v", err)
	}
	if err := f.PutInPlace(); err != nil {
		t.Errorf("the second start: %v", err)
	}
	if active, others := spacesOf(t, f); active != home.Trust.SpaceID || len(others) != 0 {
		t.Errorf("in %v, beside it %v", active, others)
	}
}

// Before a device could be in several spaces its one file had every choice. A crash can come
// between the two that there are now.
func TestAnOldDevicesChoicesAreSeparated(t *testing.T) {
	old := &preferencesv1.Preferences{ConnectOnBoot: new(false), KillSwitch: new(true), AllowLocalNetwork: new(false), Exit: new("exit2"), Apps: &preferencesv1.Apps{Names: []string{"mail"}}}
	later := protowire.AppendString(protowire.AppendTag(nil, 1000, protowire.BytesType), "from later")
	old.ProtoReflect().SetUnknown(later)
	data, err := proto.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	for name, crashed := range map[string]bool{"the first start": false, "after a crash": true} {
		t.Run(name, func(t *testing.T) {
			f, home, office := newFolder(t), newSpace(t), newSpace(t)
			if err := errors.Join(f.Save(home), f.Other(office.Trust.SpaceID).Save(office)); err != nil {
				t.Fatal(err)
			}
			atDevice := filepath.Join(f.Data, PreferencesFile)
			writeFile(t, atDevice, data, 0o600)
			if err := f.SeparateChoices(); err != nil {
				t.Fatal(err)
			}
			if crashed {
				writeFile(t, atDevice, data, 0o600)
				if err := f.SeparateChoices(); err != nil {
					t.Fatal(err)
				}
			}
			if got := storedChoices(t, f).Get(); *got.Exit != "exit2" || !slices.Equal(*got.Apps, []string{"mail"}) || !*got.KillSwitch || *got.ConnectOnBoot || *got.AllowLocalNetwork {
				t.Errorf("%+v", got)
			}
			if kept, err := os.ReadFile(atDevice); err != nil || !bytes.Contains(kept, later) {
				t.Errorf("a newer binary's choice is gone (%v)", err)
			}
			if err := errors.Join(f.Activate(office.Trust.SpaceID), f.PutInPlace(), f.SeparateChoices()); err != nil {
				t.Fatal(err)
			}
			if got := storedChoices(t, f).Get(); got.Exit != nil || got.Apps != nil || !*got.KillSwitch || *got.ConnectOnBoot || *got.AllowLocalNetwork {
				t.Errorf("in the other space: %+v", got)
			}
		})
	}
}
