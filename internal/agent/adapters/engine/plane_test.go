package engine

import (
	"reflect"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func TestTheEngineTakesTheLinksSettings(t *testing.T) {
	redial := map[string]path.LossRedial{"reality": {Off: true, MinWait: 5 * time.Minute, MaxPerHour: 2}}
	r := New(DataPlane{LossRedial: redial})
	r.Use(domain.Settings{RedialInterval: time.Minute, Links: map[string]netmap.LinkTiming{
		"reality": {WakeupLimit: new(8 * time.Second), IdleCheck: &netmap.IdleCheck{Min: time.Minute, Max: 2 * time.Minute}},
		"udp":     {IdleCheck: &netmap.IdleCheck{Min: time.Second, Max: 5 * time.Second}}}})
	got := r.engineConfig(startPorts{}, nil).Path
	want := map[string]path.LinkOptions{
		"reality": {WakeupLimit: new(8 * time.Second), IdleCheck: &path.Range{Min: time.Minute, Max: 2 * time.Minute}, LossRedial: redial["reality"]},
		"udp":     {IdleCheck: &path.Range{Min: time.Second, Max: 5 * time.Second}}}
	if !reflect.DeepEqual(got.Links, want) || got.RedialInterval != time.Minute {
		t.Fatalf("link options %+v, redial interval %v", got.Links, got.RedialInterval)
	}
}
