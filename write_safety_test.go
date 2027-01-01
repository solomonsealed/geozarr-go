package geozarr_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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
func snapshot(t *testing.T, s zarr.ListableStore) map[string]string {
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
	unsigned := func(fill map[string]any) *geo.DatasetSpec {
		fill["dtype"], fill["_Unsigned"] = "int8", "true"
		return ds(with(floats(t, "data", []string{"x"}, 2), nil, fill))
	}
	emptyDates := func(dates []geo.Date, attrs geo.Attrs, enc map[string]any) *geo.DatasetSpec {
		enc["_Unsigned"] = "true"
		data := &geo.Data{Dates: dates, Shape: []uint64{0}}
		return ds(with(&geo.VariableSpec{Name: "time", Dims: []string{"time"}, Data: data}, attrs, enc))
	}
	timeArray := func(dt zarr.DataType, size int) *geo.DatasetSpec {
		a := &zarr.NDArray{Shape: []uint64{2}, DataType: dt, Data: make([]byte, size)}
		return ds(&geo.VariableSpec{Name: "t", Dims: []string{"t"}, Data: &geo.Data{Values: a}})
	}
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	latin1 := &geo.VariableSpec{Name: "names", Dims: []string{"y"}, Data: &geo.Data{Values: &zarr.NDArray{
		Shape: []uint64{1}, DataType: zarr.MustDataType("string"), Strings: []string{"Z\xfcrich"}}}}
	filter := func(name, config string) map[string]any {
		return map[string]any{"filters": []zarr.CodecSpec{{Name: name, Configuration: json.RawMessage(config)}}}
	}
	sharded := filter("numcodecs.delta", `{"dtype": "<i4", "astype": "|i1"}`)
	sharded["chunks"], sharded["shards"] = []int{1}, []int{2}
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
			{"group attribute JSON cannot hold", &geo.DatasetSpec{Attrs: geo.NewAttrs("created", now), Variables: []*geo.VariableSpec{ints(t, "x", "x", 1, 2)}},
				geo.WriteOptions{Mode: "w"}, `cannot write time.Time as JSON (attribute "created")`},
			{"attribute JSON cannot hold", ds(ints(t, "x", "x", 1, 2), with(ints(t, "data", "x", 3, 4), geo.NewAttrs("valid", []any{1, now}), nil)),
				geo.WriteOptions{Mode: "w"}, `cannot write time.Time as JSON (attribute "valid") (variable "data")`},
			{"attribute JSON cannot hold, mode a", ds(ints(t, "s", "y", 50), with(ints(t, "b", "x", 3, 4), geo.NewAttrs("valid", now), nil)),
				geo.WriteOptions{Mode: "a"}, `cannot write time.Time as JSON (attribute "valid") (variable "b")`},
			{"attribute from the encoding JSON cannot hold", ds(with(ints(t, "data", "x", 3, 4), nil, map[string]any{"bounds": now})),
				geo.WriteOptions{Mode: "w"}, `cannot write time.Time as JSON (attribute "bounds") (variable "data")`},
			{"attribute that is an empty number", ds(with(ints(t, "data", "x", 3, 4), geo.NewAttrs("valid", json.Number("")), nil)),
				geo.WriteOptions{Mode: "w"}, `cannot write json.Number "" as JSON (attribute "valid") (variable "data")`},
			{"unsigned NaN fill", unsigned(map[string]any{"_FillValue": math.NaN()}),
				geo.WriteOptions{Mode: "w"}, "cannot convert float NaN to integer"},
			{"unsigned infinite fill", unsigned(map[string]any{"_FillValue": math.Inf(1)}),
				geo.WriteOptions{Mode: "w"}, "cannot convert float +Inf to integer"},
			{"unsigned NaN missing value", unsigned(map[string]any{"missing_value": float32(math.NaN())}),
				geo.WriteOptions{Mode: "w"}, "cannot convert float NaN to integer"},
			{"unsigned infinite missing value", unsigned(map[string]any{"missing_value": math.Inf(-1)}),
				geo.WriteOptions{Mode: "w"}, "cannot convert float -Inf to integer"},
			{"unsigned finite fill and infinite missing value", unsigned(map[string]any{"_FillValue": 255, "missing_value": math.Inf(1)}),
				geo.WriteOptions{Mode: "w"}, "conflicting _FillValue (255) and missing_value (+Inf)"},
			{"unsigned fill for nil dates", emptyDates(nil, nil, map[string]any{"_FillValue": 255}),
				geo.WriteOptions{Mode: "w"}, "cannot encode an _Unsigned fill value for object"},
			{"unsigned missing value for empty dates", emptyDates([]geo.Date{}, nil, map[string]any{"missing_value": 255}),
				geo.WriteOptions{Mode: "w"}, "cannot encode an _Unsigned fill value for object"},
			{"unsigned infinite missing value with a fill attribute", emptyDates(nil, geo.NewAttrs("_FillValue", 255), map[string]any{"missing_value": math.Inf(1)}),
				geo.WriteOptions{Mode: "w"}, "cannot convert float +Inf to integer"},
			{"short datetime64", timeArray(zarr.Datetime64("ns", 1), 8), geo.WriteOptions{Mode: "w"}, "8 bytes for shape [2]"},
			{"long datetime64", timeArray(zarr.Datetime64("ns", 1), 17), geo.WriteOptions{Mode: "w"}, "17 bytes for shape [2]"},
			{"short timedelta64", timeArray(zarr.Timedelta64("s", 1), 15), geo.WriteOptions{Mode: "w"}, "15 bytes for shape [2]"},
			{"long timedelta64", timeArray(zarr.Timedelta64("s", 1), 24), geo.WriteOptions{Mode: "w"}, "24 bytes for shape [2]"},
			{"no data", ds(&geo.VariableSpec{Name: "t"}), geo.WriteOptions{Mode: "w"}, `variable "t" has no data`},
			{"neither values nor dates", ds(&geo.VariableSpec{Name: "t", Dims: []string{"t"}, Data: &geo.Data{Shape: []uint64{2}}}),
				geo.WriteOptions{Mode: "w"}, `do not match their shape [2] (variable "t")`},
			{"empty dates for a scalar", ds(&geo.VariableSpec{Name: "t", Data: &geo.Data{Shape: []uint64{}, Dates: []geo.Date{}}}),
				geo.WriteOptions{Mode: "w"}, `do not match their shape [] (variable "t")`},
			{"fewer dates than their shape", ds(&geo.VariableSpec{Name: "t", Dims: []string{"t"}, Data: &geo.Data{Shape: []uint64{2}, Dates: []geo.Date{{Year: 2024, Month: 1, Day: 1, Calendar: "noleap"}}}}),
				geo.WriteOptions{Mode: "w"}, `do not match their shape [2] (variable "t")`},
			{"fewer strings than their shape", ds(&geo.VariableSpec{Name: "names", Dims: []string{"y"}, Data: &geo.Data{Values: &zarr.NDArray{Shape: []uint64{2}, DataType: zarr.MustDataType("string"), Strings: []string{"a"}}}}),
				geo.WriteOptions{Mode: "w"}, `do not match their shape [2] (variable "names")`},
			{"string that is not UTF-8", ds(ints(t, "s", "y", 5), latin1), geo.WriteOptions{Mode: "w"}, `not valid UTF-8: string "Z\xfcrich" (variable "names")`},
			{"string that is not UTF-8, append", ds(ints(t, "s", "y", 6), latin1), geo.WriteOptions{AppendDim: "y"}, `not valid UTF-8: string "Z\xfcrich" (variable "names")`},
			{"codec option the type does not allow", ds(ints(t, "x", "x", 1, 2), with(floats(t, "f", []string{"x"}, 2), nil, filter("numcodecs.bitround", `{"keepbits": 60}`))),
				geo.WriteOptions{Mode: "w"}, `bitround keepbits 60 too large for float64 (variable "f")`},
			{"value the codec refuses", ds(ints(t, "x", "x", 1, 2), with(ints(t, "data", "x", 1000, 1001), nil, filter("numcodecs.delta", `{"dtype": "<i4", "astype": "|i1"}`))),
				geo.WriteOptions{Mode: "w"}, `first number 1000 does not fit astype int8 (variable "data")`},
			{"chunks that do not fit in memory", ds(ints(t, "x", "x", 1, 2), with(ints(t, "data", "x", 3, 4), nil, map[string]any{"chunks": []uint64{1 << 50}})),
				geo.WriteOptions{Mode: "w"}, `(variable "data")`},
			{"value a codec of the shards refuses", ds(ints(t, "x", "x", 1, 2), with(ints(t, "data", "x", 1000, 1001), nil, sharded)), geo.WriteOptions{Mode: "w"}, `(variable "data")`},
			{"name of a metadata document", ds(ints(t, "x", "x", 1, 2), ints(t, map[int]string{2: ".zattrs", 3: "zarr.json"}[format], "x", 3, 4)),
				geo.WriteOptions{Mode: "w"}, `is the name of a metadata document`},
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

func TestWriteEmptyDates(t *testing.T) {
	ctx := t.Context()
	for _, format := range []int{2, 3} {
		for _, tc := range []struct {
			name     string
			dates    []geo.Date
			unsigned bool
		}{
			{"nil=true", nil, false},
			{"nil=false", []geo.Date{}, false},
			{"unsigned/nil=true", nil, true},
			{"unsigned/nil=false", []geo.Date{}, true},
		} {
			t.Run(fmt.Sprintf("v%d/%s", format, tc.name), func(t *testing.T) {
				s := zarr.NewMemoryStore()
				data := &geo.Data{Dates: tc.dates, Shape: []uint64{0}}
				axis := &geo.VariableSpec{Name: "time", Dims: []string{"time"}, Data: data}
				if tc.unsigned {
					axis.Attrs = geo.NewAttrs("_FillValue", 1)
					axis.Encoding = map[string]any{"_Unsigned": "true", "missing_value": 1}
				}
				spec := &geo.DatasetSpec{Variables: []*geo.VariableSpec{axis}}
				if err := geo.Write(ctx, s, "", spec, &geo.WriteOptions{ZarrFormat: format}); err != nil {
					t.Fatal(err)
				}
				ds, err := geo.Open(ctx, geo.StoreSource(s), "")
				if err != nil {
					t.Fatal(err)
				}
				v := ds.Variable("time")
				if v == nil || !slices.Equal(v.Shape, []uint64{0}) || v.DataType() != "float64" {
					t.Fatalf("want an empty float64 time axis, got %v", v)
				}
				got, err := v.Read(ctx)
				if err != nil || got.Len() != 0 {
					t.Fatalf("read empty axis: %v, %v", got, err)
				}
			})
		}
	}
}

// A finite fill outside int8 still truncates and wraps: 255.5 becomes -1.
func TestWriteUnsignedFill(t *testing.T) {
	a, err := zarr.FromSlice([]uint64{4}, []float64{1, 200, 255, math.NaN()})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"_FillValue", "missing_value"} {
		s := zarr.NewMemoryStore()
		v := &geo.VariableSpec{Name: "data", Dims: []string{"x"}, Data: &geo.Data{Values: a},
			Encoding: map[string]any{"dtype": "int8", "_Unsigned": "true", key: 255.5}}
		if err := geo.Write(t.Context(), s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{v}}, nil); err != nil {
			t.Fatal(err)
		}
		got := values(t, s, "", "data")
		if len(got) != 4 || got[0] != 1 || got[1] != 200 || !math.IsNaN(got[2]) || !math.IsNaN(got[3]) {
			t.Errorf("%s: read back %v", key, got)
		}
	}
}

