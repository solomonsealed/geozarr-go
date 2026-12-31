package geozarr_test

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"strings"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// fillStore holds two variables of two values along x: temp, and v, whose
// data type (of size bytes), fill value and attributes are given as metadata
// text.
func fillStore(t *testing.T, format int, dtype string, size int, fill, attrs string) *zarr.MemoryStore {
	t.Helper()
	chunk := "abcdefghijklmnop"[:2*size]
	const temp = "\x00\x00\x8c\x43\x00\x80\x8c\x43" // 280 and 281 as float32
	v2 := `{"zarr_format": 2, "shape": [2], "chunks": [2], "dtype": %s, "fill_value": %s, "order": "C", "filters": null, "compressor": null}`
	v3 := `{"zarr_format": 3, "node_type": "array", "shape": [2], "data_type": %s, "fill_value": %s, "attributes": {%s}, "dimension_names": ["x"],
		"chunk_grid": {"name": "regular", "configuration": {"chunk_shape": [2]}}, "chunk_key_encoding": {"name": "default", "configuration": {"separator": "/"}},
		"codecs": [{"name": "bytes", "configuration": {"endian": "little"}}]}`
	docs := map[string]string{
		"zarr.json":      `{"zarr_format": 3, "node_type": "group", "attributes": {}}`,
		"temp/zarr.json": fmt.Sprintf(v3, `"float32"`, "0.0", ""),
		"temp/c/0":       temp,
		"v/zarr.json":    fmt.Sprintf(v3, dtype, fill, attrs),
		"v/c/0":          chunk,
	}
	if format == 2 {
		docs = map[string]string{
			".zgroup":      `{"zarr_format": 2}`,
			"temp/.zarray": fmt.Sprintf(v2, `"<f4"`, "null"),
			"temp/.zattrs": `{"_ARRAY_DIMENSIONS": ["x"]}`,
			"temp/0":       temp,
			"v/.zarray":    fmt.Sprintf(v2, dtype, fill),
			"v/.zattrs":    `{"_ARRAY_DIMENSIONS": ["x"]}`,
			"v/0":          chunk,
		}
	}
	s := zarr.NewMemoryStore()
	for key, doc := range docs {
		if err := s.Set(t.Context(), key, []byte(doc)); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// A fill value that cannot be decoded, or that makes Python objects of the
// values, is an error of reading its variable only. The dataset opens, and
// the other variables are read and written.
func TestUndecodableFillValues(t *testing.T) {
	ctx := t.Context()
	no := false
	for _, tc := range []struct {
		name        string
		format      int
		dtype       string
		size        int
		fill, attrs string
		err         string // of reading the variable
		unsupported bool   // whether it wraps ErrUnsupported
		appends     bool   // whether the variable takes more values
	}{
		// xarray 2026.9.0 opens these, as zarr-python 3.4.2 creates them, and
		// appends to them.
		{"bytes", 2, `"|S4"`, 4, `""`, "", "masking |S4 values gives Python objects", true, true},
		{"bytes with a fill value", 2, `"|S4"`, 4, `"LS0tLQ=="`, "", "masking |S4 values gives Python objects", true, true},
		// It refuses the whole dataset for these.
		{"a structured type", 2, `[["a", "<i2"], ["b", "<i2"]]`, 4, `"AAAAAA=="`, "", "masking |V4 values gives Python objects", true, false},
		{"bytes", 3, `{"name": "null_terminated_bytes", "configuration": {"length_bytes": 4}}`, 4, `""`, `"_FillValue": "LS0tLQ=="`, "_FillValue for dtype |S4", true, false},
		{"a float as a number", 3, `"float32"`, 4, "0.0", `"_FillValue": -9999.0`, "expected str or bytes for dtype float32, got float", false, false},
		{"a float as text", 3, `"float32"`, 4, "0.0", `"_FillValue": "NaN"`, `failed to decode _FillValue "NaN"`, false, false},
		{"an integer as text", 3, `"int32"`, 4, "0", `"_FillValue": "5"`, "expected int or float for dtype int32, got str", false, false},
		{"a date", 3, `{"name": "numpy.datetime64", "configuration": {"unit": "ns", "scale_factor": 1}}`, 8, "0", `"_FillValue": 5`, "_FillValue for dtype datetime64[ns]", true, false},
	} {
		t.Run(fmt.Sprintf("v%d/%s", tc.format, tc.name), func(t *testing.T) {
			s := fillStore(t, tc.format, tc.dtype, tc.size, tc.fill, tc.attrs)
			ds, err := geo.Open(ctx, geo.StoreSource(s), "")
			if err != nil {
				t.Fatalf("the dataset does not open: %v", err)
			}
			_, err = ds.Variable("v").Read(ctx)
			if err == nil || !strings.Contains(err.Error(), tc.err) || errors.Is(err, geo.ErrUnsupported) != tc.unsupported {
				t.Errorf("reading v: got error %v, want one with %q", err, tc.err)
			}
			if got := fmt.Sprint(values(t, s, "", "temp")); got != "[280 281]" {
				t.Errorf("temp reads %s", got)
			}

			region := &geo.WriteOptions{Region: map[string][2]int{"x": {1, 2}}}
			if err := geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{floats(t, "temp", []string{"x"}, 1)}}, region); err != nil {
				t.Errorf("writing a region of temp: %v", err)
			}
			if err := geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "new", "x", 1, 2)}}, &geo.WriteOptions{Mode: "a", Consolidated: &no}); err != nil {
				t.Errorf("adding a variable: %v", err)
			}
			if got := fmt.Sprint(values(t, s, "", "temp"), values(t, s, "", "new")); got != "[280 0] [1 2]" {
				t.Errorf("temp and new read %s", got)
			}

			a, err := zarr.OpenArray(ctx, s, "v", nil)
			if err != nil {
				t.Fatal(err)
			}
			more := &zarr.NDArray{Shape: []uint64{1}, DataType: a.DataType(), Data: []byte("ijklmnop"[:tc.size])}
			before := snapshot(t, s)
			err = geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{
				floats(t, "temp", []string{"x"}, 1), ints(t, "new", "x", 3), {Name: "v", Dims: []string{"x"}, Data: &geo.Data{Values: more}},
			}}, &geo.WriteOptions{AppendDim: "x", Consolidated: &no})
			if !tc.appends {
				if err == nil || !strings.Contains(err.Error(), tc.err) && !strings.Contains(err.Error(), "mismatched dtypes for variable v") {
					t.Errorf("appending to v: got error %v", err)
				}
				if after := snapshot(t, s); !maps.Equal(before, after) {
					t.Errorf("the refused append changed %v", changedKeys(before, after))
				}
				return
			}
			if err != nil {
				t.Fatalf("appending to v: %v", err)
			}
			if a, err = zarr.OpenArray(ctx, s, "v", nil); err != nil {
				t.Fatal(err)
			}
			raw, err := a.ReadAll(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw.Data) != "abcdefghijkl" {
				t.Errorf("v holds %q after the append", raw.Data)
			}
		})
	}
}

