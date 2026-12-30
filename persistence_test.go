// Undo data, restoration and encoding of the records.

package state

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"galben.org/node/internal/block"
	"galben.org/node/internal/protocol"
)

var errTest = errors.New("test failure")

func headersOf(v *View) func(uint64) (block.Header, error) {
	return func(h uint64) (block.Header, error) {
		x, ok := v.Header(h)
		if !ok {
			return x, ErrContext
		}
		return x, nil
	}
}

func restore(v *View) (*View, error) { return Restore(v.Config(), v.Metadata(), headersOf(v), v.Walk) }

// sample connects a block that changes every kind of record.
func sample(t testing.TB) (f fixture, parent, v *View) {
	f = setup(t, protocol.BlockRules{})
	parent = f.next(t, f.next(t, f.initial), f.stake(20_000, 1), f.withdraw(0, 1, 3, Address{2}, 10_000), pay(f.key, 1, 50, Address{3}, 10_000, 1))
	v = f.next(t, parent, f.stake(30_000, 2), f.withdraw(0, 1, 40, Address{4}, 10_000), pay(f.key, 2, 40, Address{5}, 10_000, 3))
	return f, parent, v
}

func TestUndoRestoresParent(t *testing.T) {
	_, parent, v := sample(t)
	keys := v.ChangedKeys()
	if !slices.IsSorted(keys) || len(slices.Compact(slices.Clone(keys))) != len(keys) {
		t.Fatal("changed keys are not unique and sorted")
	}
	for _, prefix := range []string{balance, reserve, deposit, reward, transfer, withdrawal, expiry, fee} {
		if !slices.ContainsFunc(keys, func(k string) bool { return strings.HasPrefix(k, prefix) }) {
			t.Fatal("record kind not covered", prefix)
		}
	}
	before := dump(v)
	data := must(v.UndoData(parent))
	p := must(v.Undo(data))
	if !bytes.Equal(dump(p), dump(parent)) || p.Audit() != nil {
		t.Fatal("undo differs from the parent")
	}
	if !bytes.Equal(dump(v), before) {
		t.Fatal("undo changed the child")
	}
	var visited []string
	if err := DecodeUndo(data, func(r Record) error {
		if r != parent.Record(r.Key) {
			return errTest
		}
		visited = append(visited, r.Key)
		return nil
	}); err != nil || !slices.Equal(visited, keys) {
		t.Fatal("undo records", err)
	}
}

// Restore and Undo do not know which keys their last block changed.
func TestUndoDataRequiresTracking(t *testing.T) {
	f, parent, v := sample(t)
	restored := must(restore(v))
	if data, err := restored.UndoData(parent); err != ErrContext || data != nil {
		t.Fatal("partial undo data", len(data), err)
	}
	rolled := must(v.Undo(must(v.UndoData(parent))))
	if _, err := rolled.UndoData(f.next(t, f.initial)); err != ErrContext {
		t.Fatal("view from undo", err)
	}
	// An untracked parent is enough, and the result is the same.
	next := f.child(restored)
	a, b := must(connect(v, next)), must(connect(restored, next))
	if !bytes.Equal(dump(a), dump(b)) || !bytes.Equal(must(a.UndoData(v)), must(b.UndoData(restored))) {
		t.Fatal("transition from a restored view differs")
	}
}

