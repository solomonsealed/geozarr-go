package geozarr_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// ints is a one-dimensional int32 variable.
func ints(t *testing.T, name, dim string, values ...int32) *geo.VariableSpec {
	t.Helper()
	a, err := zarr.FromSlice([]uint64{uint64(len(values))}, values)
	if err != nil {
		t.Fatal(err)
	}
	return &geo.VariableSpec{Name: name, Dims: []string{dim}, Data: &geo.Data{Values: a}}
}

// snapshot returns every key of a store with its bytes.
func snapshot(t *testing.T, s *zarr.MemoryStore) map[string]string {
	t.Helper()
	ctx := context.Background()
	keys, err := s.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, key := range keys {
		b, ok, err := s.Get(ctx, key, zarr.ByteRange{})
		if err != nil || !ok {
			t.Fatalf("get %s failed (found %t, err %v)", key, ok, err)
		}
		out[key] = string(b)
	}
	return out
}

// changedKeys lists the keys whose bytes differ between two snapshots,
// with those only in before marked "-".
func changedKeys(before, after map[string]string) []string {
	var changed []string
	for k, v := range after {
		if b, ok := before[k]; !ok || b != v {
			changed = append(changed, k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			changed = append(changed, "-"+k)
		}
	}
	slices.Sort(changed)
	return changed
}

// values reads a variable of the group at path.
func values(t *testing.T, s zarr.Store, path, name string) []float64 {
	t.Helper()
	ctx := context.Background()
	ds, err := geo.Open(ctx, geo.StoreSource(s), path)
	if err != nil {
		t.Fatal(err)
	}
	v := ds.Variable(name)
	if v == nil {
		t.Fatalf("no variable %q", name)
	}
	d, err := v.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f, err := d.Values.Float64s()
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// A write Write refuses leaves every key of the store as it was, and the
// dataset still opens. Some of these xarray refuses too, after changing
// the store; the dimension checks are Go's own.
func TestRejectedWritesPreserveStore(t *testing.T) {
	ctx := t.Context()
	ds := func(vars ...*geo.VariableSpec) *geo.DatasetSpec { return &geo.DatasetSpec{Variables: vars} }
	with := func(v *geo.VariableSpec, attrs geo.Attrs, enc map[string]any) *geo.VariableSpec {
		v.Attrs, v.Encoding = attrs, enc
		return v
	}
	for _, format := range []int{2, 3} {
		cases := []struct {
			name string
			ds   *geo.DatasetSpec
			opts geo.WriteOptions
			want string // in the error
		}{
			{"coordinates in attributes and encoding", ds(with(ints(t, "data", "x", 9, 10), geo.NewAttrs("coordinates", "x"), map[string]any{"coordinates": "x"})),
				geo.WriteOptions{Mode: "w"}, "'coordinates' found in both"},
			{"duplicate variable names, mode a", ds(ints(t, "n1", "y", 1), ints(t, "dup", "y", 1), ints(t, "dup", "y", 4)),
				geo.WriteOptions{Mode: "a"}, `variable name "dup" appears more than once`},
			{"duplicate variable names, mode w", ds(ints(t, "x", "x", 1, 2), ints(t, "dup", "x", 3, 4), ints(t, "dup", "x", 5, 6)),
				geo.WriteOptions{Mode: "w"}, `variable name "dup" appears more than once`},
			{"duplicate variable names, region", ds(ints(t, "data", "x", 9), ints(t, "data", "x", 10)), geo.WriteOptions{Region: map[string][2]int{"x": {0, 1}}},
				`variable name "data" appears more than once`},
			{"slash in a variable name, mode a", ds(ints(t, "s", "y", 50), ints(t, "sub/new", "y", 1)), geo.WriteOptions{Mode: "a"}, `invalid name "sub/new"`},
			{"slash in a variable name, mode w", ds(ints(t, "x", "x", 1, 2), ints(t, "sub/new", "x", 3, 4)), geo.WriteOptions{Mode: "w"}, `invalid name "sub/new"`},
			{"slash in a variable name, region", ds(ints(t, "s", "y", 50), ints(t, "sub/new", "y", 1)), geo.WriteOptions{Region: map[string][2]int{"y": {0, 1}}}, `invalid name "sub/new"`},
			{"chunks of the last variable", ds(ints(t, "x", "x", 1, 2), ints(t, "data", "x", 3, 4), with(ints(t, "last", "x", 5, 6), nil, map[string]any{"chunks": "bad"})),
				geo.WriteOptions{Mode: "w"}, "chunk sizes"},
			{"codec of the last variable", ds(ints(t, "x", "x", 1, 2), ints(t, "data", "x", 3, 4), with(ints(t, "last", "x", 5, 6), nil, map[string]any{"compressors": zarr.CodecSpec{Name: "no-such-codec"}})),
				geo.WriteOptions{Mode: "w"}, `variable "last"`},
			{"existing group in mode w-", ds(ints(t, "x", "x", 1, 2)), geo.WriteOptions{Mode: "w-"}, ""},
			{"append without the coordinate", ds(ints(t, "data", "x", 9)), geo.WriteOptions{AppendDim: "x"}, `dimension "x"`},
			{"append without the coordinate, mode a-", ds(ints(t, "data", "x", 9)), geo.WriteOptions{Mode: "a-", AppendDim: "x"}, `dimension "x"`},
			{"append without a data variable", ds(ints(t, "x", "x", 3)), geo.WriteOptions{AppendDim: "x"}, `dimension "x"`},
			{"new variable shorter than its dimension", ds(ints(t, "b", "x", 9)), geo.WriteOptions{Mode: "a"}, `dimension "x"`},
			{"new variable named as a subgroup", ds(ints(t, "s", "y", 50), ints(t, "sub", "y", 1)), geo.WriteOptions{Mode: "a"}, `node exists: "sub" (variable "sub")`},
			{"new variable named as a subgroup, after another", ds(ints(t, "b", "x", 3, 4), ints(t, "sub", "x", 1, 2)), geo.WriteOptions{Mode: "a"}, `node exists: "sub" (variable "sub")`},
			{"new variable named as a subgroup, mode a-", ds(ints(t, "b", "x", 3, 4), ints(t, "sub", "x", 1, 2)), geo.WriteOptions{Mode: "a-"}, `node exists: "sub" (variable "sub")`},
			{"new variable named as a subgroup, append", ds(ints(t, "x", "x", 3), ints(t, "data", "x", 9), ints(t, "sub", "y", 1)), geo.WriteOptions{AppendDim: "x"}, `node exists: "sub" (variable "sub")`},
			{"new variable longer than its dimension", ds(ints(t, "b", "x", 7, 8, 9)), geo.WriteOptions{Mode: "a"}, `dimension "x"`},
			{"new variable in mode r+", ds(ints(t, "b", "x", 9)), geo.WriteOptions{Region: map[string][2]int{"x": {0, 1}}}, "non-pre-existing"},
			{"region past the end, after one in range", ds(ints(t, "s", "y", 50), ints(t, "data", "x", 9, 10)), geo.WriteOptions{Region: map[string][2]int{"y": {0, 1}, "x": {1, 3}}},
				`region [1, 3) is out of bounds for dimension "x" of length 2 (variable "data")`},
			{"region past the end, mode a", ds(ints(t, "s", "y", 50), ints(t, "data", "x", 9, 10)), geo.WriteOptions{Mode: "a", Region: map[string][2]int{"y": {0, 1}, "x": {1, 3}}},
				`region [1, 3) is out of bounds for dimension "x" of length 2 (variable "data")`},
			{"region with a negative start", ds(ints(t, "s", "y", 50), ints(t, "data", "x", 9, 10)), geo.WriteOptions{Region: map[string][2]int{"y": {0, 1}, "x": {-1, 1}}},
				`region [-1, 1) of dimension "x" starts at a negative index`},
			{"region that ends before it starts", ds(ints(t, "s", "y", 50), ints(t, "data", "x", 9, 10)), geo.WriteOptions{Region: map[string][2]int{"y": {0, 1}, "x": {2, 0}}},
				`region [2, 0) of dimension "x" ends before it starts`},
			// xarray casts the ints to strings with the encoding the string
			// variable was read with, StringDType().
			{"ints into an existing string variable", ds(ints(t, "names", "y", 1)), geo.WriteOptions{Mode: "a"},
				`cannot cast int32 to StringDType() (encoding variable "names")`},
			{"ints into an existing string variable, region", ds(ints(t, "names", "y", 1)), geo.WriteOptions{Region: map[string][2]int{"y": {0, 1}}},
				`cannot cast int32 to StringDType() (encoding variable "names")`},
			{"strings into an existing int variable", ds(strs(t, "s", "y", "p")), geo.WriteOptions{Mode: "a"},
				"mismatched dtypes for variable s between Zarr store on disk and dataset to append: store has dtype int32 but dataset to append has dtype StringDType()"},
			{"fixed-width strings into an existing string variable", ds(fixedStrs(t, "names", "y", "p")), geo.WriteOptions{Mode: "a"},
				"mismatched dtypes for variable names between Zarr store on disk and dataset to append: store has dtype StringDType() but dataset to append has dtype <U1"},
		}
		for _, tc := range cases {
			t.Run(fmt.Sprintf("v%d/%s", format, tc.name), func(t *testing.T) {
				s := zarr.NewMemoryStore()
				original := ds(ints(t, "x", "x", 1, 2), ints(t, "data", "x", 7, 8), ints(t, "s", "y", 5), strs(t, "names", "y", "a"))
				if err := geo.Write(ctx, s, "", original, &geo.WriteOptions{ZarrFormat: format}); err != nil {
					t.Fatal(err)
				}
				// A subgroup, which a new variable cannot replace, and whose
				// entries in the root's consolidated metadata must stay.
				if err := geo.Write(ctx, s, "sub", ds(ints(t, "q", "q", 1)), &geo.WriteOptions{ZarrFormat: format}); err != nil {
					t.Fatal(err)
				}
				before := snapshot(t, s)
				tc.opts.ZarrFormat = format
				err := geo.Write(ctx, s, "", tc.ds, &tc.opts)
				switch {
				case err == nil:
					t.Fatal("invalid write succeeded")
				case !strings.Contains(err.Error(), tc.want):
					t.Errorf("error %q, want one with %q", err, tc.want)
				}
				if after := snapshot(t, s); !maps.Equal(before, after) {
					t.Errorf("store changed: keys %v, then %v; changed %v", slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)), changedKeys(before, after))
				}
				if got := values(t, s, "", "data"); !slices.Equal(got, []float64{7, 8}) {
					t.Errorf("data reads %v", got)
				}
			})
		}
	}
}

