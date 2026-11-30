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

// Fsyncs counted per verb over the real executor: a plain get, exec and run
// pay none, a new driver object one, and each destructive reduction one.
// docs/world.md publishes this table; a change to it changes the doc.
func TestFsyncsPerVerb(t *testing.T) {
	counts, err := FsyncsPerVerb(1)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"get, new lease": 0, "get, ready": 0, "get <id> by another owner, ready": 0,
		"exec, whole call": 0, "run <id>, whole call": 0, "get, new lease with a container": 1,
		"stop (shed)": 4, "get, resume from shed": 2, "rm": 7, "owner settles: shed, then delete on the confirm": 6,
	}
	for _, c := range counts {
		t.Logf("%-48s %d fsyncs (reply code %d)", c.Verb, c.Fsyncs, c.Reply)
		if c.Fsyncs != want[c.Verb] || c.Reply != core.OK && c.Reply != 255 {
			t.Errorf("%s: %d fsyncs, reply %d; want %d and OK", c.Verb, c.Fsyncs, c.Reply, want[c.Verb])
		}
	}
	if len(counts) != len(want) {
		t.Errorf("%d verbs counted, want %d", len(counts), len(want))
	}
}
