package decide

import (
	"testing"
	"time"
)

func TestQuiet(t *testing.T) {
	const traffic = int64(time.Second)
	for name, tc := range map[string]struct {
		traffic int64
		ago     time.Duration
		rests   bool
		kept    time.Duration
		want    bool
	}{
		"awake, just used":           {traffic, 0, false, KeptResting, false},
		"awake, for less":            {traffic, 3*time.Minute - 1, false, KeptResting, false},
		"awake, for as long":         {traffic, 3 * time.Minute, false, KeptResting, true},
		"at rest, for less":          {traffic, 16*time.Second - 1, true, KeptResting, false},
		"at rest, for as long":       {traffic, 16 * time.Second, true, KeptResting, true},
		"at rest, kept longer":       {traffic, 31 * time.Second, true, 2 * KeptResting, false},
		"none since it was quiet":    {0, 0, false, KeptResting, true},
		"none, and at rest just now": {0, 0, true, KeptResting, true},
	} {
		if got := Quiet(traffic+int64(tc.ago), tc.traffic, tc.rests, tc.kept); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestKeptNext(t *testing.T) {
	kept := KeptResting
	for _, want := range []time.Duration{32 * time.Second, 64 * time.Second, 128 * time.Second, 3 * time.Minute, 3 * time.Minute} {
		if kept = KeptNext(kept, kept-1); kept != want {
			t.Fatalf("woken soon it is kept %v, want %v", kept, want)
		}
	}
	if got := KeptNext(kept, kept); got != KeptResting {
		t.Errorf("woken late it is kept %v", got)
	}
}
