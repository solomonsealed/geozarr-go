package geozarr

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"slices"
	"testing"

	zarr "github.com/solomonsealed/zarr-go"
)

// A variable whose dimensions divide evenly by the windows coarsens as the
// same variable does with a cell more along each dimension, which is
// trimmed: averages are the same to the bit, NaN included.
func TestCoarsenUntrimmed(t *testing.T) {
	// Values whose float16 and float32 sums depend on the order of the
	// additions, and NaN.
	value := func(k int) float64 {
		switch k % 7 {
		case 0:
			return math.NaN()
		case 3:
			return 3e4
		case 5:
			return -3e4
		}
		return float64(k%11) + 0.1
	}
	for _, c := range []struct {
		dims    []string
		shape   []uint64
		windows map[string]int
	}{
		{[]string{"y", "x"}, []uint64{4, 6}, map[string]int{"y": 2, "x": 2}},
		{[]string{"y", "x"}, []uint64{6, 9}, map[string]int{"y": 3, "x": 3}},
		{[]string{"time", "y", "x"}, []uint64{3, 4, 4}, map[string]int{"y": 2, "x": 2}},
		{[]string{"y", "x"}, []uint64{32, 288}, map[string]int{"y": 2, "x": 144}}, // pairwise sums above 128
	} {
		// The padded variable has one more cell along each windowed
		// dimension, holding values that must not reach the averages.
		padded := slices.Clone(c.shape)
		for i, d := range c.dims {
			if c.windows[d] > 0 {
				padded[i]++
			}
		}
		n, np := 1, 1
		for i := range c.shape {
			n *= int(c.shape[i])
			np *= int(padded[i])
		}
		strides := make([]int, len(padded))
		for i, stride := len(padded)-1, 1; i >= 0; i-- {
			strides[i] = stride
			stride *= int(padded[i])
		}
		even, odd := make([]float64, n), make([]float64, np)
		for k := range odd {
			odd[k] = 1e30
		}
		for k := range even {
			// k's position in the padded array. The first window along
			// the windowed dimensions is all NaN.
			pos, rest, first := 0, k, true
			for i := len(c.shape) - 1; i >= 0; i-- {
				at := rest % int(c.shape[i])
				pos += at * strides[i]
				rest /= int(c.shape[i])
				if w := c.windows[c.dims[i]]; w > 0 && at >= w {
					first = false
				}
			}
			even[k] = value(k)
			if first {
				even[k] = math.NaN()
			}
			odd[pos] = even[k]
		}
		for _, dt := range []string{"float64", "float32", "float16", "int32", "uint8"} {
			for _, method := range []string{"average", "nearest"} {
				t.Run(fmt.Sprintf("%v/%s/%s", c.shape, dt, method), func(t *testing.T) {
					got := coarsened(t, c.dims, c.shape, even, dt, c.windows, method)
					want := coarsened(t, c.dims, padded, odd, dt, c.windows, method)
					if !slices.Equal(got.Shape, want.Shape) || got.DataType.String() != want.DataType.String() || string(got.Data) != string(want.Data) {
						t.Errorf("untrimmed: %v %v %v; trimmed: %v %v %v", got.Shape, got.DataType, got.Data, want.Shape, want.DataType, want.Data)
					}
				})
			}
		}
	}
}

// Coarsening a variable allocates its values and a few rows, and not several
// times the size of the variable, in any order of the dimensions.
func TestCoarsenMemory(t *testing.T) {
	windows := map[string]int{"y": 2, "x": 2}
	for _, c := range []struct {
		dims  []string
		shape []uint64
	}{
		{[]string{"y", "x"}, []uint64{512, 512}},
		{[]string{"y", "x"}, []uint64{513, 513}}, // with cells left over
		{[]string{"band", "y", "x"}, []uint64{3, 256, 256}},
		{[]string{"y", "x", "band"}, []uint64{256, 256, 3}},
		{[]string{"y", "x", "band"}, []uint64{512, 256, 1}},
	} {
		for _, dt := range []string{"uint8", "int16", "float32", "float64"} {
			v := &VariableSpec{Name: "v", Dims: c.dims, Data: &Data{Values: &zarr.NDArray{Shape: c.shape, DataType: zarr.MustDataType(dt)}}}
			v.Data.Values.Data = make([]byte, v.Data.Values.Len()*v.Data.Values.DataType.Size)
			for _, method := range []string{"average", "nearest"} {
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				level, err := v.coarsen(windows, method)
				runtime.ReadMemStats(&after)
				if err != nil {
					t.Fatal(err)
				}
				allocated, values := int(after.TotalAlloc-before.TotalAlloc), len(level.Data.Values.Data)
				if allocated > values+100_000 {
					t.Errorf("%s of %s %v: allocated %d bytes for %d bytes of values", method, dt, c.shape, allocated, values)
				}
			}
		}
	}
}

