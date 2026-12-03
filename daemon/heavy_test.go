package daemon

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform/fake"
	"github.com/edoski/lease/wire"
)

// cliCall is one `lease run` CLI with its own connection, as each agent's
// CLI is, and its command, a process carrying the call's mark.
type cliCall struct {
	r       *rig
	cli     *fake.Proc
	c       *wire.Conn
	raw     *net.UnixConn
	id      core.CallID
	cmd     *fake.Proc
	replies chan wire.Reply
}

// call opens a call whose CLI is a new process: open is sent, and its
// reply arrives on replies once the call is let in.
func (r *rig) call(open wire.Request) *cliCall {
	r.t.Helper()
	k := &cliCall{r: r, cli: r.p.Start(), replies: make(chan wire.Reply, 4)}
	k.id, _ = callOf(k.cli.H)
	r.p.ClientAs(k.cli)
	defer r.p.ClientAs(nil)
	raw, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: config.Socket(r.root), Net: "unix"})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { raw.Close() })
	k.raw, k.c = raw, wire.NewConn(raw)
	go func() {
		for {
			var rep wire.Reply
			if k.c.Read(&rep) != nil {
				return
			}
			k.replies <- rep
		}
	}()
	k.send(wire.Request{ID: 1, Op: wire.OpLs}) // served: the peer is read
	k.reply(time.Second, "ls")
	open.ID, open.Op, open.Owner, open.Max = 2, wire.OpOpen, r.owner, 30
	k.send(open)
	return k
}

func (k *cliCall) send(req wire.Request) {
	if err := k.c.Write(&req); err != nil {
		k.r.t.Fatal(err)
	}
}

// reply is the next reply within d; fails the test without one.
func (k *cliCall) reply(d time.Duration, what string) wire.Reply {
	k.r.t.Helper()
	select {
	case rep := <-k.replies:
		if rep.Refusal != nil {
			k.r.t.Fatalf("%s: %s", what, rep.Refusal.Error())
		}
		return rep
	case <-time.After(d):
		k.r.t.Fatalf("%s: no reply within %v", what, d)
	}
	return wire.Reply{}
}

// waits: no reply within d.
func (k *cliCall) waits(d time.Duration, what string) {
	k.r.t.Helper()
	select {
	case rep := <-k.replies:
		k.r.t.Fatalf("%s was let in: %+v", what, rep)
	case <-time.After(d):
	}
}

// run starts the call's command, marked as the CLI marks it.
func (k *cliCall) run() { k.cmd = k.r.p.Start("TMPDIR=" + string(core.CallTmpDir(k.r.root, k.id))) }

// end is the CLI's end: its command is done.
func (k *cliCall) end() {
	k.r.t.Helper()
	k.cli.Exit(0)
	k.send(wire.Request{ID: 3, Op: wire.OpEnd})
	k.reply(5*time.Second, "end")
}

func (r *rig) admission(id core.CallID) core.Admission {
	var a core.Admission
	r.onLoop(func() {
		if c := r.d.exe.State().Calls[id]; c != nil {
			a = c.Admission
		}
	})
	return a
}

func fastSampler(t *testing.T) {
	was := sampleEvery
	sampleEvery = 20 * time.Millisecond
	t.Cleanup(func() { sampleEvery = was })
}

// Three heavy calls of a work learned small all run at once on an idle
// machine; a quiet queued behind them waits for them, and a fourth heavy
// call queued behind the quiet waits for it (§4.4).
func TestHeavyCallsRunTogether(t *testing.T) {
	fastSampler(t)
	r := newRig(t)
	if err := os.WriteFile(filepath.Join(string(r.root), "work.json"), []byte(`{"render": 1000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var heavy []*cliCall
	for range 3 {
		heavy = append(heavy, r.call(wire.Request{Heavy: true, Work: "render"}))
	}
	for i, k := range heavy {
		k.reply(5*time.Second, "heavy call")
		k.run()
		if h, ok := r.admission(k.id).(core.HeavyRunning); !ok || h.Demand != 1000 {
			t.Fatalf("heavy call %d is %#v, want running with the learned 1000", i, r.admission(k.id))
		}
	}
	quiet := r.call(wire.Request{Quiet: true})
	fourth := r.call(wire.Request{Heavy: true, Work: "render"})
	quiet.waits(300*time.Millisecond, "the quiet beside heavy work")
	fourth.waits(0, "the heavy call behind a queued quiet")
	ls := r.ok(r.do(wire.Request{Op: wire.OpLs, All: true}), "ls --all").Text
	t.Logf("ls --all:\n%s", ls)
	for _, k := range heavy {
		k.end()
	}
	quiet.reply(5*time.Second, "the quiet once heavy work drained")
	fourth.waits(200*time.Millisecond, "the heavy call while the quiet is held")
	quiet.end()
	fourth.reply(5*time.Second, "the heavy call after the quiet")
	fourth.end()
}

// A heavy call of a work never seen runs with the machine to itself; what
// it used, the 90th percentile of each interval's, is learned at its end.
func TestHeavyWorkIsLearned(t *testing.T) {
	fastSampler(t)
	r := newRig(t)
	k := r.call(wire.Request{Heavy: true, Work: "encode"})
	k.reply(5*time.Second, "the first heavy call")
	if h, _ := r.admission(k.id).(core.HeavyRunning); h.Demand != 8000 {
		t.Fatalf("an unknown work's demand is %d, want the fake's 8 cores", h.Demand)
	}
	k.run()
	k.cmd.Burn(2000)
	r.p.SetIdle(6000)
	time.Sleep(400 * time.Millisecond) // about 20 intervals
	var cp core.Capacity
	r.onLoop(func() { cp = r.d.exe.State().Capacity })
	if cp.Cores != 8 || cp.IdleMilli < 5800 || cp.IdleMilli > 6200 || cp.Using[k.id] < 1800 || cp.Using[k.id] > 2200 {
		t.Fatalf("the last sample is %+v, want 8 cores, 6000 idle and the call using 2000", cp)
	}
	k.end()
	var book map[string]core.Milli
	b, err := os.ReadFile(filepath.Join(string(r.root), "work.json"))
	if err != nil || json.Unmarshal(b, &book) != nil {
		t.Fatalf("work.json: %v %s", err, b)
	}
	if m := book["encode"]; m < 1800 || m > 2300 {
		t.Fatalf("learned %d for encode, want about 2000: %s", m, b)
	}
}
