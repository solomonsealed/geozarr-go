package icechunksrc

import (
	"context"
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
