package usecases_test

import (
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

func TestABatteryMachineSuspendsItsLinksUnlessSomebodyChose(t *testing.T) {
	for _, tc := range []struct {
		battery bool
		owner   *bool
		want    bool
	}{{false, nil, false}, {true, nil, true}, {true, new(false), false}, {false, new(true), true}} {
		q := usecases.SettingsQuery{SuspendIdleLinks: tc.battery, Defaults: domain.Choices{SuspendIdleLinks: tc.owner}}
		if got := q.Settings().SuspendIdleLinks; got != tc.want {
			t.Errorf("battery %v, chosen %v: %v", tc.battery, tc.owner, got)
		}
	}
}