// Writes that leave every dimension with one length still succeed, in
// each mode.
func TestConsistentWrites(t *testing.T) {
	ctx := t.Context()
	ds := func(vars ...*geo.VariableSpec) *geo.DatasetSpec { return &geo.DatasetSpec{Variables: vars} }
	for _, format := range []int{2, 3} {
		cases := []struct {
			name string
			ds   *geo.DatasetSpec
			opts geo.WriteOptions
			want map[string][]float64
		}{
			{"overwrite", ds(ints(t, "x", "x", 1, 2, 3), ints(t, "data", "x", 4, 5, 6)), geo.WriteOptions{Mode: "w"},
				map[string][]float64{"x": {1, 2, 3}, "data": {4, 5, 6}}},
			{"append", ds(ints(t, "x", "x", 3), ints(t, "data", "x", 9)), geo.WriteOptions{AppendDim: "x"},
				map[string][]float64{"x": {1, 2, 3}, "data": {7, 8, 9}, "s": {5}}},
			{"append in mode a-", ds(ints(t, "x", "x", 3), ints(t, "data", "x", 9), ints(t, "s", "y", 6)), geo.WriteOptions{Mode: "a-", AppendDim: "x"},
				map[string][]float64{"x": {1, 2, 3}, "data": {7, 8, 9}, "s": {5}}},
			{"append that overwrites another variable", ds(ints(t, "x", "x", 3), ints(t, "data", "x", 9), ints(t, "s", "y", 6)), geo.WriteOptions{AppendDim: "x"},
				map[string][]float64{"x": {1, 2, 3}, "data": {7, 8, 9}, "s": {6}}},
			{"region without the coordinate", ds(ints(t, "data", "x", 70)), geo.WriteOptions{Region: map[string][2]int{"x": {0, 1}}},
				map[string][]float64{"x": {1, 2}, "data": {70, 8}}},
			{"region that ends at the end", ds(ints(t, "s", "y", 50), ints(t, "data", "x", 80)), geo.WriteOptions{Region: map[string][2]int{"y": {0, 1}, "x": {1, 2}}},
				map[string][]float64{"x": {1, 2}, "data": {7, 80}, "s": {50}}},
			{"new variable", ds(ints(t, "b", "x", 3, 4)), geo.WriteOptions{Mode: "a"},
				map[string][]float64{"x": {1, 2}, "data": {7, 8}, "b": {3, 4}}},
			{"new variable on a new dimension", ds(ints(t, "c", "z", 1, 2, 3)), geo.WriteOptions{Mode: "a"},
				map[string][]float64{"data": {7, 8}, "c": {1, 2, 3}}},
		}
		for _, tc := range cases {
			t.Run(fmt.Sprintf("v%d/%s", format, tc.name), func(t *testing.T) {
				s := zarr.NewMemoryStore()
				original := ds(ints(t, "x", "x", 1, 2), ints(t, "data", "x", 7, 8), ints(t, "s", "y", 5))
				if err := geo.Write(ctx, s, "", original, &geo.WriteOptions{ZarrFormat: format}); err != nil {
					t.Fatal(err)
				}
				tc.opts.ZarrFormat = format
				if err := geo.Write(ctx, s, "", tc.ds, &tc.opts); err != nil {
					t.Fatal(err)
				}
				for name, want := range tc.want {
					if got := values(t, s, "", name); !slices.Equal(got, want) {
						t.Errorf("%s reads %v, want %v", name, got, want)
					}
				}
			})
		}
	}
}

