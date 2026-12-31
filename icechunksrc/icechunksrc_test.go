package icechunksrc

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	geozarr "github.com/solomonsealed/geozarr-go"
	icechunk "github.com/solomonsealed/icechunk-go"
	"github.com/solomonsealed/icechunk-go/icezarr"
	"github.com/solomonsealed/icechunk-go/storage"
	zarr "github.com/solomonsealed/zarr-go"
)

func TestOpen(t *testing.T) {
	ctx := context.Background()
	repo, err := icechunk.Create(ctx, storage.NewMemory(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	w, err := repo.WritableSession(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	attrs := map[string]any{"title": "grid", "proj:code": "EPSG:32633"}
	if err := w.CreateGroup(ctx, "/", attrs); err != nil {
		t.Fatal(err)
	}
	if err := w.CreateGroup(ctx, "/r20m", nil); err != nil {
		t.Fatal(err)
	}
	x, err := icezarr.CreateArray(ctx, w, "/x", zarr.ArraySpec{Shape: []uint64{3}, DataType: "float64", DimensionNames: []string{"x"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	nd, _ := zarr.FromSlice([]uint64{3}, []float64{500005, 500015, 500025})
	if err := x.Write(ctx, []uint64{0}, nd); err != nil {
		t.Fatal(err)
	}
	if _, err := icezarr.CreateArray(ctx, w, "/b02", zarr.ArraySpec{Shape: []uint64{2, 3}, DataType: "uint16", DimensionNames: []string{"y", "x"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Commit(ctx, "test data", nil); err != nil {
		t.Fatal(err)
	}

	s, err := repo.ReadonlySession(ctx, icechunk.AtBranch("main"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := Source(s).Group(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(info.Arrays, []string{"b02", "x"}) || !slices.Equal(info.Groups, []string{"r20m"}) || info.Attributes["title"] != "grid" {
		t.Errorf("root group %+v", info)
	}
	ds, err := Open(ctx, s, "")
	if err != nil {
		t.Fatal(err)
	}
	if ds.Dims["x"] != 3 || ds.Dims["y"] != 2 || !slices.Equal(ds.Coords, []string{"x"}) || !slices.Equal(ds.DataVars, []string{"b02"}) {
		t.Errorf("dataset dims %v, coords %v, data vars %v", ds.Dims, ds.Coords, ds.DataVars)
	}
	d, err := ds.Variable("x").Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if f, _ := d.Float64s(); !slices.Equal(f, []float64{500005, 500015, 500025}) {
		t.Errorf("x = %v", f)
	}
	sub, err := Open(ctx, s, "r20m")
	if err != nil || len(sub.Variables) != 0 {
		t.Errorf("r20m: %v, %v", sub, err)
	}
	if _, err := Open(ctx, s, "b02"); err == nil {
		t.Error("opening an array as a group succeeded")
	}
}

// Store lists keys by any prefix, as zarr-go expects of a listable store,
// including prefixes inside an array's chunk keys.
func TestStoreListsChunkPrefixes(t *testing.T) {
	ctx := context.Background()
	repo, err := icechunk.Create(ctx, storage.NewMemory(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	w, err := repo.WritableSession(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	a, err := icezarr.CreateArray(ctx, w, "/b02", zarr.ArraySpec{Shape: []uint64{2, 4}, ChunkShape: []uint64{1, 2}, DataType: "uint16"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	nd, _ := zarr.FromSlice([]uint64{2, 4}, []uint16{1, 2, 3, 4, 5, 6, 7, 8})
	if err := a.Write(ctx, []uint64{0, 0}, nd); err != nil {
		t.Fatal(err)
	}
	for prefix, want := range map[string][]string{
		"b02/":     {"b02/c/0/0", "b02/c/0/1", "b02/c/1/0", "b02/c/1/1", "b02/zarr.json"},
		"b02/c/":   {"b02/c/0/0", "b02/c/0/1", "b02/c/1/0", "b02/c/1/1"},
		"b02/c/1/": {"b02/c/1/0", "b02/c/1/1"},
		"b02/c/1":  {"b02/c/1/0", "b02/c/1/1"},
	} {
		got, err := Store(w).List(ctx, prefix)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("List(%q) = %q, %v; want %q", prefix, got, err, want)
		}
	}
}

// Store reads byte ranges of a value (suffixes included, and ranges past
// its end refused), deletes keys and prefixes, and refuses changes to a
// read-only session.
func TestStoreRangesAndDeletes(t *testing.T) {
	ctx := context.Background()
	repo, err := icechunk.Create(ctx, storage.NewMemory(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	w, err := repo.WritableSession(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	a, err := icezarr.CreateArray(ctx, w, "/b02", zarr.ArraySpec{Shape: []uint64{2, 4}, ChunkShape: []uint64{1, 2}, DataType: "uint16"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	nd, _ := zarr.FromSlice([]uint64{2, 4}, []uint16{1, 2, 3, 4, 5, 6, 7, 8})
	if err := a.Write(ctx, []uint64{0, 0}, nd); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Commit(ctx, "b02", nil); err != nil {
		t.Fatal(err)
	}

	r, err := repo.ReadonlySession(ctx, icechunk.AtBranch("main"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"b02/zarr.json", "b02/c/0/1"} {
		full, ok, err := Store(r).Get(ctx, key, zarr.ByteRange{})
		if err != nil || !ok || len(full) < 4 {
			t.Fatalf("Get(%q) = %d bytes, %v, %v", key, len(full), ok, err)
		}
		n := int64(len(full))
		for _, c := range []struct {
			r    zarr.ByteRange
			want []byte
		}{
			{zarr.ByteRange{Offset: 1, Length: 2}, full[1:3]},
			{zarr.ByteRange{Offset: 2}, full[2:]},
			{zarr.ByteRange{Offset: -3}, full[n-3:]},
			{zarr.ByteRange{Offset: -n}, full},
			{zarr.ByteRange{Offset: n}, []byte{}},
		} {
			got, ok, err := Store(r).Get(ctx, key, c.r)
			if err != nil || !ok || !slices.Equal(got, c.want) {
				t.Errorf("Get(%q, %v) = %q, %v, %v; want %q", key, c.r, got, ok, err, c.want)
			}
		}
		for _, past := range []zarr.ByteRange{{Offset: n + 1}, {Offset: n - 1, Length: 2}, {Offset: -n - 1}} {
			if got, _, err := Store(r).Get(ctx, key, past); err == nil {
				t.Errorf("Get(%q, %v) of a %d-byte value = %q, no error", key, past, n, got)
			}
		}
	}

	for op, err := range map[string]error{
		"Set":       Store(r).Set(ctx, "b02/c/0/0", []byte{0}),
		"Delete":    Store(r).Delete(ctx, "b02/c/0/0"),
		"DeleteDir": Store(r).DeleteDir(ctx, "b02"),
	} {
		if !errors.Is(err, zarr.ErrReadOnly) {
			t.Errorf("%s on a read-only session: %v, want zarr.ErrReadOnly", op, err)
		}
	}
	if keys, err := Store(r).List(ctx, "b02/"); err != nil || len(keys) != 5 {
		t.Errorf("after the refused changes, b02 holds %q, %v", keys, err)
	}

	w, err = repo.WritableSession(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := Store(w).Delete(ctx, "b02/c/0/0"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Store(w).Get(ctx, "b02/c/0/0", zarr.ByteRange{}); ok || err != nil {
		t.Errorf("deleted chunk: found %v, %v", ok, err)
	}
	if keys, err := Store(w).List(ctx, "b02/c/"); err != nil || !slices.Equal(keys, []string{"b02/c/0/1", "b02/c/1/0", "b02/c/1/1"}) {
		t.Errorf("after deleting a chunk: %q, %v", keys, err)
	}
	if err := Store(w).DeleteDir(ctx, "b02"); err != nil {
		t.Fatal(err)
	}
	if keys, err := Store(w).List(ctx, ""); err != nil || !slices.Equal(keys, []string{"zarr.json"}) {
		t.Errorf("after deleting b02: %q, %v", keys, err)
	}
}

// Writing a dataset in mode "w" over one committed earlier replaces it:
// variables it no longer has are gone, with their chunks, and the others
// hold only the new values.
func TestWriteOverwrites(t *testing.T) {
	ctx := context.Background()
	repo, err := icechunk.Create(ctx, storage.NewMemory(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	dataset := func(names []string, nx int) *geozarr.DatasetSpec {
		x := make([]float64, nx)
		for i := range x {
			x[i] = 500005 + 10*float64(i)
		}
		xs, _ := zarr.FromSlice([]uint64{uint64(nx)}, x)
		ds := &geozarr.DatasetSpec{Variables: []*geozarr.VariableSpec{
			{Name: "x", Dims: []string{"x"}, Data: &geozarr.Data{Values: xs}},
		}}
		for k, name := range names {
			v := make([]float64, nx)
			for i := range v {
				v[i] = float64(10*k + i)
			}
			nd, _ := zarr.FromSlice([]uint64{uint64(nx)}, v)
			ds.Variables = append(ds.Variables, &geozarr.VariableSpec{Name: name, Dims: []string{"x"}, Data: &geozarr.Data{Values: nd}})
		}
		return ds
	}
	for _, step := range []struct {
		ds   *geozarr.DatasetSpec
		mode string
	}{{dataset([]string{"b02", "b03"}, 4), ""}, {dataset([]string{"b04"}, 2), "w"}} {
		w, err := repo.WritableSession(ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		if err := Write(ctx, w, "", step.ds, &geozarr.WriteOptions{Mode: step.mode}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Commit(ctx, "write in mode "+step.mode, nil); err != nil {
			t.Fatal(err)
		}
	}

	s, err := repo.ReadonlySession(ctx, icechunk.AtBranch("main"))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := Open(ctx, s, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ds.DataVars, []string{"b04"}) || ds.Dims["x"] != 2 {
		t.Errorf("data vars %v, dims %v", ds.DataVars, ds.Dims)
	}
	d, err := ds.Variable("b04").Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if f, _ := d.Float64s(); !slices.Equal(f, []float64{0, 1}) {
		t.Errorf("b04 = %v", f)
	}
	keys, err := Store(s).List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if strings.HasPrefix(k, "b02/") || strings.HasPrefix(k, "b03/") {
			t.Errorf("key %s of the replaced dataset is still there", k)
		}
	}
}

// failStore fails every Set of a key under prefix.
type failStore struct {
	*icezarr.Store
	prefix string
}

func (s failStore) Set(ctx context.Context, key string, value []byte) error {
	if strings.HasPrefix(key, s.prefix) {
		return errors.New("injected failure")
	}
	return s.Store.Set(ctx, key, value)
}

// A session refuses chunks outside an array, so in appends to it the arrays
// grow before their values are stored. An append that failed for want of a
// chunk can be repeated in the same session.
func TestAppend(t *testing.T) {
	ctx := context.Background()
	repo, err := icechunk.Create(ctx, storage.NewMemory(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"time", "a", "b"}
	steps := func(start, n int) *geozarr.DatasetSpec {
		v := make([]float64, n)
		for i := range v {
			v[i] = float64(start + i)
		}
		nd, _ := zarr.FromSlice([]uint64{uint64(n)}, v)
		ds := &geozarr.DatasetSpec{}
		for _, name := range names {
			ds.Variables = append(ds.Variables, &geozarr.VariableSpec{Name: name, Dims: []string{"time"}, Data: &geozarr.Data{Values: nd}, Encoding: map[string]any{"chunks": []int{4}}})
		}
		return ds
	}
	no := false
	for i, write := range []func(*icechunk.Session) error{
		func(s *icechunk.Session) error { return Write(ctx, s, "", steps(0, 6), nil) },
		func(s *icechunk.Session) error {
			return Write(ctx, s, "", steps(6, 5), &geozarr.WriteOptions{AppendDim: "time"})
		},
		func(s *icechunk.Session) error {
			opts := &geozarr.WriteOptions{AppendDim: "time", Consolidated: &no}
			if err := geozarr.Write(ctx, failStore{icezarr.NewStore(s), "a/c/"}, "", steps(11, 3), opts); err == nil || !strings.Contains(err.Error(), `variable "a"`) {
				t.Errorf("got %v, want the injected failure on variable \"a\"", err)
			}
			return geozarr.Write(ctx, icezarr.NewStore(s), "", steps(11, 3), opts)
		},
	} {
		w, err := repo.WritableSession(ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		if err := write(w); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		if _, err := w.Commit(ctx, "write", nil); err != nil {
			t.Fatal(err)
		}
	}
	s, err := repo.ReadonlySession(ctx, icechunk.AtBranch("main"))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := Open(ctx, s, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		d, err := ds.Variable(name).Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if f, _ := d.Float64s(); !slices.Equal(f, []float64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}) {
			t.Errorf("%s = %v", name, f)
		}
	}
}
