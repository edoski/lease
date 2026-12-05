package journal_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"hash/crc32"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
)

// variants lists every variant of each sealed interface a record holds.
var variants = map[reflect.Type][]any{
	reflect.TypeFor[core.Holder]():     {core.HeldByOwner{}, core.HeldByLease{}, core.HeldByCall{}},
	reflect.TypeFor[core.LeaseState](): {core.Starting{}, core.Checking{}, core.Ready{}, core.Degraded{}, core.Failed{}, core.Shedding{}, core.SheddingAdded{}, core.Shed{}, core.Deleting{}, core.Removing{}},
	reflect.TypeFor[core.Step]():       {core.Dir{}, core.Port{}, core.Proc{}, core.Job{}, core.Object{}, core.Need{}, core.Template{}},
	reflect.TypeFor[core.Probe]():      {core.ProbeNone{}, core.ProbeTCP{}, core.ProbeHTTP{}, core.ProbeCmd{}},
	reflect.TypeFor[core.NeedTarget](): {core.NeedRecipe{}, core.NeedKind{}},
	reflect.TypeFor[core.StepRun]():    {core.NotYet{}, core.DirMade{}, core.PortClaimed{}, core.ProcUp{}, core.ProcDown{}, core.JobDone{}, core.ObjectUp{}, core.NeedHeld{}, core.Cloned{}, core.Lost{}},
	reflect.TypeFor[core.Admission]():  {core.Light{}, core.QuietWaiting{}, core.QuietHeld{}},
	reflect.TypeFor[core.Seg]():        {core.Lit(""), core.PortRef{}, core.DirRef{}, core.OutRef{}, core.NeedRef{}, core.LeaseIDRef{}},
}

// rounds is the most variants any sealed interface has: a lone interface
// field takes variant k%len, so k over 0..rounds-1 reaches every one.
var rounds = roundsOf(variants)

func roundsOf(vs map[reflect.Type][]any) int {
	n := 0
	for _, v := range vs {
		n = max(n, len(v))
	}
	return n
}

// fill sets every field of v to a non-zero value. A slice or a map key of a
// sealed interface holds every variant; a lone interface field takes
// variant k, so k over 0..rounds-1 covers them all.
func fill(v reflect.Value, k int) { fillFrom(variants, v, k) }

// fillFrom is fill over the variants vs: today's, or a former major's.
func fillFrom(variants map[reflect.Type][]any, v reflect.Value, k int) {
	fill := func(v reflect.Value, k int) { fillFrom(variants, v, k) }
	t := v.Type()
	if _, parts := variants[reflect.TypeFor[core.Seg]()]; !parts && t == reflect.TypeFor[core.Word]() {
		v.Set(reflect.ValueOf(core.Text("s" + strconv.Itoa(k)))) // lease-journal/1's words were text
		return
	}
	if t == reflect.TypeFor[core.OwnerURI]() {
		o, _ := core.ParseOwner("t3:thread/" + strconv.Itoa(k))
		v.Set(reflect.ValueOf(o))
		return
	}
	each := func(t reflect.Type, f func(reflect.Value)) {
		if vs, sealed := variants[t]; sealed {
			for _, x := range vs {
				e := reflect.New(reflect.TypeOf(x)).Elem()
				fill(e, k)
				f(e)
			}
			return
		}
		e := reflect.New(t).Elem()
		fill(e, k)
		f(e)
	}
	switch t.Kind() {
	case reflect.String:
		v.SetString("s" + strconv.Itoa(k))
	case reflect.Int, reflect.Int64, reflect.Int32:
		v.SetInt(int64(k + 3))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(k + 3))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Struct:
		for i := range t.NumField() {
			fill(v.Field(i), k)
		}
	case reflect.Slice:
		s := reflect.MakeSlice(t, 0, 1)
		each(t.Elem(), func(e reflect.Value) { s = reflect.Append(s, e) })
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(t)
		each(t.Key(), func(key reflect.Value) {
			e := reflect.New(t.Elem()).Elem()
			fill(e, k)
			m.SetMapIndex(key, e)
		})
		v.Set(m)
	case reflect.Pointer:
		e := reflect.New(t.Elem())
		fill(e.Elem(), k)
		v.Set(e)
	case reflect.Interface:
		vs := variants[t]
		e := reflect.New(reflect.TypeOf(vs[k%len(vs)])).Elem()
		fill(e, k)
		v.Set(e)
	default:
		panic("fill: " + t.String())
	}
}

