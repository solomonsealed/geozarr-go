package geozarr

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	zarr "github.com/solomonsealed/zarr-go"
)

// An append lengthens several arrays, and readers refuse a group whose
// arrays disagree on the length of a dimension. So Write stores the values
// first, beyond the length that the arrays have in the store, where no
// reader looks, and keeps the metadata documents back until all values are
// there. Consolidated metadata is replaced last: readers that go by it see
// the old length, and then the new one, with a single document. The others
// find different lengths while the documents of the arrays are replaced.
// xarray lengthens each array before it writes its values. The store is the
// same in the end.

// A stage is the store that an append writes through. Chunks go to the
// store at once, and metadata documents, of which an append deletes none,
// when publish is called.
type stage struct {
	zarr.WritableStore
	mu   sync.Mutex
	docs map[string][]byte // the documents kept back
	keys []string          // their keys, in the order of their first Set
	old  map[string][]byte // the documents that were read, nil if there is none
	gone map[string]bool   // documents that Get does not find (see forget)
	err  error             // the last failure of the store to read or list them
}

// A listableStage is a stage of a store that can list its keys.
type listableStage struct {
	*stage
	list zarr.ListableStore
}

// newStage returns a stage of store, and the same as a store to write to.
func newStage(store zarr.WritableStore) (*stage, zarr.WritableStore) {
	s := &stage{WritableStore: store, docs: map[string][]byte{}, old: map[string][]byte{}, gone: map[string]bool{}}
	if list, ok := store.(zarr.ListableStore); ok {
		return s, listableStage{s, list}
	}
	return s, s
}

func isDocument(key string) bool {
	switch path.Base(key) {
	case "zarr.json", ".zarray", ".zattrs", ".zgroup", ".zmetadata":
		return true
	}
	return false
}

func (s *stage) Get(ctx context.Context, key string, r zarr.ByteRange) ([]byte, bool, error) {
	if !isDocument(key) {
		return s.WritableStore.Get(ctx, key, r)
	}
	s.mu.Lock()
	doc, ok := s.docs[key]
	gone := s.gone[key]
	s.mu.Unlock()
	switch {
	case ok:
		return byteRange(doc, r), true, nil
	case gone:
		return nil, false, nil
	}
	doc, ok, err := s.WritableStore.Get(ctx, key, r)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err != nil:
		s.err = err
	case !ok:
		s.old[key] = nil
	case r.IsFull():
		s.old[key] = slices.Clone(doc)
	}
	return doc, ok, err
}

func (s *stage) Set(ctx context.Context, key string, value []byte) error {
	if !isDocument(key) {
		return s.WritableStore.Set(ctx, key, value)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.docs[key]; !ok {
		s.keys = append(s.keys, key)
	}
	s.docs[key] = slices.Clone(value)
	return nil
}

func (s listableStage) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.list.List(ctx, prefix)
	return s.listed(keys, err, func(key string) (string, bool) { return key, strings.HasPrefix(key, prefix) })
}

func (s listableStage) ListDir(ctx context.Context, prefix string) ([]string, error) {
	names, err := s.list.ListDir(ctx, prefix)
	return s.listed(names, err, func(key string) (string, bool) {
		rest, ok := strings.CutPrefix(key, prefix)
		name, _, _ := strings.Cut(rest, "/")
		return name, ok
	})
}