// Complex data with a fill value is written, appended to and copied. The
// fill value reads as NaN, and NaN is stored as the fill value.
func TestComplexFillValues(t *testing.T) {
	ctx := t.Context()
	nan := complex64(complex(math.NaN(), 0))
	spec := func(encoding map[string]any, v ...complex64) *geo.DatasetSpec {
		nd, err := zarr.FromSlice([]uint64{uint64(len(v))}, v)
		if err != nil {
			t.Fatal(err)
		}
		return &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "slc", Dims: []string{"x"}, Data: &geo.Data{Values: nd}, Encoding: encoding}}}
	}
	// read returns the values as they are stored and decoded, and the encoding.
	read := func(s zarr.Store) (stored, decoded string, encoding map[string]any) {
		t.Helper()
		ds, err := geo.Open(ctx, geo.StoreSource(s), "")
		if err != nil {
			t.Fatal(err)
		}
		v := ds.Variable("slc")
		d, err := v.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := v.Array.ReadAll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := raw.Values()
		b, _ := d.Values.Values()
		return fmt.Sprint(a), fmt.Sprint(b), v.Encoding
	}
	for _, format := range []int{2, 3} {
		for _, tc := range []struct {
			fill any
			want complex64
		}{{complex64(2 + 1i), 2 + 1i}, {complex(2, 1), 2 + 1i}, {[]any{2.0, 1.0}, 2 + 1i}, {2, 2}, {0.0, 0}} {
			t.Run(fmt.Sprintf("v%d/%T %v", format, tc.fill, tc.fill), func(t *testing.T) {
				s := zarr.NewMemoryStore()
				if err := geo.Write(ctx, s, "", spec(map[string]any{"_FillValue": tc.fill}, 1+1i, nan), &geo.WriteOptions{ZarrFormat: format}); err != nil {
					t.Fatal(err)
				}
				if err := geo.Write(ctx, s, "", spec(nil, tc.want, 3, nan), &geo.WriteOptions{AppendDim: "x"}); err != nil {
					t.Fatalf("append: %v", err)
				}
				if err := geo.Write(ctx, s, "", spec(nil, nan), &geo.WriteOptions{Region: map[string][2]int{"x": {3, 4}}}); err != nil {
					t.Fatalf("region: %v", err)
				}
				stored, decoded, encoding := read(s)
				if want := fmt.Sprint([]complex64{1 + 1i, tc.want, tc.want, tc.want, tc.want}); stored != want {
					t.Errorf("stored %s, want %s", stored, want)
				}
				if want := "[(1+1i) (NaN+NaNi) (NaN+NaNi) (NaN+NaNi) (NaN+NaNi)]"; decoded != want {
					t.Errorf("read %s, want %s", decoded, want)
				}
				if got, want := fmt.Sprint(encoding["_FillValue"]), fmt.Sprint([]any{float64(real(tc.want)), float64(imag(tc.want))}); got != want {
					t.Errorf("Encoding has _FillValue %s, want %s", got, want)
				}
				copied := zarr.NewMemoryStore()
				if err := geo.Write(ctx, copied, "", spec(encoding, 1+1i, nan), &geo.WriteOptions{ZarrFormat: format}); err != nil {
					t.Fatalf("copy: %v", err)
				}
				if stored, _, _ := read(copied); stored != fmt.Sprint([]complex64{1 + 1i, tc.want}) {
					t.Errorf("the copy holds %s", stored)
				}
			})
		}
	}
}

// A value that is no number of the type is refused as a fill value. Text can
// come from the Encoding of a variable whose fill value was not decoded.
func TestFillValuesOfAnotherKind(t *testing.T) {
	for _, fill := range []any{"NaN", "5", complex(2, 1), complex64(2)} {
		for _, key := range []string{"_FillValue", "missing_value", "fill_value"} {
			v := floats(t, "v", []string{"x"}, 2)
			v.Encoding = map[string]any{key: fill}
			if err := geo.Write(t.Context(), zarr.NewMemoryStore(), "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{v}}, nil); err == nil || !strings.Contains(err.Error(), `variable "v"`) {
				t.Errorf("%s %T %v for float32 data: got error %v", key, fill, fill, err)
			}
		}
	}
}