func fullLease(k int) core.Lease { return leaseOf(variants, k) }
func fullCall(k int) core.Call   { return callOf(variants, k) }

func leaseOf(vs map[reflect.Type][]any, k int) core.Lease {
	var l core.Lease
	fillFrom(vs, reflect.ValueOf(&l).Elem(), k)
	l.ID = core.LeaseID("app-" + strconv.Itoa(k))
	return l
}

func callOf(vs map[reflect.Type][]any, k int) core.Call {
	var c core.Call
	fillFrom(vs, reflect.ValueOf(&c).Elem(), k)
	c.ID = core.CallID(strconv.Itoa(100+k) + "@1")
	return c
}

// The variants above are every variant the core declares: a sealed
// interface's marker method names each one. A variant added to the core and
// missing here fails, so the round trip below covers its decoder too.
func TestVariantsListEveryCoreVariant(t *testing.T) {
	markers := map[string]reflect.Type{
		"holder": reflect.TypeFor[core.Holder](), "leaseState": reflect.TypeFor[core.LeaseState](),
		"step": reflect.TypeFor[core.Step](), "probe": reflect.TypeFor[core.Probe](),
		"needTarget": reflect.TypeFor[core.NeedTarget](), "stepRun": reflect.TypeFor[core.StepRun](),
		"admission": reflect.TypeFor[core.Admission](), "seg": reflect.TypeFor[core.Seg](),
	}
	pkgs, err := parser.ParseDir(token.NewFileSet(), "../core", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[reflect.Type][]string{}
	for _, f := range pkgs["core"].Files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Type.Params.NumFields() > 0 {
				continue
			}
			if iface, ok := markers[fn.Name.Name]; ok {
				declared[iface] = append(declared[iface], fn.Recv.List[0].Type.(*ast.Ident).Name)
			}
		}
	}
	for iface, names := range declared {
		var listed []string
		for _, v := range variants[iface] {
			listed = append(listed, reflect.TypeOf(v).Name())
		}
		slices.Sort(names)
		slices.Sort(listed)
		if !slices.Equal(names, listed) {
			t.Errorf("%s: the core declares %v, the round trip covers %v", iface, names, listed)
		}
	}
	if len(declared) != len(markers) {
		t.Errorf("found %d sealed interfaces' variants, want %d", len(declared), len(markers))
	}
}

type buf struct{ bytes.Buffer }

func (b *buf) Sync() error { return nil }

// Every field of every record shape survives the journal: a lease and a
// call with each field set, and each variant of each sealed interface.
func TestEveryFieldRoundTrips(t *testing.T) {
	for k := range rounds {
		l, c := fullLease(k), fullCall(k)
		var b buf
		log := journal.NewLog(&b, 0)
		if err := log.Append([]core.Effect{core.JournalLease{Lease: l}, core.JournalCall{Call: c}}, false); err != nil {
			t.Fatal(err)
		}
		leases, calls, valid, err := journal.Replay(b.Bytes())
		if err != nil || valid != b.Len() || len(leases) != 1 || len(calls) != 1 {
			t.Fatalf("k=%d: replay gave %d leases, %d calls, %d of %d bytes, %v", k, len(leases), len(calls), valid, b.Len(), err)
		}
		if !reflect.DeepEqual(leases[0], l) {
			t.Errorf("k=%d: lease changed in the journal:\n got %#v\nwant %#v", k, leases[0], l)
		}
		if !reflect.DeepEqual(calls[0], c) {
			t.Errorf("k=%d: call changed in the journal:\n got %#v\nwant %#v", k, calls[0], c)
		}
		p, err := journal.DecodeLease(journal.EncodeLease(&l))
		if err != nil || !reflect.DeepEqual(p, l) {
			t.Errorf("k=%d: plan.json's record changed: %v", k, err)
		}
	}
	empty := core.Lease{ID: "e-aaaaa"} // nil maps and slices, nil interfaces
	p, err := journal.DecodeLease(journal.EncodeLease(&empty))
	empty.Holds, empty.Added = map[core.Holder]struct{}{}, map[string]core.Added{}
	if err != nil || !reflect.DeepEqual(p, empty) {
		t.Errorf("an empty lease changed: %#v, %v", p, err)
	}
}