// The arrays of every level are where the base's are, with cells twice as
// large each time, in every way that a dataset can store its transform. Grid
// finds that in the store of the pyramid and in that of the level alone.
func TestPyramidTransforms(t *testing.T) {
	north, east := Affine{10, 0, 500000, 0, -10, 5000000}, Affine{10, 0, 600000, 0, -10, 5000000}
	rotated := Affine{8, 6, 500000, 6, -8, 5000000}
	declared := func(kv ...any) Attrs {
		a, err := SpatialConvention.InsertAttrs(nil, NewAttrs(kv...), "", false)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	// The convention's properties for the base, 9 cells wide and 8 high.
	pixel := func(tr Affine) Attrs {
		west, south, east, north := arrayBounds(8, 9, tr)
		return declared("spatial:dimensions", []any{"y", "x"}, "spatial:transform", toAnySlice(tr[:]), "spatial:shape", []any{8, 9}, "spatial:bbox", []any{west, south, east, north})
	}
	node := func(tr Affine) Attrs {
		a := pixel(tr.Mul(translation(0.5, 0.5)))
		a.Set("spatial:registration", "node")
		return a
	}
	slices := pixel(north)
	slices.Set("spatial:transform", north[:])
	with := func(a Attrs, key string, v any) Attrs {
		if a.Delete(key); v != nil {
			a.Set(key, v)
		}
		return a
	}
	y, x := make([]float64, 8), make([]float64, 9)
	for i := range x {
		x[i], _ = north.Apply(float64(i)+0.5, 0)
	}
	for i := range y {
		_, y[i] = north.Apply(0, float64(i)+0.5)
	}
	mapping := func(name string) *VariableSpec {
		return &VariableSpec{Name: name, Dims: []string{}, Data: float64Data(t, []float64{0}), Attrs: NewAttrs("GeoTransform", gdalTransformString(north))}
	}
	for _, c := range []struct {
		name           string
		dataset, array Attrs
		y, x           []float64
		more           []*VariableSpec
		want           Affine
	}{
		{name: "dataset", dataset: pixel(north), want: north},
		{name: "dataset, []float64", dataset: slices, want: north},
		{name: "dataset, node-registered", dataset: node(north), want: north},
		{name: "dataset, rotated and node-registered", dataset: node(rotated), want: rotated},
		{name: "array", array: pixel(north), want: north},
		{name: "array, []float64", array: slices, want: north},
		{name: "array, node-registered", array: node(north), want: north},
		{name: "array, transform attribute", array: NewAttrs("transform", append(north[:], 0, 0, 1)), want: north},
		{name: "both", dataset: pixel(north), array: pixel(north), want: north},
		{name: "both, different", dataset: node(north), array: with(pixel(east), "spatial:registration", "pixel"), want: east},
		{name: "registration of the dataset", dataset: declared("spatial:registration", "node"), array: with(node(east), "spatial:registration", nil), want: east},
		{name: "registration of the array", dataset: with(node(north), "spatial:registration", nil), array: declared("spatial:registration", "node"), want: north},
		{name: "coordinates", dataset: with(pixel(north), "spatial:transform", nil), array: with(pixel(north), "spatial:transform", nil), y: y, x: x, want: north},
		{name: "coordinates, node-registered", dataset: node(north), array: node(north), y: y, x: x, want: north},
		{name: "two grid mappings", array: NewAttrs("grid_mapping", "a"), more: []*VariableSpec{mapping("a"), mapping("b"),
			{Name: "other", Dims: []string{"y", "x"}, Data: float64Data(t, make([]float64, 72), 8, 9), Attrs: NewAttrs("grid_mapping", "b")}}, want: north},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			ds := bandSpec(t, 8, 9, c.y, c.x)
			ds.Attrs, ds.Variables[0].Attrs = c.dataset, c.array
			ds.Variables = append(ds.Variables, c.more...)
			p, err := BuildPyramid(ds, &PyramidOptions{Levels: 3})
			if err != nil {
				t.Fatal(err)
			}
			store := zarr.NewMemoryStore()
			if err := p.Write(ctx, store, "", nil); err != nil {
				t.Fatal(err)
			}
			root, err := Open(ctx, StoreSource(store), "")
			if err != nil {
				t.Fatal(err)
			}
			m, err := root.Multiscales()
			if err != nil {
				t.Fatal(err)
			}
			want := c.want
			for i, l := range m.Layout {
				if i > 0 {
					want = want.Mul(scale(2, 2))
				}
				inPyramid, err := root.OpenLevel(ctx, l)
				if err != nil {
					t.Fatal(err)
				}
				alone, err := Open(ctx, StoreSource(store), l.Asset)
				if err != nil {
					t.Fatal(err)
				}
				for _, level := range []*Dataset{inPyramid, alone} {
					g := gridOf(t, level, "band")
					if got, err := g.Transform(false); err != nil || got != want {
						t.Errorf("level %d: transform %v, %v; want %v", i, got, err, want)
					}
					if i == 0 {
						continue // as BuildPyramid was given it
					}
					// The shape and bounding box are the level's, too.
					for _, attrs := range []map[string]any{level.Attributes, level.Variables["band"].Attributes} {
						tr := want
						if own, err := storedTransform(nil, nodeToPixel(attrs)); err == nil && own != nil {
							tr = *own
						}
						west, south, east, north := arrayBounds(g.Height, g.Width, tr)
						if s, ok := attrs["spatial:shape"]; ok && fmt.Sprint(s) != fmt.Sprint([]int{g.Height, g.Width}) {
							t.Errorf("level %d of %d × %d cells: spatial:shape %v", i, g.Height, g.Width, s)
						}
						if b, ok := attrs["spatial:bbox"]; ok && fmt.Sprint(b) != fmt.Sprint([]float64{west, south, east, north}) {
							t.Errorf("level %d: spatial:bbox %v beside the transform %v", i, b, tr)
						}
					}
				}
			}
		})
	}
}

