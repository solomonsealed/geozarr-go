package geozarr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"

	zarr "github.com/solomonsealed/zarr-go"
)

// Write refuses a dataset before it changes the store. The checks in this
// file are those zarr-go and the store make only once the write reaches
// them, when the dataset to overwrite is gone or some of the arrays to
// append to have grown.

// checkFree makes sure that no node is where the write creates one: at the
// group's path (name "") or at a new variable's. It lists the path once, if
// the store can, and looks only for what is there.
func (w *writer) checkFree(ctx context.Context, name string) error {
	if ls, ok := w.store.(zarr.ListableStore); ok && !w.empty && w.listed == nil {
		prefix := w.path
		if prefix != "" {
			prefix += "/"
		}
		if names, err := ls.ListDir(ctx, prefix); err == nil {
			w.empty = len(names) == 0
			w.listed = map[string]bool{"": true}
			for _, n := range names {
				w.listed[n] = true
			}
		}
	}
	if w.empty || w.listed != nil && !w.listed[name] {
		return nil
	}
	p := w.path
	if name != "" {
		p = joinKey(w.path, name)
	}
	_, err := zarr.Open(ctx, w.store, p, nil)
	switch {
	case err == nil && w.mode == "w":
		return fmt.Errorf("%w: %q, and the store cannot list the keys below it to delete them", zarr.ErrExists, p)
	case err == nil:
		return fmt.Errorf("%w: %q", zarr.ErrExists, p)
	case !errors.Is(err, zarr.ErrNotFound):
		return err
	}
	return nil
}

