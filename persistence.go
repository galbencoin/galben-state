package state

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	"sort"

	"galben.org/node/internal/block"
	"galben.org/node/internal/protocol"
	"galben.org/node/internal/storage"
	"galben.org/node/internal/storage/memory"
)

// Only the unpublished transition records writes. All intermediate views still
// use the immutable tree, including range scans during expiry and maturation.
type tracked struct {
	storage.View[Amount]
	keys map[string]struct{}
}

func (t tracked) Put(k string, n Amount) storage.View[Amount] {
	t.keys[k] = struct{}{}
	t.View = t.View.Put(k, n)
	return t
}

func (t tracked) Delete(k string) storage.View[Amount] {
	t.keys[k] = struct{}{}
	t.View = t.View.Delete(k)
	return t
}

type Record struct {
	Key     string
	Value   Amount
	Present bool
}

func (v *View) Record(k string) Record { n, ok := v.records.Get(k); return Record{k, n, ok} }
func (v *View) Walk(fn func(Record) error) error {
	var err error
	v.records.Range("", "\xff", func(k string, n Amount) bool { err = fn(Record{k, n, true}); return err == nil })
	return err
}

// ChangedKeys lists the keys written by the block that produced this view.
// Only a view returned by Finish tracks them. For any other view the list is
// empty, which does not mean that nothing changed.
func (v *View) ChangedKeys() []string {
	keys := make([]string, 0, len(v.changed))
	for k := range v.changed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Metadata stores unsigned counters at fixed widths. Height is uint64 and the
// total v1 issuance is below 2^128, even at the last representable height.
const MetadataSize = 8 + 64 + 80 + 5*16

func (v *View) Metadata() []byte {
	data := make([]byte, MetadataSize)
	binary.BigEndian.PutUint64(data, v.height)
	copy(data[8:], v.tip[:])
	v.work.FillBytes(data[72:152])
	for i, n := range []*big.Int{v.totals.issued, v.totals.available, v.totals.locked, v.totals.immature, v.totals.reserved} {
		n.FillBytes(data[152+i*16 : 168+i*16])
	}
	return data
}

func (v *View) loadMetadata(data []byte) error {
	if len(data) != MetadataSize {
		return ErrConservation
	}
	v.height = binary.BigEndian.Uint64(data)
	copy(v.tip[:], data[8:72])
	v.work = new(big.Int).SetBytes(data[72:152])
	v.totals = newTotals()
	for i, n := range []*big.Int{v.totals.issued, v.totals.available, v.totals.locked, v.totals.immature, v.totals.reserved} {
		n.SetBytes(data[152+i*16 : 168+i*16])
	}
	return v.totals.check()
}

// Restore reads the confirmed local generation of previously validated records.
func Restore(cfg protocol.NetworkConfig, meta []byte, header func(uint64) (block.Header, error), scan func(func(Record) error) error) (*View, error) {
	v := &View{config: cfg, headers: memory.New[*headerRecord](), records: memory.New[Amount]()}
	if err := v.loadMetadata(meta); err != nil {
		return nil, err
	}
	var last Hash
	for i := uint64(0); ; i++ {
		h, err := header(i)
		if err != nil {
			return nil, err
		}
		hash, err := h.Hash()
		if err != nil {
			return nil, err
		}
		if h.Height != i || h.PreviousBlockHash != last || (i == 0 && hash != cfg.GenesisBlockHash) {
			return nil, ErrParent
		}
		v.headers = v.headers.Put(heightKey(i), newHeaderRecord(&h, hash))
		last = hash
		if i == v.height {
			break
		}
	}
	if last != v.tip {
		return nil, ErrParent
	}
	err := scan(func(r Record) error {
		if !r.Present || !validKey(r.Key) {
			return ErrConservation
		}
		v.records = v.records.Put(r.Key, r.Value)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err = v.Audit(); err != nil {
		return nil, err
	}
	return v, nil
}

func validKey(k string) bool {
	if len(k) == 0 {
		return false
	}
	switch k[:1] {
	case balance, reserve, transfer, withdrawal:
		return len(k) == 49
	case deposit, reward:
		return len(k) == 57
	case expiry:
		return len(k) == 58
	case fee:
		return len(k) == 9
	}
	return false
}

func WriteRecord(w io.Writer, r Record) error {
	if !validKey(r.Key) {
		return ErrConservation
	}
	var buf [76]byte
	buf[0] = byte(len(r.Key))
	if r.Present {
		buf[1] = 1
	}
	copy(buf[2:], r.Key)
	copy(buf[2+len(r.Key):], r.Value[:])
	_, err := w.Write(buf[:18+len(r.Key)])
	return err
}

func ReadRecord(r io.Reader) (Record, error) {
	var buf [76]byte
	if _, err := io.ReadFull(r, buf[:2]); err != nil {
		return Record{}, err
	}
	n := int(buf[0])
	if n > 58 || buf[1] > 1 {
		return Record{}, ErrConservation
	}
	if _, err := io.ReadFull(r, buf[2:18+n]); err != nil {
		return Record{}, io.ErrUnexpectedEOF
	}
	k := string(buf[2 : 2+n])
	if !validKey(k) {
		return Record{}, ErrConservation
	}
	return Record{k, Amount(buf[2+n : 18+n]), buf[1] == 1}, nil
}

// UndoData records the parent's old value (including absence) exactly once.
// It requires the view returned by Finish. A view from Restore or Undo has no
// record of its changes, so it returns ErrContext instead of partial data.
func (v *View) UndoData(parent *View) ([]byte, error) {
	if parent == nil || v.height != parent.height+1 {
		return nil, ErrParent
	}
	h, ok := v.Header(v.height)
	if !ok || h.PreviousBlockHash != parent.tip {
		return nil, ErrParent
	}
	if v.changed == nil {
		return nil, ErrContext
	}
	buf := bytes.NewBuffer(parent.Metadata())
	for _, k := range v.ChangedKeys() {
		if err := WriteRecord(buf, parent.Record(k)); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

func (v *View) Undo(data []byte) (*View, error) {
	if len(data) < MetadataSize || v.height == 0 {
		return nil, ErrParent
	}
	p := *v
	if err := p.loadMetadata(data[:MetadataSize]); err != nil {
		return nil, err
	}
	h, _ := v.Header(v.height)
	if p.height+1 != v.height || p.tip != h.PreviousBlockHash {
		return nil, ErrParent
	}
	p.headers = v.headers.Delete(heightKey(v.height))
	p.changed = nil
	reader := bytes.NewReader(data[MetadataSize:])
	for reader.Len() > 0 {
		r, err := ReadRecord(reader)
		if err != nil {
			return nil, err
		}
		if r.Present {
			p.records = p.records.Put(r.Key, r.Value)
		} else {
			p.records = p.records.Delete(r.Key)
		}
	}
	if err := p.totals.check(); err != nil {
		return nil, err
	}
	return &p, nil
}

// DecodeUndo visits only the keys changed by a disconnected block.
func DecodeUndo(data []byte, visit func(Record) error) error {
	if len(data) < MetadataSize {
		return errors.New("short undo data")
	}
	reader := bytes.NewReader(data[MetadataSize:])
	for reader.Len() > 0 {
		r, err := ReadRecord(reader)
		if err != nil {
			return err
		}
		if err = visit(r); err != nil {
			return err
		}
	}
	return nil
}
