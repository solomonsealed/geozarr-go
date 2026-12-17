package geozarr

import (
	"fmt"
	"math"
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