func TestUndoErrors(t *testing.T) {
	f, parent, v := sample(t)
	for _, p := range []*View{nil, v, f.initial, f.next(t, f.next(t, f.initial))} {
		if _, err := v.UndoData(p); err != ErrParent {
			t.Fatal("wrong parent", err)
		}
	}
	data := must(v.UndoData(parent))
	if _, err := f.initial.Undo(data); err != ErrParent {
		t.Fatal("undo below genesis", err)
	}
	if _, err := v.Undo(data[:MetadataSize-1]); err != ErrParent {
		t.Fatal("short metadata", err)
	}
	if _, err := v.Undo(v.Metadata()); err != ErrParent {
		t.Fatal("metadata of another height", err)
	}
	if _, err := v.Undo(data[:len(data)-1]); err == nil {
		t.Fatal("truncated record")
	}
	broken := bytes.Clone(data)
	broken[MetadataSize-1] ^= 1
	if _, err := v.Undo(broken); err != ErrConservation {
		t.Fatal("unbalanced totals", err)
	}
	if DecodeUndo(data[:MetadataSize-1], nil) == nil || DecodeUndo(data[:len(data)-1], func(Record) error { return nil }) == nil {
		t.Fatal("truncated undo data decoded")
	}
	if err := DecodeUndo(data, func(Record) error { return errTest }); err != errTest {
		t.Fatal(err)
	}
}

func TestRestore(t *testing.T) {
	f, parent, v := sample(t)
	r := must(restore(v))
	if !bytes.Equal(dump(r), dump(v)) || r.Config() != v.Config() || r.Work().Cmp(v.Work()) != 0 {
		t.Fatal("restored view differs")
	}
	p := must(r.Undo(must(v.UndoData(parent))))
	if !bytes.Equal(dump(p), dump(parent)) {
		t.Fatal("undo after restore differs")
	}
	if g := must(restore(f.initial)); !bytes.Equal(dump(g), dump(f.initial)) {
		t.Fatal("restored genesis differs")
	}
}

func TestRestoreRejects(t *testing.T) {
	_, _, v := sample(t)
	header := func(height uint64, change func(*block.Header) error) func(uint64) (block.Header, error) {
		return func(h uint64) (block.Header, error) {
			x, err := headersOf(v)(h)
			if h == height {
				err = change(&x)
			}
			return x, err
		}
	}
	// scan replaces the first record with the prefix.
	scan := func(prefix string, change func(*Record)) func(func(Record) error) error {
		return func(visit func(Record) error) error {
			done := false
			return v.Walk(func(r Record) error {
				if !done && strings.HasPrefix(r.Key, prefix) {
					done = true
					change(&r)
				}
				return visit(r)
			})
		}
	}
	meta := func(change func([]byte)) []byte {
		data := v.Metadata()
		change(data)
		return data
	}
	other := v.Config()
	other.GenesisBlockHash[0] ^= 1
	good, headers, walk := v.Metadata(), headersOf(v), v.Walk
	for _, tc := range []struct {
		name    string
		cfg     protocol.NetworkConfig
		meta    []byte
		headers func(uint64) (block.Header, error)
		scan    func(func(Record) error) error
		want    error
	}{
		{"short metadata", v.Config(), good[1:], headers, walk, ErrConservation},
		{"unbalanced totals", v.Config(), meta(func(b []byte) { b[MetadataSize-1] ^= 1 }), headers, walk, ErrConservation},
		{"another tip", v.Config(), meta(func(b []byte) { b[8] ^= 1 }), headers, walk, ErrParent},
		{"missing header", v.Config(), meta(func(b []byte) { binary.BigEndian.PutUint64(b, v.Height()+1) }), headers, walk, ErrContext},
		{"another genesis", other, good, headers, walk, ErrParent},
		{"wrong height", v.Config(), good, header(2, func(h *block.Header) error { h.Height++; return nil }), walk, ErrParent},
		{"broken link", v.Config(), good, header(1, func(h *block.Header) error { h.Timestamp++; return nil }), walk, ErrParent},
		{"header version", v.Config(), good, header(1, func(h *block.Header) error { h.Version = 0; return nil }), walk, block.ErrFormat},
		{"header error", v.Config(), good, header(1, func(*block.Header) error { return errTest }), walk, errTest},
		{"scan error", v.Config(), good, headers, func(func(Record) error) error { return errTest }, errTest},
		{"invalid key", v.Config(), good, headers, scan(balance, func(r *Record) { r.Key += "x" }), ErrConservation},
		{"absent record", v.Config(), good, headers, scan(balance, func(r *Record) { r.Present = false }), ErrConservation},
		{"altered balance", v.Config(), good, headers, scan(balance, func(r *Record) { r.Value[15] ^= 1 }), ErrConservation},
		{"altered deposit", v.Config(), good, headers, scan(deposit, func(r *Record) { r.Value[15] ^= 1 }), ErrConservation},
		{"altered reward", v.Config(), good, headers, scan(reward, func(r *Record) { r.Value[15] ^= 1 }), ErrConservation},
		{"altered reserve", v.Config(), good, headers, scan(reserve, func(r *Record) { r.Value[15] ^= 1 }), ErrConservation},
	} {
		if r, err := Restore(tc.cfg, tc.meta, tc.headers, tc.scan); r != nil || !errors.Is(err, tc.want) {
			t.Fatal(tc.name, err)
		}
	}
}

