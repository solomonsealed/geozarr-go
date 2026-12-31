package geozarr_test

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// Fill values above the int64 range, such as 18446744073709551614, netCDF's
// default for uint64, are numbers in the metadata. The dataset opens again,
// takes more values, and reads NaN where the fill value is.
func TestLargeFillValues(t *testing.T) {
	ctx := t.Context()
	ids := func(v ...uint64) *geo.Data {
		nd, err := zarr.FromSlice([]uint64{uint64(len(v))}, v)
		if err != nil {
			t.Fatal(err)
		}
		return &geo.Data{Values: nd}
	}
	for _, format := range []int{2, 3} {
		for _, fill := range []uint64{1 << 63, math.MaxUint64 - 1, math.MaxUint64} {
			number := json.Number(fmt.Sprint(fill))
			for _, tc := range []struct {
				name     string
				attrs    geo.Attrs
				encoding map[string]any
			}{
				{"_FillValue", nil, map[string]any{"_FillValue": fill}},
				{"missing_value", nil, map[string]any{"missing_value": fill}},
				{"both", nil, map[string]any{"_FillValue": number, "missing_value": number}},
				{"attribute", geo.NewAttrs("_FillValue", fill), nil},
			} {
				t.Run(fmt.Sprintf("v%d/%d/%s", format, fill, tc.name), func(t *testing.T) {
					s := zarr.NewMemoryStore()
					spec := &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "id", Dims: []string{"x"}, Data: ids(1, fill), Attrs: tc.attrs, Encoding: tc.encoding}}}
					if err := geo.Write(ctx, s, "", spec, &geo.WriteOptions{ZarrFormat: format}); err != nil {
						t.Fatal(err)
					}
					more := &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "id", Dims: []string{"x"}, Data: ids(2, fill)}}}
					if err := geo.Write(ctx, s, "", more, &geo.WriteOptions{AppendDim: "x"}); err != nil {
						t.Fatalf("append: %v", err)
					}
					if got := fmt.Sprint(values(t, s, "", "id")); got != "[1 NaN 2 NaN]" {
						t.Errorf("read %s, want [1 NaN 2 NaN]", got)
					}
					for key, doc := range snapshot(t, s) {
						if strings.Contains(doc, `"`+number.String()+`"`) {
							t.Errorf("%s holds the fill value as a string:\n%s", key, doc)
						}
					}
				})
			}
		}
	}
}