// plainName matches names that every store has a key for.
var plainName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,99}$`)

// checkName makes sure that the store can hold a new variable of a name. A
// zarr.LocalStore has no key for a backslash, or for more bytes than a file
// name can have, and says so when it is asked for one.
func (w *writer) checkName(ctx context.Context, name string) error {
	docs := []string{"zarr.json"}
	if w.format == 2 {
		docs = []string{".zgroup", ".zarray", ".zattrs", ".zmetadata"}
	}
	switch {
	case slices.Contains(docs, name):
		return fmt.Errorf("geozarr: %q is the name of a metadata document", name)
	case plainName.MatchString(name):
		return nil
	}
	_, _, err := w.store.Get(ctx, joinKey(joinKey(w.path, name), docs[0]), zarr.ByteRange{})
	return err
}

// checkConsolidation makes sure that the store's root can be consolidated
// after the write.
func (w *writer) checkConsolidation(ctx context.Context) error {
	if !w.consolidate {
		return nil
	}
	if _, ok := w.store.(zarr.ListableStore); !ok {
		return fmt.Errorf("geozarr: the store cannot list its keys, which consolidating its metadata needs (see WriteOptions.Consolidated)")
	}
	if w.path == "" || w.mode == "w" || w.mode == "w-" || w.create {
		return nil // creating a group creates the groups above it
	}
	if _, err := zarr.OpenGroup(ctx, w.store, "", nil); err != nil {
		return fmt.Errorf("geozarr: the store's root cannot be consolidated (see WriteOptions.Consolidated): %w", err)
	}
	return nil
}

// checkJSON makes sure that v is written as JSON, and as JSON that reads
// back: an empty json.Number is written as nothing.
func checkJSON(v any) error {
	b, err := marshalPython(v, -1)
	if err != nil {
		return err
	}
	if _, err := parseOrdered(b); err != nil {
		return fmt.Errorf("geozarr: cannot write %T %q as JSON", v, b)
	}
	return nil
}

// checkLength refuses values that are not as many as their shape says.
func checkLength(nd *zarr.NDArray) error {
	have, want := len(nd.Data), nd.Len()*nd.DataType.Size
	if nd.DataType.Variable() {
		have, want = len(nd.Strings), nd.Len()
	}
	if have != want {
		return fmt.Errorf("geozarr: the values do not match their shape %v", nd.Shape)
	}
	return nil
}

// fitExisting makes the values of wv ready for its existing array, and
// refuses what the array cannot take: a new length, a region outside it
// (consolidated metadata can be older than the array), values of another
// type.
func (w *writer) fitExisting(ctx context.Context, wv *writeVar, ev *encVar) error {
	// A copy of the array's metadata, to try the write on.
	doc, err := wv.arr.Metadata().Document()
	if err != nil {
		return err
	}
	name := "zarr.json"
	if wv.arr.ZarrFormat() == 2 {
		name = ".zarray"
	}
	scratch := zarr.NewMemoryStore()
	if err := scratch.Set(ctx, name, doc); err != nil {
		return err
	}
	arr, err := zarr.OpenArray(ctx, scratch, "", w.arrayOptions(ev))
	if err != nil {
		return err
	}
	shape := wv.resize
	if shape == nil {
		shape = arr.Shape()
	}
	if err := arr.Resize(ctx, shape); err != nil {
		return err
	}
	if wv.nd.Len() == 0 {
		return nil // nothing to write, whatever its type
	}
	for i, n := range wv.nd.Shape {
		if wv.start[i]+n > shape[i] {
			return fmt.Errorf("geozarr: values of shape %v at %v do not fit the array's shape %v", wv.nd.Shape, wv.start, shape)
		}
	}
	if t := arr.DataType(); !wv.nd.DataType.Equal(t) {
		// Booleans go to numbers where the attribute dtype says "bool", as
		// xarray stores them for netCDF; NumPy casts them.
		if ev.col == nil || ev.col.dt.kind != 'b' || !numeric(dtypeOf(t)) {
			return fmt.Errorf("%w: the array holds %s, and the values are written as %s", errUnsupported, NumPyType(t), NumPyType(wv.nd.DataType))
		}
		if err := ev.change(func(c *column) error { return c.castTo(c, dtypeOf(t)) }); err != nil {
			return err
		}
		if wv.nd, err = ev.ndarray(); err != nil {
			return err
		}
	}
	chunks := zarr.StoreChunks(trialStore{scratch, w.store}, wv.path, arr.Metadata().ChunkKeyEncoding)
	if arr, err = zarr.NewArrayFromMetadata(arr.Metadata(), chunks, w.arrayOptions(ev)); err != nil {
		return err
	}
	return tryCodecs(ctx, arr, wv)
}

// trialStore keeps metadata documents in memory and drops chunks, to try a
// write on. The chunks of an existing array, which a write can cover in
// part, it reads from store.
type trialStore struct {
	*zarr.MemoryStore
	store zarr.Store // nil for a new array
}

func (s trialStore) Get(ctx context.Context, key string, r zarr.ByteRange) ([]byte, bool, error) {
	if s.store == nil {
		return s.MemoryStore.Get(ctx, key, r)
	}
	return s.store.Get(ctx, key, r)
}

func (s trialStore) Set(ctx context.Context, key string, value []byte) error {
	if !isDocument(key) {
		return nil
	}
	return s.MemoryStore.Set(ctx, key, value)
}

// tryCodecs writes the values of wv to arr, which is their array as the
// write leaves it but in a trialStore, if its codecs could refuse them.
func tryCodecs(ctx context.Context, arr *zarr.Array, wv *writeVar) error {
	m := arr.Metadata()
	codecs := append(m.Codecs[:len(m.Codecs):len(m.Codecs)], m.Filters...)
	if m.Compressor != nil {
		codecs = append(codecs, *m.Compressor)
	}
	size := uint64(m.DataType.Size)
	for _, n := range m.ChunkShape {
		size *= n
	}
	// Blosc takes 2 GiB, and a larger chunk may not fit in memory either.
	if wv.nd.Len() == 0 || takeAll(codecs) && size < math.MaxInt32-16 {
		return nil
	}
	return arr.Write(ctx, wv.start, wv.nd)
}

// takeAll reports whether codecs are known to encode every value of the
// types they accept. Others can refuse one, and say so only when they
// encode it: vlen-utf8 a string that is not UTF-8, delta, cast_value and
// scale_offset a number out of range, bitround more bits than the type has,
// a codec the program registered anything.
func takeAll(codecs []zarr.CodecSpec) bool {
	for _, c := range codecs {
		switch strings.TrimPrefix(c.Name, "numcodecs.") {
		case "bytes", "transpose", "fixedscaleoffset", "quantize", "zstd", "gzip", "zlib", "blosc", "lz4", "bz2", "crc32c":
		case "sharding_indexed":
			var cfg struct {
				Codecs []zarr.CodecSpec `json:"codecs"`
			}
			if json.Unmarshal(c.Configuration, &cfg) != nil || !takeAll(cfg.Codecs) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