// An array another tool wrote can refuse what Write encodes for it. Write
// finds that before it lengthens the variables it writes first.
func TestRejectedWritesToOtherArrays(t *testing.T) {
	ctx := t.Context()
	array := func(dt zarr.DataType, v any) *zarr.NDArray {
		a, err := zarr.FromValues([]uint64{uint64(reflect.ValueOf(v).Len())}, dt, v)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	seconds, delta := zarr.Datetime64("s", 1), zarr.Timedelta64("s", 1)
	int8s, int64s, float32s := zarr.MustDataType("int8"), zarr.MustDataType("int64"), zarr.MustDataType("float32")
	narrow := []zarr.CodecSpec{{Name: "numcodecs.delta", Configuration: json.RawMessage(`{"dtype": "<i8", "astype": "<i4"}`)}}
	asBool := map[string]any{"dtype": "bool"}
	appendX := geo.WriteOptions{AppendDim: "x"}
	for _, tc := range []struct {
		name   string
		stored *zarr.NDArray
		spec   zarr.ArraySpec
		write  *zarr.NDArray
		opts   geo.WriteOptions
		err    string
		want   any // the values stored in the end, if the write is accepted
	}{
		{"datetimes into native datetime64", array(seconds, []int64{0, 60}), zarr.ArraySpec{}, array(seconds, []int64{120}), appendX,
			`the array holds datetime64[s], and the values are written as int64 (variable "other")`, nil},
		{"no datetimes into native datetime64", array(seconds, []int64{0, 60}), zarr.ArraySpec{}, array(seconds, []int64{}), appendX, "", []int64{0, 60}},
		{"timedeltas into native timedelta64, region", array(delta, []int64{0, 60}), zarr.ArraySpec{}, array(delta, []int64{120}), geo.WriteOptions{Region: map[string][2]int{"x": {1, 2}}},
			`the array holds timedelta64[s], and the values are written as int64 (variable "other")`, nil},
		{"booleans into int8", array(int8s, []int8{1, 0}), zarr.ArraySpec{Attributes: asBool}, array(zarr.MustDataType("bool"), []bool{true}), appendX, "", []int8{1, 0, 1}},
		{"booleans into float32", array(float32s, []float32{1, 0}), zarr.ArraySpec{Attributes: asBool}, array(zarr.MustDataType("bool"), []bool{true}), appendX, "", []float32{1, 0, 1}},
		{"a number after those of a chunk whose codec refuses the fill value", array(int64s, []int64{5, 6}), zarr.ArraySpec{ChunkShape: []uint64{4}, FillValue: int64(1 << 40), Filters: narrow}, array(int64s, []int64{7}), appendX,
			"", []int64{5, 6, 7}},
		{"a number the codec refuses", array(int8s, []int8{1, 2}), zarr.ArraySpec{Filters: []zarr.CodecSpec{zarr.ScaleOffset(0, 2)}}, array(int8s, []int8{100}), appendX,
			`outside the range of int8 [-128, 127] (variable "other")`, nil},
	} {
		for _, format := range []int{2, 3} {
			t.Run(fmt.Sprintf("v%d/%s", format, tc.name), func(t *testing.T) {
				s, no := zarr.NewMemoryStore(), false
				if err := geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "data", "x", 7, 8)}}, &geo.WriteOptions{ZarrFormat: format, Consolidated: &no}); err != nil {
					t.Fatal(err)
				}
				spec := tc.spec
				spec.ZarrFormat, spec.Shape, spec.Type = format, tc.stored.Shape, tc.stored.DataType
				if format == 2 {
					spec.Attributes = maps.Clone(spec.Attributes)
					if spec.Attributes == nil {
						spec.Attributes = map[string]any{}
					}
					spec.Attributes["_ARRAY_DIMENSIONS"] = []string{"x"}
				} else {
					spec.DimensionNames = []string{"x"}
				}
				a, err := zarr.CreateArray(ctx, s, "other", spec, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := a.Write(ctx, []uint64{0}, tc.stored); err != nil {
					t.Fatal(err)
				}
				before := snapshot(t, s)
				first := ints(t, "data", "x", make([]int32, tc.write.Len())...)
				err = geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{first, {Name: "other", Dims: []string{"x"}, Data: &geo.Data{Values: tc.write}}}}, &tc.opts)
				if tc.err != "" {
					if err == nil || !strings.Contains(err.Error(), tc.err) {
						t.Errorf("got error %v, want one with %q", err, tc.err)
					}
					if after := snapshot(t, s); !maps.Equal(before, after) {
						t.Errorf("store changed: %v", changedKeys(before, after))
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if a, err = zarr.OpenArray(ctx, s, "other", nil); err != nil {
					t.Fatal(err)
				}
				got, err := a.ReadAll(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if v, _ := got.Values(); !reflect.DeepEqual(v, tc.want) {
					t.Errorf("stored %v, want %v", v, tc.want)
				}
			})
		}
	}
}

