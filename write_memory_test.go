package geozarr_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"runtime"
	"slices"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// sink keeps metadata documents and drops chunks, which it shows to seen.
type sink struct {
	*zarr.MemoryStore
	seen func(key string)
}

func (s sink) Set(ctx context.Context, key string, value []byte) error {
	if isDocument(key) {
		return s.MemoryStore.Set(ctx, key, value)
	}
	if s.seen != nil {
		s.seen(key)
	}
	return nil
}

func allocated(f func()) int {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return int(after.TotalAlloc - before.TotalAlloc)
}

// encodings change numbers in every way.
func encodings() map[string]map[string]any {
	return map[string]map[string]any{
		"packed":           {"dtype": "int16", "scale_factor": 0.01, "add_offset": 280.0, "_FillValue": -32768},
		"scaled":           {"scale_factor": 0.5},
		"offset":           {"add_offset": 10.0},
		"filled":           {"_FillValue": -99},
		"cast to integers": {"dtype": "int32"},
		"cast to floats":   {"dtype": "float32"},
		"unsigned":         {"dtype": "int8", "_FillValue": 255, "_Unsigned": "true"},
	}
}

func one(name string, nd *zarr.NDArray, encoding map[string]any) *geo.DatasetSpec {
	enc := map[string]any{"compressors": nil, "chunks": []int{max(nd.Len(), 1)}}
	for k, v := range encoding {
		enc[k] = v
	}
	return &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: name, Dims: []string{"x"}, Data: &geo.Data{Values: nd}, Encoding: enc}}}
}

// Write takes the values as they are if their encoding does not change them,
// and otherwise allocates the encoded values and little more, besides the
// chunks that it stores.
func TestWriteMemory(t *testing.T) {
	const n = 1 << 17
	for _, dt := range []string{"bool", "int16", "uint8", "float32", "float64", "complex64"} {
		nd := random(t, dt, n)
		if got := allocated(func() {
			if err := geo.Write(t.Context(), sink{zarr.NewMemoryStore(), nil}, "", one("v", nd, nil), nil); err != nil {
				t.Fatal(err)
			}
		}); got > 3*len(nd.Data)/2+300_000 {
			t.Errorf("%s: allocated %d bytes to store %d bytes", dt, got, len(nd.Data))
		}
	}
	for name, enc := range encodings() {
		nd, stored := random(t, "float32", n), 0
		if got := allocated(func() {
			s := sink{zarr.NewMemoryStore(), nil}
			if err := geo.Write(t.Context(), s, "", one("v", nd, enc), nil); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			a, err := zarr.OpenArray(t.Context(), s, "v", nil)
			if err != nil {
				t.Fatal(err)
			}
			stored = n * a.DataType().Size
		}); got > 3*stored+300_000 {
			t.Errorf("%s: allocated %d bytes to encode and store %d bytes", name, got, stored)
		}
	}
}

// The encoded values of a variable are let go once it is written.
func TestWriteReleasesValues(t *testing.T) {
	const n, variables = 1 << 18, 4
	live := func() int {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int(m.HeapAlloc)
	}
	ds := &geo.DatasetSpec{}
	for i := range variables {
		ds.Variables = append(ds.Variables, one(fmt.Sprintf("v%d", i), random(t, "float32", n), encodings()["packed"]).Variables...)
	}
	before, inUse := live(), []int{}
	s := sink{zarr.NewMemoryStore(), func(string) { inUse = append(inUse, live()-before) }}
	if err := geo.Write(t.Context(), s, "", ds, nil); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(ds)
	if len(inUse) != variables || inUse[0]-inUse[variables-1] < (variables-1)*2*n-400_000 {
		t.Errorf("%d bytes are in use while the chunks of variables of %d bytes are stored", inUse, 2*n)
	}
}

// chunk returns the values of v as Write stores them.
func chunk(t *testing.T, nd *zarr.NDArray, enc map[string]any) ([]byte, error) {
	t.Helper()
	s, given := zarr.NewMemoryStore(), slices.Clone(nd.Data)
	if err := geo.Write(t.Context(), s, "", one("v", nd, enc), &geo.WriteOptions{WriteEmptyChunks: ptr(true)}); err != nil {
		return nil, err
	}
	if !bytes.Equal(given, nd.Data) {
		t.Error("Write changed the values that it was given")
	}
	b, ok, _ := s.Get(t.Context(), "v/c/0", zarr.ByteRange{})
	if !ok {
		t.Fatal("no chunk")
	}
	return b, nil
}

func ptr[T any](v T) *T { return &v }

// Values are encoded to the same bits in a long variable as in short ones.
func TestEncodeInBlocks(t *testing.T) {
	const n, part = 2500, 500
	for name, enc := range encodings() {
		for _, dt := range []string{"bool", "int8", "uint16", "int32", "int64", "uint64", "float16", "float32", "float64", "complex128"} {
			nd := random(t, dt, n)
			whole, err := chunk(t, nd, enc)
			var parts []byte
			for i, size := 0, nd.DataType.Size; i < n; i += part {
				b, partErr := chunk(t, &zarr.NDArray{Shape: []uint64{part}, DataType: nd.DataType, Data: nd.Data[i*size : (i+part)*size]}, enc)
				if fmt.Sprint(partErr) != fmt.Sprint(err) {
					t.Fatalf("%s, %s: the error is %v for %d values and %v for all", name, dt, partErr, part, err)
				}
				parts = append(parts, b...)
			}
			if !bytes.Equal(whole, parts) {
				t.Errorf("%s, %s: a long variable is stored with other values than short ones", name, dt)
			}
		}
	}
}

// Values that their encoding does not change are stored bit for bit, as
// xarray stores them: NaNs of any kind, and booleans that are neither 0 nor 1.
func TestWriteKeepsBits(t *testing.T) {
	for dt, bits := range map[string]string{
		"float16":   "017d55fe003c007e",
		"float32":   "0100a07f4523c1ff0000803f0000c07f",
		"complex64": "0100a07f4523c1ff",
		"bool":      "020100ff",
	} {
		data, err := hex.DecodeString(bits)
		if err != nil {
			t.Fatal(err)
		}
		nd := &zarr.NDArray{DataType: zarr.MustDataType(dt), Data: data}
		nd.Shape = []uint64{uint64(len(data) / nd.DataType.Size)}
		got, err := chunk(t, nd, nil)
		if err != nil {
			t.Fatal(err)
		}
		if hex.EncodeToString(got) != bits {
			t.Errorf("%s: %s is stored as %x", dt, bits, got)
		}
	}
}