// history is a log of records with what replaying each prefix must give.
type history struct {
	data   []byte
	bounds []int // bounds[i]: the log's length after record i
	want   []state
}

type state struct {
	leases map[core.LeaseID]core.Lease
	calls  map[core.CallID]core.Call
}

func sampleHistory(t *testing.T) history {
	t.Helper()
	recs := []core.Effect{
		core.JournalLease{Lease: fullLease(0)},
		core.JournalCall{Call: fullCall(1)},
		core.JournalLease{Lease: fullLease(2)},
		core.JournalLease{Lease: fullLease(0), Sync: true},
		core.Tombstone{Call: fullCall(1).ID},
		core.Tombstone{Lease: fullLease(2).ID},
		core.JournalCall{Call: fullCall(3)},
		core.JournalLease{Lease: fullLease(4)},
	}
	var b buf
	log := journal.NewLog(&b, 0)
	h := history{}
	cur := state{leases: map[core.LeaseID]core.Lease{}, calls: map[core.CallID]core.Call{}}
	snap := func() state {
		s := state{leases: map[core.LeaseID]core.Lease{}, calls: map[core.CallID]core.Call{}}
		for k, v := range cur.leases {
			s.leases[k] = v
		}
		for k, v := range cur.calls {
			s.calls[k] = v
		}
		return s
	}
	for _, r := range recs {
		if err := log.Append([]core.Effect{r}, false); err != nil {
			t.Fatal(err)
		}
		switch r := r.(type) {
		case core.JournalLease:
			cur.leases[r.Lease.ID] = r.Lease
		case core.JournalCall:
			cur.calls[r.Call.ID] = r.Call
		case core.Tombstone:
			delete(cur.leases, r.Lease)
			delete(cur.calls, r.Call)
		}
		h.bounds = append(h.bounds, b.Len())
		h.want = append(h.want, snap())
	}
	h.data = b.Bytes()
	return h
}

func (h history) check(t *testing.T, data []byte, why string) {
	t.Helper()
	leases, calls, valid, err := journal.Replay(data)
	if err != nil {
		t.Fatalf("%s: %v", why, err)
	}
	want, wantValid := state{}, 0
	for i, b := range h.bounds {
		if b <= len(data) && bytes.Equal(data[:b], h.data[:b]) {
			want, wantValid = h.want[i], b
		}
	}
	if wantValid == 0 && bytes.HasPrefix(data, []byte("lease-journal/2\n")) {
		wantValid = len("lease-journal/2\n")
	}
	if valid != wantValid || len(leases) != len(want.leases) || len(calls) != len(want.calls) {
		t.Fatalf("%s: replay kept %d bytes, %d leases, %d calls; want %d bytes, %d, %d", why, valid, len(leases), len(calls), wantValid, len(want.leases), len(want.calls))
	}
	for _, l := range leases {
		if !reflect.DeepEqual(l, want.leases[l.ID]) {
			t.Fatalf("%s: lease %s is not its last valid record", why, l.ID)
		}
	}
	for _, c := range calls {
		if !reflect.DeepEqual(c, want.calls[c.ID]) {
			t.Fatalf("%s: call %s is not its last valid record", why, c.ID)
		}
	}
}