// Fill values are read exactly however the metadata spells the number.
// xarray 2026.9.0 reads the same values.
func TestFillValueNumbers(t *testing.T) {
	ctx := t.Context()
	big := []uint64{5, 1 << 63, 1e19, math.MaxUint64}
	floats := []float32{5, 1e20, -1e20, 0}
	for _, tc := range []struct {
		format int
		values any
		key    string
		number string
		want   string
	}{
		{3, big, "_FillValue", "9223372036854775808", "[5 NaN 1e+19 1.8446744073709552e+19]"},
		{3, big, "_FillValue", "1e19", "[5 9.223372036854776e+18 NaN 1.8446744073709552e+19]"},
		{3, big, "_FillValue", "1e20", "[5 9.223372036854776e+18 1e+19 1.8446744073709552e+19]"},
		{3, big, "missing_value", "100000000000000000000", "[5 9.223372036854776e+18 1e+19 1.8446744073709552e+19]"},
		// 1e20 as encoding/json and JavaScript write it.
		{3, floats, "missing_value", "100000000000000000000", "[5 NaN -1.0000000200408773e+20 0]"},
		{2, floats, "missing_value", "100000000000000000000", "[5 NaN -1.0000000200408773e+20 0]"},
		{2, floats, "missing_value", "-100000000000000000000", "[5 1.0000000200408773e+20 NaN 0]"},
		{2, floats, "missing_value", "[5, 100000000000000000000]", "[NaN NaN -1.0000000200408773e+20 0]"},
	} {
		s := zarr.NewMemoryStore()
		if _, err := zarr.CreateGroup(ctx, s, "", zarr.GroupSpec{ZarrFormat: tc.format}, nil); err != nil {
			t.Fatal(err)
		}
		var nd *zarr.NDArray
		var err error
		switch v := tc.values.(type) {
		case []uint64:
			nd, err = zarr.FromSlice([]uint64{4}, v)
		case []float32:
			nd, err = zarr.FromSlice([]uint64{4}, v)
		}
		if err != nil {
			t.Fatal(err)
		}
		spec := zarr.ArraySpec{ZarrFormat: tc.format, Shape: []uint64{4}, Type: nd.DataType, Attributes: map[string]any{tc.key: json.RawMessage(tc.number)}}
		if tc.format == 3 {
			spec.DimensionNames = []string{"x"}
		} else {
			spec.Attributes["_ARRAY_DIMENSIONS"] = []string{"x"}
			spec.FillValue = json.RawMessage("null")
		}
		a, err := zarr.CreateArray(ctx, s, "v", spec, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Write(ctx, []uint64{0}, nd); err != nil {
			t.Fatal(err)
		}
		ds, err := geo.Open(ctx, geo.StoreSource(s), "")
		if err != nil {
			t.Fatal(err)
		}
		d, err := ds.Variable("v").Read(ctx)
		if err != nil {
			t.Errorf("v%d %s, %s %s: %v", tc.format, nd.DataType, tc.key, tc.number, err)
			continue
		}
		f, err := d.Float64s()
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(f); got != tc.want {
			t.Errorf("v%d %s, %s %s: read %s, want %s", tc.format, nd.DataType, tc.key, tc.number, got, tc.want)
		}
	}
}

// Infinite fill values conflict unless they are the same.
func TestInfiniteFillValues(t *testing.T) {
	inf := math.Inf(1)
	for _, tc := range []struct {
		fill, missing float64
		conflict      bool
	}{{inf, inf, false}, {-inf, -inf, false}, {inf, -inf, true}, {1, inf, true}, {inf, 1, true}} {
		v := floats(t, "v", []string{"x"}, 2)
		v.Encoding = map[string]any{"_FillValue": tc.fill, "missing_value": tc.missing}
		err := geo.Write(t.Context(), zarr.NewMemoryStore(), "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{v}}, nil)
		if conflict := err != nil && strings.Contains(err.Error(), "conflicting"); conflict != tc.conflict || err != nil && !conflict {
			t.Errorf("_FillValue %v, missing_value %v: %v", tc.fill, tc.missing, err)
		}
	}
}

// The work of Open grows in proportion to the fill values that an attribute
// lists. Comparing each with those before it would take 16 times the
// allocations for four times the values.
func TestManyFillValues(t *testing.T) {
	ctx := t.Context()
	open := func(format int, key string, n int) float64 {
		list := make([]int, n)
		for i := range list {
			list[i] = i
		}
		s := zarr.NewMemoryStore()
		if _, err := zarr.CreateGroup(ctx, s, "", zarr.GroupSpec{ZarrFormat: format}, nil); err != nil {
			t.Fatal(err)
		}
		spec := zarr.ArraySpec{ZarrFormat: format, Shape: []uint64{1}, Type: zarr.MustDataType("int32"), Attributes: map[string]any{key: list}}
		if format == 3 {
			spec.DimensionNames = []string{"x"}
		} else {
			spec.Attributes["_ARRAY_DIMENSIONS"] = []string{"x"}
			spec.FillValue = json.RawMessage("null")
		}
		if _, err := zarr.CreateArray(ctx, s, "v", spec, nil); err != nil {
			t.Fatal(err)
		}
		return testing.AllocsPerRun(1, func() {
			if _, err := geo.Open(ctx, geo.StoreSource(s), ""); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, tc := range []struct {
		format int
		key    string
	}{{3, "missing_value"}, {2, "missing_value"}, {2, "_FillValue"}} {
		few, many := open(tc.format, tc.key, 250), open(tc.format, tc.key, 1000)
		if many > 6*few {
			t.Errorf("v%d, %s: Open makes %.0f allocations for 250 values and %.0f for 1000", tc.format, tc.key, few, many)
		}
	}
}

// Every value of a list masks, whatever else the list holds: only equal
// numbers count as one. xarray 2026.9.0 reads the same values.
func TestFillValueLists(t *testing.T) {
	const even = 1 << 53 // float64 rounds even+1 to it
	nan, inf := math.NaN(), math.Inf(1)
	for _, tc := range []struct {
		name  string
		data  any
		attrs map[string]any
		want  string
	}{
		{"integers beyond 2⁵³", []int64{even - 1, even, even + 1, even + 2},
			map[string]any{"missing_value": []any{even, even + 1, even}, "units": "nanoseconds since 1970-01-01"}, "[9.007199254740991e+15 NaN NaN 9.007199254740994e+15]"},
		{"integers beyond 2⁶⁴", []float64{1e20, 1, 0, 2},
			map[string]any{"missing_value": []any{json.Number("100000000000000000000"), 1, 2, 1e20}}, "[NaN NaN 0 NaN]"},
		{"several types", []int32{0, 1, 2, 3},
			map[string]any{"missing_value": []any{true, 1.0, 2}, "_FillValue": 2}, "[0 NaN NaN 3]"},
		{"zeros and NaN", []float32{0, float32(math.Copysign(0, -1)), float32(nan), 5, 1},
			map[string]any{"missing_value": []any{math.Copysign(0, -1), nan, 0.0, 5.0}}, "[NaN NaN NaN NaN 1]"},
		{"infinities", []float64{inf, -inf, 5},
			map[string]any{"missing_value": []any{inf, inf, -inf}, "_FillValue": inf}, "[NaN NaN 5]"},
		// _Unsigned replaces the _FillValue by the same bits as uint8.
		{"unsigned", []int8{5, -1, -2, 3},
			map[string]any{"_Unsigned": "true", "_FillValue": -1, "missing_value": []any{-1, 3}}, "[5 NaN 254 NaN]"},
		{"unsigned, the same number", []int8{5, -1, -2, 3},
			map[string]any{"_Unsigned": "true", "_FillValue": 5, "missing_value": []any{3, 5}}, "[NaN 255 254 NaN]"},
		{"unsigned, a number of the list", []int8{5, -1, -2, 3},
			map[string]any{"_Unsigned": "true", "_FillValue": -1, "missing_value": []any{255, 5}}, "[NaN NaN 254 3]"},
	} {
		var nd *zarr.NDArray
		var err error
		switch v := tc.data.(type) {
		case []int64:
			nd, err = zarr.FromSlice([]uint64{uint64(len(v))}, v)
		case []int32:
			nd, err = zarr.FromSlice([]uint64{uint64(len(v))}, v)
		case []int8:
			nd, err = zarr.FromSlice([]uint64{uint64(len(v))}, v)
		case []float32:
			nd, err = zarr.FromSlice([]uint64{uint64(len(v))}, v)
		case []float64:
			nd, err = zarr.FromSlice([]uint64{uint64(len(v))}, v)
		}
		if err != nil {
			t.Fatal(err)
		}
		dec, err := geo.NewDecoder("v", nd.DataType, tc.attrs)
		if err != nil {
			t.Fatal(err)
		}
		d, err := dec.Decode(nd)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		f, err := d.Float64s()
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(f); got != tc.want {
			t.Errorf("%s: read %s, want %s", tc.name, got, tc.want)
		}
	}
}