// A chunks encoding is an int for every dimension or a list of ints, one
// per dimension, and a list of another length is ignored, as xarray does.
// Any other value is refused. xarray (2026.9) turns it into a tuple and
// ignores that tuple if its length is not the number of dimensions, so it
// writes the cases marked "xarray writes" with its default chunks (and
// takes True for 1).
func TestChunkEncodings(t *testing.T) {
	ctx := t.Context()
	for _, format := range []int{2, 3} {
		for _, tc := range []struct {
			chunks any
			want   []uint64 // nil: refused
		}{
			{2, []uint64{2}},
			{[]int{2}, []uint64{2}},
			{[]uint64{2}, []uint64{2}},
			{[]any{int64(2)}, []uint64{2}},
			{nil, []uint64{4}},
			{0, []uint64{4}},
			{[]int{}, []uint64{4}},
			{[]int{1, 2}, []uint64{4}}, // the wrong length
			{"b", nil},
			{[]float64{2}, nil},
			{2.0, nil},
			{"bad", nil},                          // xarray writes
			{"", nil},                             // xarray writes
			{"auto", nil},                         // xarray writes, as for every variable but a 4-D one
			{[]string{"a", "b"}, nil},             // xarray writes
			{[]float64{2, 1}, nil},                // xarray writes
			{map[string]any{"x": 2, "y": 1}, nil}, // xarray writes
			{true, nil},                           // xarray writes chunks of 1
		} {
			t.Run(fmt.Sprintf("v%d/%#v", format, tc.chunks), func(t *testing.T) {
				v := ints(t, "v", "x", 1, 2, 3, 4)
				v.Encoding = map[string]any{"chunks": tc.chunks}
				s := zarr.NewMemoryStore()
				err := geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{v}}, &geo.WriteOptions{ZarrFormat: format})
				if tc.want == nil {
					if err == nil || !strings.Contains(err.Error(), "chunk sizes") {
						t.Errorf("got %v, want an error about chunk sizes", err)
					}
					if keys := snapshot(t, s); len(keys) != 0 {
						t.Errorf("the refused write left %v", slices.Sorted(maps.Keys(keys)))
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				a, err := zarr.OpenArray(ctx, s, "v", nil)
				if err != nil {
					t.Fatal(err)
				}
				if got := a.Metadata().ChunkShape; !slices.Equal(got, tc.want) {
					t.Errorf("chunks %v, want %v", got, tc.want)
				}
			})
		}
	}
}