// A log cut at every byte replays to its last valid record, alone and
// followed by a page of zeros, ext4's tail after a hard reboot. Each cut in
// a record's frame, its middle and its last byte is followed by what else a
// crash leaves: eight zeros, pages of zeros, garbage.
func TestCutAtEveryByte(t *testing.T) {
	h := sampleHistory(t)
	rnd := rand.New(rand.NewPCG(4, 12))
	garbage := make([]byte, 4096)
	for i := range garbage {
		garbage[i] = byte(rnd.Uint32())
	}
	tails := map[string][]byte{
		"8 zeros":       make([]byte, 8),
		"zero pages":    make([]byte, 3*4096+123),
		"garbage":       garbage,
		"0xff bytes":    bytes.Repeat([]byte{0xff}, 4096),
		"zeros, then 1": append(make([]byte, 4100), 1),
	}
	head := len("lease-journal/2\n")
	var sampled []int
	for i, end := range h.bounds {
		start := head
		if i > 0 {
			start = h.bounds[i-1]
		}
		sampled = append(sampled, start, start+1, start+4, start+7, start+8, start+9, (start+end)/2, end-1)
	}
	sampled = append(sampled, len(h.data))
	for n := 0; n <= len(h.data); n++ {
		h.check(t, h.data[:n], "cut at byte "+strconv.Itoa(n))
		h.check(t, append(bytes.Clone(h.data[:n]), make([]byte, 4096)...), "cut at byte "+strconv.Itoa(n)+", then a zero page")
	}
	runs := 0
	for _, n := range sampled {
		for name, tail := range tails {
			h.check(t, append(bytes.Clone(h.data[:n]), tail...), "cut at byte "+strconv.Itoa(n)+", then "+name)
			runs++
		}
	}
	t.Logf("%d cuts of a %d-byte log of %d records, each alone and then a zero page, and %d cuts with other tails, each replayed to its last valid record", len(h.data)+1, len(h.data), len(h.bounds), runs)
}

// The 4 Dec shape: after a hard reboot the journal was its header and eight
// zero bytes, which read as a whole record of length 0 whose checksum, the
// empty payload's, is 0. Replay refused it as a format it could not decode,
// and the daemon could not start. It is a torn tail, as is a page of zeros.
func TestZeroTailIsTorn(t *testing.T) {
	head := []byte("lease-journal/2\n")
	for _, zeros := range []int{8, 4096} {
		leases, calls, valid, err := journal.Replay(append(bytes.Clone(head), make([]byte, zeros)...))
		if err != nil || valid != len(head) || len(leases)+len(calls) != 0 {
			t.Errorf("the header and %d zero bytes: replay kept %d bytes, %v", zeros, valid, err)
		}
	}
	// a zero-length record whose checksum is not 0 is no record either
	data := binary.LittleEndian.AppendUint32(bytes.Clone(head), 0)
	data = binary.LittleEndian.AppendUint32(data, 7)
	if _, _, valid, err := journal.Replay(data); err != nil || valid != len(head) {
		t.Errorf("an empty record with a checksum of 7: replay kept %d bytes, %v", valid, err)
	}
	// a crash during the first write: the header cut short, then zeros
	for _, data := range [][]byte{make([]byte, 4096), append([]byte("lease-jour"), make([]byte, 4096)...)} {
		if _, _, valid, err := journal.Replay(data); err != nil || valid != 0 {
			t.Errorf("%q…: replay kept %d bytes, %v", data[:12], valid, err)
		}
	}
}

// Open cuts the 4 Dec shape, keeps the cut bytes beside the journal, and
// the log appends after the header.
func TestOpenKeepsAZeroTail(t *testing.T) {
	h := sampleHistory(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "journal")
	for _, c := range []struct {
		data []byte
		at   int
	}{
		{append([]byte("lease-journal/2\n"), make([]byte, 8)...), 16},
		{append(bytes.Clone(h.data), make([]byte, 4096)...), len(h.data)},
		{append([]byte("lease-jour"), make([]byte, 4096)...), 0},
	} {
		if err := os.WriteFile(path, c.data, 0o600); err != nil {
			t.Fatal(err)
		}
		log, _, _, err := journal.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		torn := log.Torn()
		if torn.At != int64(c.at) || torn.Bytes != int64(len(c.data)-c.at) || filepath.Dir(torn.Copy) != dir {
			t.Fatalf("open of %d bytes: torn %+v, want %d bytes at %d", len(c.data), torn, len(c.data)-c.at, c.at)
		}
		if kept, err := os.ReadFile(torn.Copy); err != nil || !bytes.Equal(kept, c.data[c.at:]) {
			t.Fatalf("%s does not hold the cut bytes: %v", torn.Copy, err)
		}
		if err := log.Append([]core.Effect{core.JournalLease{Lease: fullLease(4)}}, true); err != nil {
			t.Fatal(err)
		}
		log.Close()
		after, _ := os.ReadFile(path)
		if leases, _, valid, err := journal.Replay(after); err != nil || valid != len(after) || len(leases) == 0 {
			t.Fatalf("reopened: %d leases, %d of %d bytes, %v", len(leases), valid, len(after), err)
		}
	}
	copies, _ := filepath.Glob(filepath.Join(dir, "journal.torn-*"))
	if len(copies) != 3 {
		t.Errorf("three cuts kept %d copies: %v", len(copies), copies)
	}
}

