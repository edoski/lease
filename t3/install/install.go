// Package install adds lease-t3's two lines to machine config
// (docs/lease-t3.md).
package install

import "github.com/edoski/lease/config"

// OwnerEntry is the machine-config owner entry for T3 threads (§2.3).
const OwnerEntry = "t3:thread/$T3CODE_THREAD_ID"

// The installer's two machine-config lines: the owner entry, and the variable
// every spawn drops so T3's port discovery never files a leased listener
// under a thread (P5).
var installs = []struct {
	table, key, value string
	fresh             []string // the whole array when the key is absent
}{
	{"owner", "from", OwnerEntry, []string{"$LEASE_OWNER", OwnerEntry}},
	{"spawn", "drop_env", "T3CODE_THREAD_ID", []string{"T3CODE_THREAD_ID"}},
}

// Install adds the two lines to the machine config at path, creating it if
// needed, through config.Edit: in place, so comments and order survive,
// both or neither, written atomically. It reports whether it changed
// anything.
func Install(path string) (bool, error) {
	var changes []config.Change
	for _, in := range installs {
		changes = append(changes, config.Add{Table: in.table, Key: in.key, Value: in.value, Fresh: in.fresh})
	}
	return config.Edit(path, changes...)
}