// pyramid builds a two-level pyramid of a 4×4 band.
func pyramid(t *testing.T) *geo.Pyramid {
	t.Helper()
	x, _ := zarr.FromSlice([]uint64{4}, []float64{5, 15, 25, 35})
	y, _ := zarr.FromSlice([]uint64{4}, []float64{35, 25, 15, 5})
	b, _ := zarr.FromSlice([]uint64{4, 4}, []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	ds := &geo.DatasetSpec{Variables: []*geo.VariableSpec{
		{Name: "x", Dims: []string{"x"}, Data: &geo.Data{Values: x}},
		{Name: "y", Dims: []string{"y"}, Data: &geo.Data{Values: y}},
		{Name: "band", Dims: []string{"y", "x"}, Data: &geo.Data{Values: b}},
	}}
	p, err := geo.BuildPyramid(ds, &geo.PyramidOptions{Levels: 2, Resampling: "average"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A pyramid whose last level Write refuses leaves the pyramid it would
// have replaced.
func TestRejectedPyramidPreservesStore(t *testing.T) {
	ctx := t.Context()
	s := zarr.NewMemoryStore()
	if err := pyramid(t).Write(ctx, s, "p", nil); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, s)
	p := pyramid(t)
	last := p.Levels[len(p.Levels)-1]
	last.Variable("band").Encoding["chunks"] = "bad"
	err := p.Write(ctx, s, "p", &geo.WriteOptions{Mode: "w"})
	if err == nil || !strings.Contains(err.Error(), "pyramid level 1") {
		t.Fatalf("got %v, want an error about level 1", err)
	}
	if !maps.Equal(before, snapshot(t, s)) {
		t.Error("store changed")
	}
	if got := values(t, s, "p/1", "band"); len(got) != 4 {
		t.Errorf("level 1 reads %v", got)
	}
}

// failStore fails every Set of a key under prefix.
type failStore struct {
	*zarr.MemoryStore
	prefix string
}

var errInjected = errors.New("injected failure")

func (s failStore) Set(ctx context.Context, key string, value []byte) error {
	if strings.HasPrefix(key, s.prefix) {
		return errInjected
	}
	return s.MemoryStore.Set(ctx, key, value)
}

// When the store fails partway through, the error says which variable,
// and which pyramid level, Write was writing.
func TestStoreFailureNamesWhatFailed(t *testing.T) {
	ctx := t.Context()
	for _, format := range []int{2, 3} {
		s := failStore{zarr.NewMemoryStore(), "data/"}
		ds := &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "x", "x", 1, 2), ints(t, "data", "x", 7, 8)}}
		err := geo.Write(ctx, s, "", ds, &geo.WriteOptions{ZarrFormat: format})
		if !errors.Is(err, errInjected) || !strings.Contains(err.Error(), `variable "data"`) {
			t.Errorf("v%d: got %v, want the injected failure on variable \"data\"", format, err)
		}
	}
	s := failStore{zarr.NewMemoryStore(), "p/1/band/"}
	err := pyramid(t).Write(ctx, s, "p", nil)
	if !errors.Is(err, errInjected) || !strings.Contains(err.Error(), `variable "band"`) || !strings.Contains(err.Error(), "pyramid level 1") {
		t.Errorf("pyramid: got %v, want the injected failure on band of level 1", err)
	}
}