// A byte flipped inside a record stops replay before that record.
func TestCorruptRecordStopsReplay(t *testing.T) {
	h := sampleHistory(t)
	start := len("lease-journal/2\n")
	for i, end := range h.bounds {
		for _, at := range []int{start, start + 4, start + 8, (start + end) / 2, end - 1} {
			data := bytes.Clone(h.data)
			data[at] ^= 0x40
			want := start
			if i > 0 {
				want = h.bounds[i-1]
			}
			_, _, valid, err := journal.Replay(data)
			if err != nil || valid != want {
				t.Fatalf("record %d flipped at byte %d: replay kept %d bytes, want %d (%v)", i, at, valid, want, err)
			}
		}
		start = end
	}
	if _, _, _, err := journal.Replay([]byte("not a journal at all")); err == nil {
		t.Fatal("a file that is no journal replayed")
	}
	// A whole, checksummed record that does not decode was written by
	// another format, not cut by a crash: replay refuses rather than drop it
	// and everything after it.
	// A field this release lacks is the same: a newer release, or a renamed
	// core field, wrote it, and zero-filling would lose what it held.
	for _, payload := range []string{
		`{"l":{"State":{"t":"hibernating"}}}`, `{}`, `not json`, `{"l":{"ID":"a-aaaaa"}} {}`,
		`{"l":{"ID":"a-aaaaa","Renamed":1}}`, `{"c":{"ID":"1@1","Quiet":{"t":"held","v":{"Since":1,"Until":2}}}}`,
	} {
		data := bytes.Clone(h.data[:h.bounds[0]])
		data = binary.LittleEndian.AppendUint32(data, uint32(len(payload)))
		data = binary.LittleEndian.AppendUint32(data, crc32.Checksum([]byte(payload), crc32.MakeTable(crc32.Castagnoli)))
		data = append(data, payload...)
		data = append(data, h.data[h.bounds[0]:]...)
		if _, _, _, err := journal.Replay(data); !errors.Is(err, journal.ErrFormat) {
			t.Fatalf("an undecodable record %q replayed: %v", payload, err)
		}
	}
}

