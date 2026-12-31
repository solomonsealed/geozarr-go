package geozarr_test

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"runtime"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// decodings are variables that Decode masks and scales in every way.
func decodings() map[string]map[string]any {
	many := make([]any, 40)
	for i := range many {
		many[i] = 5*i - 100
	}
	return map[string]map[string]any{
		"scaled":             {"scale_factor": 0.01, "add_offset": 280.0},
		"scaled and masked":  {"scale_factor": 0.01, "add_offset": 280.0, "_FillValue": -32768},
		"scaled as float32":  {"scale_factor": 0.01, "add_offset": 280.0, "_FillValue": math.NaN()},
		"masked":             {"_FillValue": 7, "missing_value": []any{-9999, 12.0}},
		"many fill values":   {"missing_value": many},
		"reinterpreted":      {"_Unsigned": "true", "_FillValue": -1},
		"scaled by integers": {"scale_factor": 3},
	}
}

// random returns n values of type dt: any bits, and small numbers between.
func random(t *testing.T, dt string, n int) *zarr.NDArray {
	r := rand.New(rand.NewSource(1))
	nd := &zarr.NDArray{Shape: []uint64{uint64(n)}, DataType: zarr.MustDataType(dt)}
	if dt == "bool" {
		nd.Data = make([]byte, n)
		for i := range nd.Data {
			nd.Data[i] = byte(r.Intn(2))
		}
		return nd
	}
	small := make([]int64, n)
	for i := range small {
		small[i] = r.Int63n(100)
	}
	nd, err := zarr.FromValues(nd.Shape, nd.DataType, small)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i += 2 {
		r.Read(nd.Data[i*nd.DataType.Size : (i+1)*nd.DataType.Size])
	}
	return nd
}

// Decoding allocates its result and little more, not several columns as
// long as the selection.
func TestDecodeMemory(t *testing.T) {
	for _, dt := range []string{"int8", "int16", "int64", "uint32", "float32", "float64"} {
		raw := random(t, dt, 1<<16)
		for name, attrs := range decodings() {
			dec, err := geo.NewDecoder("v", raw.DataType, attrs)
			if err != nil {
				t.Fatal(err)
			}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			d, err := dec.Decode(raw)
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatalf("%s, %s: %v", name, dt, err)
			}
			allocated, values := int(after.TotalAlloc-before.TotalAlloc), len(d.Values.Data)
			if allocated > values+100_000 {
				t.Errorf("%s, %s: allocated %d bytes for %d bytes of values", name, dt, allocated, values)
			}
		}
	}
}

// Values decode to the same bits in a long selection as in short ones.
func TestDecodeInBlocks(t *testing.T) {
	for name, attrs := range decodings() {
		for _, dt := range []string{"int8", "int16", "uint16", "int32", "uint64", "float16", "float32", "float64", "complex128", "bool"} {
			raw := random(t, dt, 5000)
			dec, err := geo.NewDecoder("v", raw.DataType, attrs)
			if err != nil {
				t.Fatal(err)
			}
			whole, err := dec.Decode(raw)
			var parts []byte
			const part = 40
			for i := 0; i < raw.Len(); i += part {
				size := raw.DataType.Size
				d, partErr := dec.Decode(&zarr.NDArray{Shape: []uint64{part}, DataType: raw.DataType, Data: raw.Data[i*size : (i+part)*size]})
				if fmt.Sprint(partErr) != fmt.Sprint(err) {
					t.Fatalf("%s, %s: the error is %v for %d values and %v for all", name, dt, partErr, part, err)
				}
				if err == nil {
					parts = append(parts, d.Values.Data...)
				}
			}
			if err == nil && !bytes.Equal(whole.Values.Data, parts) {
				t.Errorf("%s, %s: a long selection decodes to other values than short ones", name, dt)
			}
		}
	}
}

// Masking integers that an integer scale_factor keeps integers is an error,
// also without any values, as it is in xarray.
func TestDecodeNoValues(t *testing.T) {
	for _, n := range []int{0, 2} {
		raw := random(t, "int16", n)
		dec, err := geo.NewDecoder("v", raw.DataType, map[string]any{"scale_factor": 2, "_FillValue": 5})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dec.Decode(raw); err == nil || err.Error() != `decoding "v": cannot convert float NaN to integer` {
			t.Errorf("%d values: %v", n, err)
		}
	}
}