// listed adds the documents kept back to a listing of the store.
func (s *stage) listed(names []string, err error, name func(key string) (string, bool)) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.err = err
		return nil, err
	}
	for _, key := range s.keys {
		if n, ok := name(key); ok {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// forget makes the node at path free to create if its documents are those
// that want has for it. publish then finds nothing to change in them.
func (s *stage) forget(ctx context.Context, want *zarr.MemoryStore, path string) bool {
	keys, err := want.List(ctx, path+"/")
	if err != nil {
		return false
	}
	keys = slices.DeleteFunc(keys, func(key string) bool { return !isDocument(key) })
	for _, key := range keys {
		if doc, ok, err := want.Get(ctx, key, zarr.ByteRange{}); err != nil || !ok || !bytes.Equal(doc, s.old[key]) {
			return false
		}
	}
	for _, key := range keys {
		s.gone[key] = true
	}
	return len(keys) > 0
}

// publish stores the documents kept back for the group at path. If the
// store fails, publish puts back what it has replaced, so that an append
// that fails has changed no length.
func (s *stage) publish(ctx context.Context, path string) error {
	for _, key := range s.keys {
		if _, ok := s.old[key]; !ok {
			old, _, err := s.WritableStore.Get(ctx, key, zarr.ByteRange{})
			if err != nil {
				return fmt.Errorf("geozarr: reading %s: %w", key, err)
			}
			s.old[key] = old
		}
	}
	keys := slices.DeleteFunc(slices.Clone(s.keys), func(key string) bool { return s.old[key] != nil && bytes.Equal(s.old[key], s.docs[key]) })
	// What decides on the length for readers comes last. The documents of a
	// node stay in zarr-go's order, the one that makes it a node last.
	depth := strings.Count(joinKey(path, "zarr.json"), "/")
	order := func(key string) int {
		at, summary := strings.Count(key, "/"), []byte(`"consolidated_metadata"`)
		switch {
		case at > depth:
			return 1 // an array
		case !strings.HasSuffix(key, ".zmetadata") && !bytes.Contains(s.docs[key], summary) && !bytes.Contains(s.old[key], summary):
			return 0 // a group without consolidated metadata, before and after
		case at < depth:
			return 2 // the consolidated metadata of a group above
		}
		return 3 // that of the group itself
	}
	slices.SortStableFunc(keys, func(a, b string) int { return order(a) - order(b) })
	for i, key := range keys {
		err := s.WritableStore.Set(ctx, key, s.docs[key])
		if err == nil {
			continue
		}
		if failed := s.restore(ctx, keys[:i+1]); failed != nil {
			return fmt.Errorf("geozarr: storing %s: %w; putting back the metadata stored before it failed too (%w): unless the dataset has its new length, append the same values again", key, err, failed)
		}
		return fmt.Errorf("geozarr: storing %s: %w", key, err)
	}
	return nil
}

// restore puts back what the store had for keys, the last one first, also
// after ctx was cancelled. If some cannot be put back, it goes on with the
// others and returns the first error.
func (s *stage) restore(ctx context.Context, keys []string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	var failed error
	for _, key := range slices.Backward(keys) {
		var err error
		if old := s.old[key]; old != nil {
			err = s.WritableStore.Set(ctx, key, old)
		} else {
			err = s.WritableStore.Delete(ctx, key)
		}
		if failed == nil {
			failed = err
		}
	}
	return failed
}

// resume lets an append that was interrupted be repeated. If the program or
// the store stopped while publish replaced the documents, some arrays are
// longer than the others, or all are longer than the consolidated metadata
// says, by the values that are appended now. The append then starts where
// the interrupted one did. An array that is longer than others can miss some
// of the values: in an Icechunk session, with xarray, and in versions before
// this order, arrays grow before their values are stored.
func (w *writer) resume(ctx context.Context) error {
	a := w.opts.AppendDim
	var grown []*writeVar
	var lengths []uint64
	for _, wv := range w.vars {
		if wv.resize != nil {
			grown = append(grown, wv)
			lengths = append(lengths, wv.start[slices.Index(wv.dims, a)])
		}
	}
	if len(grown) == 0 {
		return nil
	}
	start := slices.Min(lengths)
	apart := slices.Max(lengths) > start
	if !apart {
		if start <= w.existing.Dims[a] {
			return nil // the usual case
		}
		start = w.existing.Dims[a]
	}
	end := start + w.dims[a]
	for i, wv := range grown {
		if lengths[i] == start {
			continue
		}
		same := lengths[i] == end
		if same {
			at := slices.Clone(wv.start)
			at[slices.Index(wv.dims, a)] = start
			stored, err := wv.arr.Read(ctx, at, wv.nd.Shape)
			if err != nil {
				return fmt.Errorf("%w (variable %q)", err, wv.name)
			}
			nd, err := readBack(ctx, wv.arr, at, wv.nd)
			if err != nil {
				return fmt.Errorf("%w (variable %q)", err, wv.name)
			}
			if apart {
				addMissing(stored, nd, wv.arr.FillValue())
			}
			same = sameValues(stored, nd)
		}
		switch {
		case !same && apart:
			return fmt.Errorf("geozarr: dimension %q has length %d in %q and %d in others, and the values beyond are not those to append: repeat the append that was interrupted, or resize the array", a, lengths[i], wv.name, start)
		case !same:
			return nil // another program has appended without consolidating
		}
	}
	for _, wv := range grown {
		axis := slices.Index(wv.dims, a)
		wv.start[axis], wv.resize[axis] = start, end
	}
	return nil
}

// readBack returns the values that arr would give back for nd at start.
// Codecs such as bitround change them.
func readBack(ctx context.Context, arr *zarr.Array, start []uint64, nd *zarr.NDArray) (*zarr.NDArray, error) {
	m := arr.Metadata()
	scratch, err := zarr.NewArrayFromMetadata(m, zarr.StoreChunks(zarr.NewMemoryStore(), "", m.ChunkKeyEncoding), nil)
	if err != nil {
		return nil, err
	}
	if err := scratch.Write(ctx, start, nd); err != nil {
		return nil, err
	}
	return scratch.Read(ctx, start, nd.Shape)
}

// addMissing replaces the values of stored that are fill, which is what was
// not written reads as, by those of nd.
func addMissing(stored, nd, fill *zarr.NDArray) {
	for i, s := range stored.Strings {
		if s == fill.Strings[0] {
			stored.Strings[i] = nd.Strings[i]
		}
	}
	size := len(fill.Data)
	for i := 0; size > 0 && i < len(stored.Data); i += size {
		if bytes.Equal(stored.Data[i:i+size], fill.Data) {
			copy(stored.Data[i:i+size], nd.Data[i:])
		}
	}
}

// sameValues reports whether two arrays hold the same values. NaN is the
// same as any other NaN: chunks that hold only NaN are not stored.
func sameValues(a, b *zarr.NDArray) bool {
	if bytes.Equal(a.Data, b.Data) {
		return slices.Equal(a.Strings, b.Strings)
	}
	dt := dtypeOf(a.DataType)
	if dt.kind != 'f' && dt.kind != 'c' {
		return false
	}
	x, err1 := columnOf(a, dt)
	y, err2 := columnOf(b, dt)
	if err1 != nil || err2 != nil {
		return false
	}
	same := func(x, y float64) bool { return x == y || x != x && y != y }
	return slices.EqualFunc(x.f, y.f, same) &&
		slices.EqualFunc(x.c, y.c, func(x, y complex128) bool { return same(real(x), real(y)) && same(imag(x), imag(y)) })
}
