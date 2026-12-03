// Package hooks is lease-t3's Claude Code hooks: stamp gives a Bash call
// its owner, and kill-guard refuses a kill that would hit another owner's
// lease processes (docs/lease-t3.md).
package hooks

import (
	"encoding/json"
	"regexp"

	"github.com/edoski/lease/t3"
)

// HookInput is the part of a Claude Code PreToolUse hook's input the hooks
// read. AgentID is set only when the call comes from a subagent.
type HookInput struct {
	ToolName  string         `json:"tool_name"`
	ToolInput map[string]any `json:"tool_input"`
	AgentID   string         `json:"agent_id"`
}

func (in HookInput) command() (string, bool) {
	if in.ToolName != "Bash" {
		return "", false
	}
	c, ok := in.ToolInput["command"].(string)
	return c, ok && c != ""
}

// HookOutput is a PreToolUse hook's answer. An empty one changes nothing.
type HookOutput struct {
	Specific *hookSpecific `json:"hookSpecificOutput,omitempty"`
}

type hookSpecific struct {
	Event        string         `json:"hookEventName"`
	Decision     string         `json:"permissionDecision,omitempty"`
	Reason       string         `json:"permissionDecisionReason,omitempty"`
	UpdatedInput map[string]any `json:"updatedInput,omitempty"`
}

func (o HookOutput) JSON() []byte {
	if o.Specific == nil {
		return nil
	}
	b, _ := json.Marshal(o)
	return b
}

var mentionsLease = regexp.MustCompile(`(^|[^[:alnum:]_.-])lease([^[:alnum:]_-]|$)`)

// Stamp is the stamper: a subagent's Bash command that mentions lease gets
// LEASE_OWNER set to the helper's own owner, so the leases it makes end when
// the helper does. It sets no permission decision, so the normal permission
// flow still runs on the stamped command. thread is $T3CODE_THREAD_ID.
func Stamp(in HookInput, thread string) HookOutput {
	cmd, ok := in.command()
	if !ok || in.AgentID == "" || !mentionsLease.MatchString(cmd) {
		return HookOutput{}
	}
	o := t3.Owner{Thread: thread, Agent: in.AgentID}
	if _, err := t3.ParseOwner(o.String()); err != nil {
		return HookOutput{}
	}
	updated := make(map[string]any, len(in.ToolInput))
	for k, v := range in.ToolInput {
		updated[k] = v
	}
	updated["command"] = "export LEASE_OWNER='" + o.String() + "'; " + cmd
	return HookOutput{&hookSpecific{Event: "PreToolUse", UpdatedInput: updated}}
}
