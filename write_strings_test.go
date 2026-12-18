package geozarr_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// strs is a one-dimensional variable of variable-length strings, which
// Open reports as StringDType().
func strs(t *testing.T, name, dim string, values ...string) *geo.VariableSpec {
	t.Helper()
	a, err := zarr.FromStrings([]uint64{uint64(len(values))}, values)
	if err != nil {
		t.Fatal(err)
	}
	return &geo.VariableSpec{Name: name, Dims: []string{dim}, Data: &geo.Data{Values: a}}
}

// readStrings reads a string variable of the group at the store's root,
// checking that it still decodes as StringDType().
func readStrings(t *testing.T, s zarr.Store, name string) []string {
	t.Helper()
	ctx := t.Context()
	ds, err := geo.Open(ctx, geo.StoreSource(s), "")
	if err != nil {
		t.Fatal(err)
	}
	v := ds.Variable(name)
	if v == nil {
		t.Fatalf("no variable %q", name)
	}
	if v.DataType() != "StringDType()" {
		t.Errorf("%s decodes as %s, want StringDType()", name, v.DataType())
	}
	d, err := v.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return d.Values.Strings
}

// An existing string variable can be appended to, overwritten in mode "a"
// and written in a region, as xarray (2026.9, zarr-python 3.4) writes
// them: the stored type, StringDType(), is the type of the values (#61).
func TestStringVariableRewrite(t *testing.T) {
	ctx := t.Context()
	for _, format := range []int{2, 3} {
		for _, tc := range []struct {
			name  string
			vars  []*geo.VariableSpec
			opts  geo.WriteOptions
			names []string
			y     []float64
		}{
			{"append", []*geo.VariableSpec{ints(t, "y", "y", 4), strs(t, "names", "y", "d")}, geo.WriteOptions{AppendDim: "y"},
				[]string{"a", "b", "c", "d"}, []float64{1, 2, 3, 4}},
			{"append a longer string", []*geo.VariableSpec{ints(t, "y", "y", 4), strs(t, "names", "y", "défgh")}, geo.WriteOptions{AppendDim: "y"},
				[]string{"a", "b", "c", "défgh"}, []float64{1, 2, 3, 4}},
			{"append in mode a-", []*geo.VariableSpec{ints(t, "y", "y", 4), strs(t, "names", "y", "d")}, geo.WriteOptions{Mode: "a-", AppendDim: "y"},
				[]string{"a", "b", "c", "d"}, []float64{1, 2, 3, 4}},
			{"overwrite in mode a", []*geo.VariableSpec{strs(t, "names", "y", "p", "q", "r")}, geo.WriteOptions{Mode: "a"},
				[]string{"p", "q", "r"}, []float64{1, 2, 3}},
			{"region", []*geo.VariableSpec{strs(t, "names", "y", "p")}, geo.WriteOptions{Region: map[string][2]int{"y": {1, 2}}},
				[]string{"a", "p", "c"}, []float64{1, 2, 3}},
			{"region in mode a", []*geo.VariableSpec{strs(t, "names", "y", "", "q")}, geo.WriteOptions{Mode: "a", Region: map[string][2]int{"y": {1, 3}}},
				[]string{"a", "", "q"}, []float64{1, 2, 3}},
		} {
			t.Run(fmt.Sprintf("v%d/%s", format, tc.name), func(t *testing.T) {
				s := zarr.NewMemoryStore()
				original := &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "y", "y", 1, 2, 3), strs(t, "names", "y", "a", "b", "c")}}
				if err := geo.Write(ctx, s, "", original, &geo.WriteOptions{ZarrFormat: format}); err != nil {
					t.Fatal(err)
				}
				tc.opts.ZarrFormat = format
				if err := geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: tc.vars}, &tc.opts); err != nil {
					t.Fatal(err)
				}
				if got := readStrings(t, s, "names"); !slices.Equal(got, tc.names) {
					t.Errorf("names reads %q, want %q", got, tc.names)
				}
				if got := values(t, s, "", "y"); !slices.Equal(got, tc.y) {
					t.Errorf("y reads %v, want %v", got, tc.y)
				}
			})
		}
	}
}

// The Encoding Open reports for a string variable, {"dtype":
// "StringDType()"}, is accepted by Write, which then writes the store the
// variable was read from (#61).
func TestStringEncodingRoundTrip(t *testing.T) {
	ctx := t.Context()
	for _, format := range []int{2, 3} {
		t.Run(fmt.Sprintf("v%d", format), func(t *testing.T) {
			s := zarr.NewMemoryStore()
			original := &geo.DatasetSpec{Variables: []*geo.VariableSpec{strs(t, "names", "y", "a", "b", "c")}}
			if err := geo.Write(ctx, s, "", original, &geo.WriteOptions{ZarrFormat: format}); err != nil {
				t.Fatal(err)
			}
			ds, err := geo.Open(ctx, geo.StoreSource(s), "")
			if err != nil {
				t.Fatal(err)
			}
			v := ds.Variable("names")
			if want := map[string]any{"dtype": "StringDType()"}; !maps.Equal(v.Encoding, want) {
				t.Errorf("encoding %v, want %v", v.Encoding, want)
			}
			d, err := v.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			again := zarr.NewMemoryStore()
			spec := &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "names", Dims: v.Dims, Data: d, Encoding: v.Encoding}}}
			if err := geo.Write(ctx, again, "", spec, &geo.WriteOptions{ZarrFormat: format}); err != nil {
				t.Fatalf("rewriting with the reported encoding: %v", err)
			}
			if before, after := snapshot(t, s), snapshot(t, again); !maps.Equal(before, after) {
				t.Errorf("the rewrite differs from the original in %v", changedKeys(before, after))
			}
		})
	}
}

// fixedStrs is a one-dimensional variable of fixed-width strings, <U1 for
// one character.
func fixedStrs(t *testing.T, name, dim string, values ...string) *geo.VariableSpec {
	t.Helper()
	a, err := zarr.FromValues([]uint64{uint64(len(values))}, zarr.FixedLengthUTF32(1), values)
	if err != nil {
		t.Fatal(err)
	}
	return &geo.VariableSpec{Name: name, Dims: []string{dim}, Data: &geo.Data{Values: a}}
}
