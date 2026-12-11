package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/view"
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
	open.ID, open.Op, open.Owner = 2, wire.OpOpen, r.owner
	if open.Max == 0 {
		open.Max = 30
	}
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

// sampledUntil waits, on the loop's state, until cond holds; it fails the
// test after 10 s. It waits on what the sampler did, not on how long it
// took.
func (r *rig) sampledUntil(what string, cond func(s *sampler) bool) {
	r.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; {
		ok := false
		r.onLoop(func() { ok = cond(&r.d.samp) })
		if ok {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("no %s within 10 s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Plain runs never wait on the machine's CPU: on a machine with no idle
// CPU and a work.json that says each uses every core, four open at once
// and all run; the sampler records the machine meanwhile (§4.4).
func TestPlainCallsNeverWaitOnCPU(t *testing.T) {
	fastSampler(t)
	r := newRig(t)
	if err := os.WriteFile(filepath.Join(string(r.root), "work.json"), []byte(`{"render": 8000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.p.SetIdle(0)
	var calls []*cliCall
	for range 4 {
		calls = append(calls, r.call(wire.Request{Work: "render"}))
	}
	for i, k := range calls {
		k.reply(5*time.Second, fmt.Sprintf("plain call %d on a busy machine", i))
		k.run()
		k.cmd.Burn(2000)
		if _, light := r.admission(k.id).(core.Light); !light {
			t.Fatalf("plain call %d is %#v", i, r.admission(k.id))
		}
	}
	r.sampledUntil("reading of the machine", func(s *sampler) bool { return s.last.Cores > 0 })
	ls := r.ok(r.do(wire.Request{Op: wire.OpLs, All: true}), "ls --all").Text
	if !strings.Contains(ls, "cpu: ") || !strings.Contains(ls, "/8 cores busy") {
		t.Fatalf("ls --all records no reading of the machine:\n%s", ls)
	}
	for _, k := range calls {
		k.end()
	}
}

// ls --all never shows a reading that is no longer current: once a tick
// reads nothing, the last interval's reading is dropped, while the call
// that keeps the sampler on still runs, and the first reading after the
// gap is one interval of the machine as it is now (§4.4).
func TestLsDropsAReadingNoLongerCurrent(t *testing.T) {
	fastSampler(t)
	r := newRig(t)
	r.p.SetIdle(0)
	k := r.call(wire.Request{Work: "build"})
	k.reply(5*time.Second, "the run")
	k.run()
	r.sampledUntil("a busy reading", func(s *sampler) bool { return s.last.Busy > 7000 })
	r.p.SetIdle(8000) // the burst is over
	r.p.FailCPU(errors.New("unreadable"))
	r.sampledUntil("a failed tick", func(*sampler) bool { return strings.Contains(r.log.String(), "sample: unreadable") })
	ls := r.ok(r.do(wire.Request{Op: wire.OpLs, All: true}), "ls --all").Text
	if strings.Contains(ls, "cpu: ") {
		t.Fatalf("ls --all shows a reading from before a tick that read nothing:\n%s", ls)
	}
	r.p.FailCPU(nil)
	r.sampledUntil("a reading after reads resume", func(s *sampler) bool { return s.last.Cores > 0 })
	ls = r.ok(r.do(wire.Request{Op: wire.OpLs, All: true}), "ls --all").Text
	if !strings.Contains(ls, "cpu: 0.0/8 cores busy") {
		t.Fatalf("ls --all after reads resume, want one interval of the idle machine, none of the gap:\n%s", ls)
	}
	k.end()
}

// Every run's use, the 90th percentile of each interval's, is recorded at
// its end under its work key: a run that burnt CPU records a positive use.
func TestEveryRunIsRecorded(t *testing.T) {
	fastSampler(t)
	r := newRig(t)
	k := r.call(wire.Request{Work: "encode"})
	k.reply(5*time.Second, "the run")
	k.run()
	k.cmd.Burn(2000)
	r.p.SetIdle(6000)
	r.sampledUntil("two intervals of the run's use", func(s *sampler) bool { return len(s.uses[k.id]) >= 2 })
	var cpu view.CPU
	r.onLoop(func() { cpu = r.d.samp.last })
	if cpu.Cores != 8 || cpu.Busy == 0 {
		t.Fatalf("the last sample is %+v, want 8 cores, some busy", cpu)
	}
	k.end()
	var book map[string]core.Milli
	b, err := os.ReadFile(filepath.Join(string(r.root), "work.json"))
	if err != nil || json.Unmarshal(b, &book) != nil {
		t.Fatalf("work.json: %v %s", err, b)
	}
	if m := book["encode"]; m <= 0 {
		t.Fatalf("learned %d for encode, which burnt CPU, want a positive use: %s", m, b)
	}
}

// work.json keeps the most recently run maxWorks keys: a key run again
// moves to the newest, and the least recently run goes past the bound.
// What each key records stays its run's p90.
func TestWorkJSONKeepsTheMostRecentlyRunKeys(t *testing.T) {
	r := newRig(t)
	r.onLoop(func() {
		for i := range maxWorks + 2 {
			r.d.learn(fmt.Sprintf("/bin/w %d", i), []core.Milli{core.Milli(i + 1)}, 0)
			if i == 0 {
				r.d.learn("/bin/kept", []core.Milli{5}, 0)
			}
		}
		r.d.learn("/bin/kept", []core.Milli{7}, 0)
	})
	b, err := os.ReadFile(filepath.Join(string(r.root), "work.json"))
	var book map[string]core.Milli
	if err != nil || json.Unmarshal(b, &book) != nil {
		t.Fatalf("work.json: %v %s", err, b)
	}
	if len(book) != maxWorks {
		t.Errorf("work.json holds %d keys, want maxWorks, %d", len(book), maxWorks)
	}
	for k, want := range map[string]core.Milli{"/bin/kept": 7, fmt.Sprintf("/bin/w %d", maxWorks+1): maxWorks + 2} {
		if book[k] != want {
			t.Errorf("%s records %d, want %d", k, book[k], want)
		}
	}
	for _, gone := range []string{"/bin/w 0", "/bin/w 1", "/bin/w 2"} {
		if _, ok := book[gone]; ok {
			t.Errorf("%s, among the least recently run, is still kept", gone)
		}
	}
	r.d.work = nil // read back as a new daemon would: the order survives
	r.onLoop(func() { r.d.learn("/bin/new", []core.Milli{1}, 0) })
	b, _ = os.ReadFile(filepath.Join(string(r.root), "work.json"))
	book = nil
	json.Unmarshal(b, &book)
	if _, ok := book["/bin/w 3"]; ok || book["/bin/kept"] != 7 {
		t.Errorf("after a reread, the next key did not push out the least recently run: %s", b)
	}
}