// A copy that cannot be made, as on a full disk, stops nothing: Open cuts
// the tail, names why it kept none, and leaves no partial copy.
func TestOpenCutsWhenTheCopyFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal")
	if err := os.WriteFile(path, append([]byte("lease-journal/2\n"), make([]byte, 8)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil { // the folder takes no new file
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	log, _, _, err := journal.Open(path)
	if err != nil {
		t.Fatalf("a copy that failed stopped the start: %v", err)
	}
	log.Close()
	torn := log.Torn()
	if torn.Bytes != 8 || torn.Copy != "" || torn.CopyErr == nil || !strings.Contains(torn.String(), "not kept: ") {
		t.Errorf("torn = %+v, %q", torn, torn)
	}
	if fi, _ := os.Stat(path); fi.Size() != 16 {
		t.Errorf("the journal is %d bytes, want its 16-byte header", fi.Size())
	}
	if copies, _ := filepath.Glob(path + ".torn-*"); len(copies) != 0 {
		t.Errorf("a failed copy left %v", copies)
	}
}

// Open truncates a torn tail, appends after the last valid record, and a
// reopened log replays both; a large log compacts at open to the same state.
func TestOpenTruncatesAndCompacts(t *testing.T) {
	h := sampleHistory(t)
	path := filepath.Join(t.TempDir(), "journal")
	torn := h.data[:h.bounds[len(h.bounds)-1]-3]
	if err := os.WriteFile(path, torn, 0o600); err != nil {
		t.Fatal(err)
	}
	log, leases, calls, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(leases) != 1 || len(calls) != 1 || log.Size() != int64(h.bounds[len(h.bounds)-2]) || log.Torn().Bytes != int64(len(torn)-h.bounds[len(h.bounds)-2]) {
		t.Fatalf("open kept %d leases, %d calls, %d bytes, torn %+v", len(leases), len(calls), log.Size(), log.Torn())
	}
	last := fullLease(4)
	if err := log.Append([]core.Effect{core.JournalLease{Lease: last}}, true); err != nil {
		t.Fatal(err)
	}
	log.Close()
	data, _ := os.ReadFile(path)
	h.check(t, data, "reopened after a torn tail")

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	grow := journal.NewLog(f, int64(len(data))) // a log that never compacts, as a release before running compaction left
	for i := range 3000 {                       // megabytes of one lease's records
		l := fullLease(0)
		l.Epoch = uint64(i)
		if err := grow.Append([]core.Effect{core.JournalLease{Lease: l}}, false); err != nil {
			t.Fatal(err)
		}
	}
	grow.Close()
	before, _ := os.ReadFile(path)
	wantLeases, wantCalls, _, _ := journal.Replay(before)
	log, leases, calls, err = journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	log.Close()
	after, _ := os.ReadFile(path)
	if len(after) >= len(before)/4 || !reflect.DeepEqual(leases, wantLeases) || !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("compaction: %d bytes to %d; same state %v", len(before), len(after), reflect.DeepEqual(leases, wantLeases))
	}
	again, _, _, _ := journal.Replay(after)
	if !reflect.DeepEqual(again, wantLeases) {
		t.Fatal("the compacted log replays to another state")
	}
}

// A running log compacts by the rule Open compacts by, as the executor
// asks after each reduction: a lease rewritten thousands of times, as a
// daemon that stays up for days rewrites its leases, leaves a file near its
// live records. What the log held when it was opened survives the
// rewrite, a tombstone drops its record, and the file replays, and
// reopens, to what was last written.
func TestRunningLogCompacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal")
	busy, gone, kept, held := fullLease(0), fullCall(1), fullLease(2), fullCall(3)
	log, _, _, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append([]core.Effect{core.JournalCall{Call: gone}, core.JournalLease{Lease: kept}, core.JournalCall{Call: held}}, true); err != nil {
		t.Fatal(err)
	}
	log.Close()
	log, _, _, err = journal.Open(path) // kept and the calls are known only from the replay
	if err != nil {
		t.Fatal(err)
	}
	var appended int64
	for i := 0; appended < 8<<20; i++ {
		busy.Epoch = uint64(i)
		before := log.Size()
		recs := []core.Effect{core.JournalLease{Lease: busy}}
		if i == 100 {
			recs = append(recs, core.Tombstone{Call: gone.ID})
		}
		if err := log.Append(recs, false); err != nil {
			t.Fatal(err)
		}
		appended += log.Size() - before
		if err := log.CompactIfDue(); err != nil {
			t.Fatal(err)
		}
		if log.Size() > 2<<20 {
			t.Fatalf("the log reached %d bytes after %d appends: it does not compact while it runs", log.Size(), i+1)
		}
	}
	log.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	leases, calls, valid, err := journal.Replay(data)
	if err != nil || valid != len(data) {
		t.Fatalf("replay: %d of %d bytes, %v", valid, len(data), err)
	}
	wantLeases, wantCalls := []core.Lease{busy, kept}, []core.Call{held}
	slices.SortFunc(wantLeases, func(a, b core.Lease) int { return strings.Compare(string(a.ID), string(b.ID)) })
	if !reflect.DeepEqual(leases, wantLeases) || !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("replay gave %d leases and %d calls, want the busy lease's last record, the kept lease and the held call", len(leases), len(calls))
	}
	reopened, leases2, calls2, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
	if !reflect.DeepEqual(leases2, wantLeases) || !reflect.DeepEqual(calls2, wantCalls) {
		t.Error("a reopened log replays to another state")
	}
}
