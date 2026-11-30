package dst

import (
	"testing"

	"github.com/edoski/lease/core"
)

// A get at every teardown stage: before the delete commit it resumes the same
// lease with its data; after it the id is gone and the name makes a new one.
func TestGetAtEveryTeardownStage(t *testing.T) {
	for seed := uint64(1); seed <= 20; seed++ {
		stages, err := Stages(seed)
		if err != nil {
			t.Fatalf("seed %d dry run: %v", seed, err)
		}
		if seed == 1 {
			for i, st := range stages {
				t.Logf("stage %2d: %s", i, st)
			}
		}
		for i := range stages {
			at, err := GetAtStage(seed, i)
			if err != nil {
				t.Fatalf("seed %d, get at stage %d (%s): %v", seed, i, at, err)
			}
		}
	}
}

// An Ended misread that corrects itself sheds at most, never deletes.
func TestEndedMisreadCorrectsItself(t *testing.T) {
	reached := map[string]int{}
	for seed := uint64(1); seed <= 200; seed++ {
		window := core.Instant(1+seed%40) * 100 * ms
		r, err := MisreadCorrects(seed, window)
		if err != nil {
			t.Fatalf("seed %d window %dms: %v", seed, window/ms, err)
		}
		reached[r]++
	}
	t.Logf("furthest stage per seed: %v", reached)
	if reached["1 shed"] == 0 || reached["2 ended-seen"] == 0 {
		t.Fatalf("the misread never shed, or never journaled its Ended read: %v", reached)
	}
}

// Fsyncs counted per verb over the real executor: a ready get pays none.
func TestFsyncsPerVerb(t *testing.T) {
	counts, err := FsyncsPerVerb(1)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range counts {
		t.Logf("%-48s %d fsyncs (reply code %d)", c.Verb, c.Fsyncs, c.Reply)
		switch c.Verb {
		case "get, ready", "get <id> by another owner, ready":
			if c.Fsyncs != 0 || c.Reply != core.OK {
				t.Errorf("%s: %d fsyncs, reply %d; want 0 and OK", c.Verb, c.Fsyncs, c.Reply)
			}
		case "get, new lease with a container", "stop (shed)", "rm", "owner settles: shed, then delete on the confirm":
			if c.Fsyncs == 0 {
				t.Errorf("%s destroyed or made an object with no fsync", c.Verb)
			}
		}
	}
}