// The stored form of a header must keep every field while sharing the key.
func TestHeaderRecord(t *testing.T) {
	raw := make([]byte, block.HeaderSize)
	for i := range raw {
		raw[i] = byte(i%251 + 1)
	}
	var h block.Header
	if _, err := binary.Decode(raw, binary.BigEndian, &h); err != nil {
		t.Fatal(err)
	}
	a := newHeaderRecord(&h, Hash{1})
	if a.header() != h || a.hash != (Hash{1}) {
		t.Fatal("header changed")
	}
	h.Height++
	b := newHeaderRecord(&h, Hash{2})
	if a.publicKey != b.publicKey || a.header().Height == b.header().Height {
		t.Fatal("producer key not shared")
	}
	h.PublicKey[0]++
	if c := newHeaderRecord(&h, Hash{3}); c.publicKey == b.publicKey || c.header() != h || b.header() == h {
		t.Fatal("different producers share a key")
	}
	if size := unsafe.Sizeof(*a); size > 448 {
		t.Fatal("header record size", size)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errTest }

func TestRecordCodec(t *testing.T) {
	a := Address{0, 0xff, 47: 1}
	h := heightKey(1<<56 | 0xff)
	for _, k := range []string{
		accountKey(balance, a), accountKey(reserve, a), accountKey(transfer, a), accountKey(withdrawal, a),
		deposit + h + string(a[:]), reward + h + string(a[:]), expiry + h + accountKey(transfer, a), fee + h,
	} {
		for _, want := range []Record{{k, Amount{0: 0xff, 15: 1}, true}, {k, Amount{}, true}, {k, Amount{}, false}} {
			var buf bytes.Buffer
			if err := WriteRecord(&buf, want); err != nil {
				t.Fatal(err)
			}
			wire := buf.Bytes()
			for n := range wire {
				if _, err := ReadRecord(bytes.NewReader(wire[:n])); err == nil {
					t.Fatal("truncated record", k[:1], n)
				}
			}
			reader := bytes.NewReader(append(bytes.Clone(wire), 0))
			if got, err := ReadRecord(reader); err != nil || got != want || reader.Len() != 1 {
				t.Fatal("round trip", k[:1], err)
			}
			for i, value := range map[int]byte{0: wire[0] - 1, 1: 2, 2: 'z'} {
				changed := bytes.Clone(wire)
				changed[i] = value
				if _, err := ReadRecord(bytes.NewReader(changed)); err == nil {
					t.Fatal("malformed record", k[:1], i)
				}
			}
		}
		if WriteRecord(io.Discard, Record{Key: k + "x"}) == nil || WriteRecord(failingWriter{}, Record{Key: k}) != errTest {
			t.Fatal("write error ignored", k[:1])
		}
	}
	if _, err := ReadRecord(bytes.NewReader([]byte{59, 1})); err == nil || validKey("") {
		t.Fatal("invalid key length")
	}
}