// BuildPyramid and WriteCRS read the attributes of a dataset as Open does
// once they are stored.
func TestSpatialAttributesOfDatasets(t *testing.T) {
	corner, centre := []float64{10, 0, 500000, 0, -10, 5000000}, []float64{10, 0, 500005, 0, -10, 4999995}
	declaration := []any{NewAttrs("uuid", SpatialConvention.UUID, "name", "spatial")}
	for _, attrs := range []Attrs{
		NewAttrs("spatial:transform", corner, "zarr_conventions", declaration),
		NewAttrs("spatial:transform", centre, "spatial:registration", "node", "zarr_conventions", declaration),
	} {
		ds := bandSpec(t, 4, 4, nil, nil)
		ds.Attrs = attrs
		if err := ds.WriteCRS(mustCode(t, "EPSG:32633"), nil); err != nil {
			t.Fatal(err)
		}
		if gt, _ := ds.Variable("spatial_ref").Attrs.Get("GeoTransform"); gt != "500000.0 10.0 0.0 5000000.0 0.0 -10.0" {
			t.Errorf("WriteCRS writes GeoTransform %v beside %v", gt, attrs)
		}
	}
	ds := bandSpec(t, 4, 4, nil, nil)
	ds.Variables[0].Dims = []string{"row", "col"}
	ds.Attrs = NewAttrs("spatial:dimensions", []string{"row", "col"}, "zarr_conventions", declaration)
	if _, err := BuildPyramid(ds, &PyramidOptions{Levels: 2}); err != nil {
		t.Errorf("spatial:dimensions as a []string: %v", err)
	}
}

// coarsened coarsens a variable of values converted to the data type dt
// (integers lose fractions, and NaN becomes 0).
func coarsened(t *testing.T, dims []string, shape []uint64, values []float64, dt string, windows map[string]int, method string) *zarr.NDArray {
	t.Helper()
	typ := zarr.MustDataType(dt)
	vals := slices.Clone(values)
	if typ.Kind != zarr.KindFloat {
		for k, x := range vals {
			if math.IsNaN(x) || math.Abs(x) > 100 {
				x = 0
			}
			vals[k] = math.Trunc(math.Abs(x))
		}
	}
	a, err := zarr.FromValues(shape, typ, vals)
	if err != nil {
		t.Fatal(err)
	}
	v := &VariableSpec{Name: "v", Dims: dims, Data: &Data{Values: a}}
	c, err := v.coarsen(windows, method)
	if err != nil {
		t.Fatal(err)
	}
	return c.Data.Values
}

// BenchmarkBuildPyramidAverage builds two levels of a float32 band by
// averaging: 1024×1024 divides evenly, and 1025×1025 has a row and a
// column trimmed.
func BenchmarkBuildPyramidAverage(b *testing.B) {
	for _, n := range []int{1024, 1025} {
		x, y, band := make([]float64, n), make([]float64, n), make([]float32, n*n)
		for i := range n {
			x[i] = 500005 + 10*float64(i)
			y[i] = 4999995 - 10*float64(i)
		}
		for i := range band {
			band[i] = float32(i % 1000)
		}
		xs, _ := zarr.FromSlice([]uint64{uint64(n)}, x)
		ys, _ := zarr.FromSlice([]uint64{uint64(n)}, y)
		bs, _ := zarr.FromSlice([]uint64{uint64(n), uint64(n)}, band)
		ds := &DatasetSpec{Variables: []*VariableSpec{
			{Name: "x", Dims: []string{"x"}, Data: &Data{Values: xs}},
			{Name: "y", Dims: []string{"y"}, Data: &Data{Values: ys}},
			{Name: "band", Dims: []string{"y", "x"}, Data: &Data{Values: bs}},
		}}
		b.Run(fmt.Sprintf("%dx%d", n, n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := BuildPyramid(ds, &PyramidOptions{Levels: 2, Resampling: "average"}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
