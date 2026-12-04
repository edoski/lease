package kind_test

import (
	"context"
	"slices"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/world"
)

type plain struct{ name string }

func (p plain) Name() string { return p.name }
func (plain) Lower(context.Context, map[string]any, kind.Machine) (kind.Lowered, *core.Refusal) {
	return kind.Lowered{}, nil
}

type objects struct {
	plain
	driver string
}

func (o objects) DriverName() string { return o.driver }
func (objects) StartObject(context.Context, core.Key, core.LeaseMark, []byte) (core.ObjectUp, *kind.Failed) {
	return core.ObjectUp{}, nil
}
func (objects) StopObject(context.Context, core.Key, core.LeaseMark) error    { return nil }
func (objects) DestroyObject(context.Context, core.Key, core.LeaseMark) error { return nil }
func (objects) DestroyLease(context.Context, core.Key, core.LeaseID) error    { return nil }
func (objects) Leftovers(_ context.Context, in world.Leftovers) (world.Leftovers, error) {
	return in, nil
}

// A kind's capabilities are found when it is registered: objects by their
// driver, and none for a kind that only lowers. Two kinds of one name, or
// two of one driver, are refused.
func TestRegistryFindsEachKindsCapabilities(t *testing.T) {
	r, err := kind.New(plain{"a"}, objects{plain{"b"}, "drv"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Names(), []string{"a", "b"}) {
		t.Errorf("names %v", r.Names())
	}
	if o, ok := r.Objects("drv"); !ok || o.(objects).name != "b" {
		t.Errorf("objects of drv: %v %v", o, ok)
	}
	if _, ok := r.Templates("a"); ok {
		t.Error("a kind that only lowers runs templates")
	}
	if _, ok := r.AtReady("b"); ok {
		t.Error("a kind with no at-ready record has one")
	}
	if _, err := kind.New(plain{"a"}, plain{"a"}); err == nil {
		t.Error("two kinds named a registered")
	}
	if _, err := kind.New(objects{plain{"b"}, "drv"}, objects{plain{"c"}, "drv"}); err == nil {
		t.Error("two kinds of driver drv registered")
	}
}

func TestAskedIsTheExactFieldsAsText(t *testing.T) {
	got := kind.Asked(map[string]any{"major": "17", "extensions": []any{"vector", "postgis"}, "cpus": float64(2), "user": "x"}, "major", "extensions", "cpus", "memory")
	want := map[string]string{"major": "17", "extensions": "postgis,vector", "cpus": "2"}
	if len(got) != len(want) {
		t.Fatalf("asked %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("asked %s = %q, want %q", k, got[k], v)
		}
	}
}
