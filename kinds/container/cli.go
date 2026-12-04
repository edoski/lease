package container

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ErrNotFound is an engine's answer for a missing container or image.
var ErrNotFound = errors.New("not found")

// CLI runs an engine's command-line tool, as both drivers do.
type CLI struct {
	Bin      string              // the tool
	Trace    func(args []string) // called with every invocation's arguments, before it runs
	NotFound string              // what its stderr says, lowercased, of a missing object
}

// Run runs the tool and returns its stdout. A missing object is
// ErrNotFound; any other failure names the tool, its verb and the first
// line of its stderr, and wraps a tool that cannot start (exec.ErrNotFound).
func (c CLI) Run(ctx context.Context, args ...string) ([]byte, error) {
	if c.Trace != nil {
		c.Trace(args)
	}
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	cmd.WaitDelay = 5 * time.Second // a helper the tool starts may hold its pipes open
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		what := filepath.Base(c.Bin) + " " + strings.Join(args[:min(2, len(args))], " ")
		msg, _, _ := strings.Cut(strings.TrimSpace(errb.String()), "\n")
		switch {
		case msg == "":
			return nil, fmt.Errorf("%s: %w", what, err)
		case strings.Contains(strings.ToLower(msg), c.NotFound):
			return nil, fmt.Errorf("%w: %s", ErrNotFound, msg)
		}
		return nil, fmt.Errorf("%s: %s", what, msg)
	}
	return out.Bytes(), nil
}