// Metadata can say what the write cannot rely on: that an array's chunks
// share keys, so that zarr-go only reads it, or, consolidated before the
// array shrank, a length it no longer has.
func TestRejectedWritesOfMisleadingMetadata(t *testing.T) {
	ctx := t.Context()
	original := &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "data", "x", 7, 8), floats(t, "other", []string{"x", "y"}, 2, 3)}}
	for _, tc := range []struct {
		name  string
		spoil func(s *zarr.MemoryStore) error
		opts  geo.WriteOptions
		err   string
	}{
		{"chunks that share keys", func(s *zarr.MemoryStore) error {
			return s.Set(ctx, "other/zarr.json", []byte(`{"zarr_format": 3, "node_type": "array", "shape": [2, 3], "data_type": "float64", "dimension_names": ["x", "y"], "fill_value": 0,
				"chunk_grid": {"name": "regular", "configuration": {"chunk_shape": [2, 3]}}, "codecs": [{"name": "bytes", "configuration": {"endian": "little"}}],
				"chunk_key_encoding": {"name": "template", "configuration": {"template": "{0}{1}"}}}`))
		}, geo.WriteOptions{AppendDim: "x"}, `some chunks the same key`},
		{"an array shorter than consolidated metadata says", func(s *zarr.MemoryStore) error {
			if _, err := zarr.ConsolidateMetadata(ctx, s, ""); err != nil {
				return err
			}
			a, err := zarr.OpenArray(ctx, s, "other", nil)
			if err != nil {
				return err
			}
			return a.Resize(ctx, []uint64{1, 3})
		}, geo.WriteOptions{Region: map[string][2]int{"x": {1, 2}}}, `do not fit the array's shape [1 3] (variable "other")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, no := zarr.NewMemoryStore(), false
			if err := geo.Write(ctx, s, "", original, &geo.WriteOptions{Consolidated: &no}); err != nil {
				t.Fatal(err)
			}
			if err := tc.spoil(s); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, s)
			err := geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "data", "x", 9), floats(t, "other", []string{"x", "y"}, 1, 3)}}, &tc.opts)
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("got error %v, want one with %q", err, tc.err)
			}
			if after := snapshot(t, s); !maps.Equal(before, after) {
				t.Errorf("store changed: %v", changedKeys(before, after))
			}
		})
	}
}

// An array can be where a new group and its variables go, without a group
// above it. A write that does not clear the path is refused before it
// creates the group.
func TestRejectedWritesOverNodes(t *testing.T) {
	ctx := t.Context()
	ds := &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "x", "x", 1, 2), ints(t, "data", "x", 3, 4)}}
	write := func(s zarr.WritableStore, opts *geo.WriteOptions) error { return geo.Write(ctx, s, "g", ds, opts) }
	writePyramid := func(s zarr.WritableStore, opts *geo.WriteOptions) error { return pyramid(t).Write(ctx, s, "g", opts) }
	for _, format := range []int{2, 3} {
		for _, tc := range []struct {
			name, node string
			unlistable bool
			mode       string
			write      func(zarr.WritableStore, *geo.WriteOptions) error
			err        string // "" if the write is accepted
		}{
			{"mode w-", "g/data", false, "w-", write, `node exists: "g/data" (variable "data")`},
			{"mode w-, unlistable store", "g/data", true, "w-", write, `node exists: "g/data" (variable "data")`},
			{"mode w-, another node", "g/other", false, "w-", write, ""},
			{"mode a", "g/data", false, "a", write, `node exists: "g/data" (variable "data")`},
			{"mode w", "g/data", false, "w", write, ""},
			{"mode w, unlistable store", "g/data", true, "w", write, `node exists: "g/data", and the store cannot list the keys below it to delete them (variable "data")`},
			{"level of a pyramid", "g/1", false, "w-", writePyramid, `node exists: "g/1" (pyramid level 1)`},
			{"variable of a pyramid", "g/1/band", false, "w-", writePyramid, `node exists: "g/1/band" (variable "band") (pyramid level 1)`},
			{"pyramid in mode w", "g/1/band", false, "w", writePyramid, ""},
		} {
			t.Run(fmt.Sprintf("v%d/%s", format, tc.name), func(t *testing.T) {
				s, no := zarr.NewMemoryStore(), false
				if _, err := zarr.CreateArray(ctx, s, tc.node, zarr.ArraySpec{ZarrFormat: format, Shape: []uint64{2}, DataType: "int32"}, nil); err != nil {
					t.Fatal(err)
				}
				for _, group := range []string{"g", "g/1"} {
					for _, doc := range []string{"zarr.json", ".zgroup", ".zattrs"} {
						if tc.node != group {
							s.Delete(ctx, group+"/"+doc)
						}
					}
				}
				var store zarr.WritableStore = s
				if tc.unlistable {
					store = unlistable{s}
				}
				before := snapshot(t, s)
				err := tc.write(store, &geo.WriteOptions{Mode: tc.mode, ZarrFormat: format, Consolidated: &no})
				if tc.err == "" {
					if err != nil {
						t.Error(err)
					}
					return
				}
				if err == nil || !strings.HasSuffix(err.Error(), tc.err) {
					t.Errorf("got error %v, want one that ends with %q", err, tc.err)
				}
				if after := snapshot(t, s); !maps.Equal(before, after) {
					t.Errorf("store changed: %v", changedKeys(before, after))
				}
			})
		}
	}
}

// A store on disk has no key for some names. Overwriting a dataset with
// one that has such a variable leaves the old one.
func TestRejectedNamesPreserveStore(t *testing.T) {
	ctx := t.Context()
	for _, name := range []string{`a\b`, strings.Repeat("n", 300), "a\x00b", ".zarr-go-tmp-1"} {
		s := zarr.NewLocalStore(t.TempDir())
		if err := geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "data", "x", 7, 8)}}, nil); err != nil {
			t.Fatal(err)
		}
		before := snapshot(t, s)
		err := geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, name, "x", 1, 2)}}, &geo.WriteOptions{Mode: "w"})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", name)) {
			t.Errorf("%.20q: got error %v, want one with the name", name, err)
		}
		if after := snapshot(t, s); !maps.Equal(before, after) {
			t.Errorf("%.20q: store changed: %v", name, changedKeys(before, after))
		}
	}
}

// Consolidating the store's metadata comes after the dataset. A store that
// cannot be consolidated is refused before it. Only a node elsewhere in the
// store that zarr-go cannot read is found too late, and the error says so.
func TestConsolidationRefused(t *testing.T) {
	ctx := t.Context()
	s := zarr.NewMemoryStore()
	if err := geo.Write(ctx, unlistable{s}, "g", &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "data", "x", 7, 8)}}, nil); err == nil || !strings.Contains(err.Error(), "cannot list its keys") {
		t.Errorf("unlistable store: got error %v", err)
	}
	if keys := snapshot(t, s); len(keys) != 0 {
		t.Errorf("the refused write left %v", slices.Sorted(maps.Keys(keys)))
	}

	if err := geo.Write(ctx, s, "g", &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "data", "x", 7, 8)}}, nil); err != nil {
		t.Fatal(err)
	}
	root, _, err := s.Get(ctx, "zarr.json", zarr.ByteRange{})
	if err != nil {
		t.Fatal(err)
	}
	s.Delete(ctx, "zarr.json")
	before := snapshot(t, s)
	more := &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "data", "x", 9)}}
	if err := geo.Write(ctx, s, "g", more, &geo.WriteOptions{AppendDim: "x"}); !errors.Is(err, zarr.ErrNotFound) || !strings.Contains(err.Error(), "root cannot be consolidated") {
		t.Errorf("no group at the root: got error %v", err)
	}
	if after := snapshot(t, s); !maps.Equal(before, after) {
		t.Errorf("no group at the root: store changed: %v", changedKeys(before, after))
	}

	s.Set(ctx, "zarr.json", root)
	s.Set(ctx, "other/zarr.json", []byte(`{"zarr_format": 3, "node_type": "array", "shape": [1], "data_type": "int32", "fill_value": 0,
		"chunk_grid": {"name": "regular", "configuration": {"chunk_shape": [1]}}, "chunk_key_encoding": {"name": "default"},
		"codecs": [{"name": "bytes", "configuration": {"endian": "little"}}, {"name": "unknown"}]}`))
	if err := geo.Write(ctx, s, "g", more, &geo.WriteOptions{AppendDim: "x"}); err == nil || !strings.Contains(err.Error(), "the dataset is written, but") {
		t.Errorf("a node zarr-go cannot read: got error %v", err)
	}
	if got := values(t, s, "g", "data"); !slices.Equal(got, []float64{7, 8, 9}) {
		t.Errorf("a node zarr-go cannot read: data reads %v", got)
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
