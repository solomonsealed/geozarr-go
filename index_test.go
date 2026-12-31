package geozarr_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// coordDataset opens a dataset with the coordinate x and a variable v of
// x holding values.
func coordDataset(t *testing.T, x *zarr.NDArray, values ...int32) *geo.Dataset {
	t.Helper()
	ctx := context.Background()
	s := zarr.NewMemoryStore()
	spec := &geo.DatasetSpec{Variables: []*geo.VariableSpec{
		{Name: "x", Dims: []string{"x"}, Data: &geo.Data{Values: x}},
		ints(t, "v", "x", values...),
	}}
	if err := geo.Write(ctx, s, "", spec, nil); err != nil {
		t.Fatal(err)
	}
	ds, err := geo.Open(ctx, geo.StoreSource(s), "")
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// Read takes slices with negative steps in any dimension, and counts the
// dimensions from the last one after an Ellipsis, as NumPy does.
func TestReadNegativeSteps(t *testing.T) {
	ctx := context.Background()
	values := make([]int32, 2*3*4*5)
	for i := range values {
		values[i] = int32(i)
	}
	a, err := zarr.FromSlice([]uint64{2, 3, 4, 5}, values)
	if err != nil {
		t.Fatal(err)
	}
	s := zarr.NewMemoryStore()
	spec := &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "v", Dims: []string{"time", "level", "lat", "lon"}, Data: &geo.Data{Values: a}}}}
	if err := geo.Write(ctx, s, "", spec, nil); err != nil {
		t.Fatal(err)
	}
	ds, err := geo.Open(ctx, geo.StoreSource(s), "")
	if err != nil {
		t.Fatal(err)
	}
	all, dots, step := zarr.All(), zarr.Ellipsis, zarr.SliceStep
	for _, c := range []struct {
		name  string
		sel   []zarr.DimSelector
		shape []uint64
		// The positions selected in each dimension.
		time, level, lat, lon []int
	}{
		{"[..., -1:-6:-1]", []zarr.DimSelector{dots, step(-1, -6, -1)}, []uint64{2, 3, 4, 5}, []int{0, 1}, []int{0, 1, 2}, []int{0, 1, 2, 3}, []int{4, 3, 2, 1, 0}},
		{"[..., -1:-5:-2, :]", []zarr.DimSelector{dots, step(-1, -5, -2), all}, []uint64{2, 3, 2, 5}, []int{0, 1}, []int{0, 1, 2}, []int{3, 1}, []int{0, 1, 2, 3, 4}},
		{"[1, ..., -1:-6:-1]", []zarr.DimSelector{zarr.Index(1), dots, step(-1, -6, -1)}, []uint64{3, 4, 5}, []int{1}, []int{0, 1, 2}, []int{0, 1, 2, 3}, []int{4, 3, 2, 1, 0}},
		{"[-1:-3:-1, ..., 3:0:-2]", []zarr.DimSelector{step(-1, -3, -1), dots, step(3, 0, -2)}, []uint64{2, 3, 4, 2}, []int{1, 0}, []int{0, 1, 2}, []int{0, 1, 2, 3}, []int{3, 1}},
		{"[..., 2, -1:-6:-1]", []zarr.DimSelector{dots, zarr.Index(2), step(-1, -6, -1)}, []uint64{2, 3, 5}, []int{0, 1}, []int{0, 1, 2}, []int{2}, []int{4, 3, 2, 1, 0}},
		{"[:, :, :, ..., 9:-3:-1]", []zarr.DimSelector{all, all, all, dots, step(9, -3, -1)}, []uint64{2, 3, 4, 2}, []int{0, 1}, []int{0, 1, 2}, []int{0, 1, 2, 3}, []int{4, 3}},
		{"[-1:-3:-1, ...]", []zarr.DimSelector{step(-1, -3, -1), dots}, []uint64{2, 3, 4, 5}, []int{1, 0}, []int{0, 1, 2}, []int{0, 1, 2, 3}, []int{0, 1, 2, 3, 4}},
		{"[:, 1:-4:-1, 3]", []zarr.DimSelector{all, step(1, -4, -1), zarr.Index(3)}, []uint64{2, 2, 5}, []int{0, 1}, []int{1, 0}, []int{3}, []int{0, 1, 2, 3, 4}},
	} {
		var want []float64
		for _, i := range c.time {
			for _, j := range c.level {
				for _, k := range c.lat {
					for _, l := range c.lon {
						want = append(want, float64(((i*3+j)*4+k)*5+l))
					}
				}
			}
		}
		d, err := ds.Variable("v").Read(ctx, c.sel...)
		if err != nil {
			t.Errorf("v%s: %v", c.name, err)
			continue
		}
		if got, err := d.Float64s(); err != nil || !slices.Equal(d.Shape, c.shape) || !slices.Equal(got, want) {
			t.Errorf("v%s = %v of shape %v, %v; want %v of shape %v", c.name, got, d.Shape, err, want, c.shape)
		}
	}
	// zarr-go's errors, and no other, for selections of too many dimensions.
	for _, sel := range [][]zarr.DimSelector{{dots, all, all, all, all, step(-1, -6, -1)}, {dots, step(-1, -3, -1), dots}} {
		_, want := ds.Variable("v").Array.Get(ctx, sel...)
		if _, err := ds.Variable("v").Read(ctx, sel...); err == nil || want == nil || err.Error() != want.Error() {
			t.Errorf("Read(%v): %v, want %v", sel, err, want)
		}
	}
}

// selected selects labels of x and reads v.
func selected(ctx context.Context, ds *geo.Dataset, label any, opts *geo.SelOptions) ([]float64, error) {
	sel, err := ds.Sel(ctx, map[string]any{"x": label}, opts)
	if err != nil {
		return nil, err
	}
	v := ds.Variable("v")
	d, err := v.Read(ctx, v.Selectors(sel)...)
	if err != nil {
		return nil, err
	}
	return d.Values.Float64s()
}

func coord[T zarr.Scalar](t *testing.T, values ...T) *zarr.NDArray {
	t.Helper()
	a, err := zarr.FromSlice([]uint64{uint64(len(values))}, values)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// A selection and the values of v it selects (nil: a missing label).
type selCase struct {
	label  any
	method string
	tol    any
	want   []float64
}

func checkSel(t *testing.T, ds *geo.Dataset, cases []selCase) {
	t.Helper()
	for _, c := range cases {
		got, err := selected(t.Context(), ds, c.label, &geo.SelOptions{Method: c.method, Tolerance: c.tol})
		what := fmt.Sprintf("sel %v (%T) method %q tolerance %v", c.label, c.label, c.method, c.tol)
		switch {
		case c.want == nil && !errors.Is(err, geo.ErrNotFound):
			t.Errorf("%s = %v, %v; want ErrNotFound", what, got, err)
		case c.want != nil && (err != nil || !slices.Equal(got, c.want)):
			t.Errorf("%s = %v, %v; want %v", what, got, err, c.want)
		}
	}
}

// Integer labels compare exactly, beyond 2⁵³ and 2⁶³ and up to the
// largest uint64, as pandas compares them. The expected values are
// xarray's (2026.9, pandas 3.1), except where noted.
func TestSelLargeIntegerLabels(t *testing.T) {
	const (
		p = uint64(1) << 53
		b = uint64(1) << 63
		m = uint64(math.MaxUint64)
	)
	t.Run("above 2^63", func(t *testing.T) {
		checkSel(t, coordDataset(t, coord(t, b, b+1), 7, 8), []selCase{
			{label: b + 1, want: []float64{8}},
			{label: b, want: []float64{7}},
			{label: b + 2},
			{label: -1},
			{label: []uint64{b + 1}, want: []float64{8}},
			{label: []any{b + 1, b}, want: []float64{8, 7}},
			{label: float64(b), want: []float64{7}},
			{label: float64(b + 2048)},
			{label: b + 2, method: "nearest", want: []float64{8}},
			{label: 0, method: "nearest", want: []float64{7}},
			{label: -1, method: "nearest", want: []float64{7}},
			{label: b + 1, method: "nearest", tol: 0, want: []float64{8}},
			{label: b + 5, method: "pad", want: []float64{8}},
			{label: b - 5, method: "bfill", want: []float64{7}},
			{label: geo.LabelSlice{Start: b + 1}, want: []float64{8}},
			{label: geo.LabelSlice{Stop: b}, want: []float64{7}},
		})
	})
	t.Run("largest uint64", func(t *testing.T) {
		checkSel(t, coordDataset(t, coord(t, 0, m-1, m), 1, 2, 3), []selCase{
			{label: m, want: []float64{3}},
			{label: m - 1, want: []float64{2}},
			{label: math.Ldexp(1, 64)}, // 2⁶⁴, which float64(m) rounds to
			{label: m - 3, method: "nearest", want: []float64{2}},
			{label: b, method: "nearest", want: []float64{2}},
			{label: b + 2, method: "nearest", want: []float64{2}},
			{label: m - 2, method: "nearest", tol: 1, want: []float64{2}},
			{label: m - 3, method: "nearest", tol: 1},
		})
	})
	t.Run("around 2^53", func(t *testing.T) {
		for _, x := range []*zarr.NDArray{coord(t, p, p+1, p+2), coord(t, int64(p), int64(p+1), int64(p+2))} {
			checkSel(t, coordDataset(t, x, 1, 2, 3), []selCase{
				{label: p + 1, want: []float64{2}},
				{label: int64(p + 1), want: []float64{2}},
				{label: []uint64{p + 1}, want: []float64{2}},
				{label: p + 1, method: "nearest", want: []float64{2}},
				{label: float64(p + 2), want: []float64{3}},
				{label: float64(p + 1), want: []float64{1}}, // the float is 2⁵³
			})
		}
	})
	t.Run("int64 index below 2^63", func(t *testing.T) {
		checkSel(t, coordDataset(t, coord(t, int64(b-2), int64(b-1)), 1, 2), []selCase{
			{label: b},
			{label: b - 1, want: []float64{2}},
			{label: []uint64{b}},
			{label: float64(b)},
			{label: b, method: "nearest", want: []float64{2}},
			{label: b + 5, method: "nearest", want: []float64{2}},
			{label: b + 5, method: "nearest", tol: 3},
			{label: b + 5, method: "nearest", tol: 6, want: []float64{2}},
			{label: b + 5, method: "pad", want: []float64{2}},
			{label: b + 5, method: "bfill"},
			{label: geo.LabelSlice{Stop: b}, want: []float64{1, 2}},
		})
	})
	t.Run("int64 extremes", func(t *testing.T) {
		checkSel(t, coordDataset(t, coord(t, int64(math.MinInt64), int64(math.MaxInt64)), 1, 2), []selCase{
			{label: int64(math.MinInt64), want: []float64{1}},
			{label: m, method: "nearest", want: []float64{2}},
			{label: m, method: "nearest", tol: float64(b), want: []float64{2}},
			{label: m, method: "nearest", tol: float64(b - 1<<10)},
		})
	})
}

// pandas computes the distances of nearest and tolerance in the index's
// integer type, which wraps around: the nearest label to 1 in an unsigned
// [0, 10] is 10, and to -1 in [MinInt64, MaxInt64] is MaxInt64. Go
// measures them exactly.
func TestSelExactDistances(t *testing.T) {
	checkSel(t, coordDataset(t, coord(t, uint64(0), 10), 0, 10), []selCase{
		{label: 1, method: "nearest", want: []float64{0}},
		{label: uint64(1), method: "nearest", want: []float64{0}},
		{label: 9, method: "nearest", want: []float64{10}},
		{label: 11, method: "nearest", want: []float64{10}},
		{label: 1, method: "nearest", tol: 2, want: []float64{0}},
		{label: 1, method: "pad", tol: 2, want: []float64{0}},
		{label: 11, method: "nearest", tol: 2, want: []float64{10}},
	})
	const b = uint64(1) << 63
	checkSel(t, coordDataset(t, coord(t, uint64(0), math.MaxUint64-1, math.MaxUint64), 1, 2, 3), []selCase{
		{label: b - 2, method: "nearest", want: []float64{1}},
	})
	checkSel(t, coordDataset(t, coord(t, int64(math.MinInt64), int64(math.MaxInt64)), 1, 2), []selCase{
		{label: -1, method: "nearest", want: []float64{1}},
		{label: 0, method: "nearest", want: []float64{2}},
	})
}

// On an empty coordinate every label is missing, whatever the method, and
// an empty list selects nothing, as in xarray.
func TestSelEmptyCoordinate(t *testing.T) {
	coords := map[string]*zarr.NDArray{
		"int64":   coord[int64](t),
		"uint64":  coord[uint64](t),
		"float64": coord[float64](t),
	}
	var err error
	if coords["datetime64"], err = zarr.FromValues([]uint64{0}, zarr.Datetime64("ns", 1), []int64{}); err != nil {
		t.Fatal(err)
	}
	if coords["string"], err = zarr.FromValues([]uint64{0}, zarr.FixedLengthUTF32(1), []string{}); err != nil {
		t.Fatal(err)
	}
	labels := map[string]any{
		"int64": 1, "uint64": 1, "float64": 1.0, "string": "a",
		"datetime64": time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	tols := map[string]any{"datetime64": time.Hour, "string": nil}
	for kind, x := range coords {
		ds := coordDataset(t, x)
		label := labels[kind]
		tol, ok := tols[kind]
		if !ok {
			tol = 1
		}
		var cases []selCase
		for _, method := range []string{"", "nearest", "pad", "ffill", "backfill", "bfill"} {
			cases = append(cases,
				selCase{label: label, method: method},
				selCase{label: []any{label}, method: method},
				selCase{label: []any{}, method: method, want: []float64{}},
			)
			if method != "" {
				cases = append(cases, selCase{label: label, method: method, tol: tol})
			}
		}
		cases = append(cases, selCase{label: geo.LabelSlice{Start: label}, want: []float64{}})
		t.Run(kind, func(t *testing.T) { checkSel(t, ds, cases) })
	}
}

// Simultaneous first selections, of the same dimension and of different
// ones, read each index once and agree (run with -race).
func TestConcurrentFirstSelections(t *testing.T) {
	ctx := t.Context()
	s := zarr.NewMemoryStore()
	spec := &geo.DatasetSpec{Variables: []*geo.VariableSpec{
		ints(t, "x", "x", 10, 20, 30), ints(t, "y", "y", 1, 2), ints(t, "t", "t", 5),
	}}
	if err := geo.Write(ctx, s, "", spec, nil); err != nil {
		t.Fatal(err)
	}
	for _, dims := range [][]string{{"x"}, {"x", "y", "t"}} {
		ds, err := geo.Open(ctx, geo.StoreSource(s), "")
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]int64{"x": 1, "y": 0, "t": 0}
		labels := map[string]any{"x": 20, "y": 1, "t": 5}
		var start, wg sync.WaitGroup
		start.Add(1)
		indexes := make([]*geo.Index, 16)
		for g := range indexes {
			wg.Go(func() {
				start.Wait()
				d := dims[g%len(dims)]
				sel, err := ds.Sel(ctx, map[string]any{d: labels[d]}, nil)
				if err != nil {
					t.Error(err)
					return
				}
				if got := sel[d]; got != zarr.Index(want[d]) {
					t.Errorf("%s: selected %v, want %d", d, got, want[d])
				}
				indexes[g], err = ds.Index(ctx, d)
				if err != nil {
					t.Error(err)
				}
			})
		}
		start.Done()
		wg.Wait()
		for g, ix := range indexes {
			if first := indexes[g%len(dims)]; ix != first {
				t.Errorf("dimension %s has two indexes", dims[g%len(dims)])
			}
		}
	}
}

// failingGets fails the reads of keys under prefix while fail is set.
type failingGets struct {
	*zarr.MemoryStore
	prefix string
	mu     sync.Mutex
	fail   bool
}

func (s *failingGets) Get(ctx context.Context, key string, r zarr.ByteRange) ([]byte, bool, error) {
	s.mu.Lock()
	fail := s.fail && strings.HasPrefix(key, s.prefix)
	s.mu.Unlock()
	if fail {
		return nil, false, context.Canceled
	}
	return s.MemoryStore.Get(ctx, key, r)
}

// A failed read of an index (a cancelled one, say) is not kept: the next
// selection reads the coordinate again.
func TestIndexReadRetried(t *testing.T) {
	ctx := t.Context()
	s := &failingGets{MemoryStore: zarr.NewMemoryStore(), prefix: "x/c"}
	spec := &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "x", "x", 10, 20)}}
	if err := geo.Write(ctx, s.MemoryStore, "", spec, nil); err != nil {
		t.Fatal(err)
	}
	ds, err := geo.Open(ctx, geo.StoreSource(s), "")
	if err != nil {
		t.Fatal(err)
	}
	s.fail = true
	if _, err := ds.Sel(ctx, map[string]any{"x": 20}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("failing read: %v", err)
	}
	s.mu.Lock()
	s.fail = false
	s.mu.Unlock()
	sel, err := ds.Sel(ctx, map[string]any{"x": 20}, nil)
	if err != nil || sel["x"] != zarr.Index(1) {
		t.Errorf("after the failure: %v, %v", sel, err)
	}
}

// BenchmarkSelNearest selects, with "nearest", the label halfway between
// the last two of a cached index of 10, 20, 30, ... (or of those labels
// in decreasing order).
func BenchmarkSelNearest(b *testing.B) {
	ctx := b.Context()
	for _, order := range []string{"increasing", "decreasing"} {
		for _, n := range []int{1_000, 10_000, 100_000} {
			x := make([]int64, n)
			for i := range x {
				x[i] = 10 * int64(i+1)
			}
			if order == "decreasing" {
				slices.Reverse(x)
			}
			a, err := zarr.FromSlice([]uint64{uint64(n)}, x)
			if err != nil {
				b.Fatal(err)
			}
			s := zarr.NewMemoryStore()
			spec := &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "x", Dims: []string{"x"}, Data: &geo.Data{Values: a}}}}
			if err := geo.Write(ctx, s, "", spec, nil); err != nil {
				b.Fatal(err)
			}
			ds, err := geo.Open(ctx, geo.StoreSource(s), "")
			if err != nil {
				b.Fatal(err)
			}
			if _, err := ds.Index(ctx, "x"); err != nil {
				b.Fatal(err)
			}
			labels := map[string]any{"x": (x[n-2] + x[n-1]) / 2}
			opts := &geo.SelOptions{Method: "nearest"}
			b.Run(fmt.Sprintf("%s/n=%d", order, n), func(b *testing.B) {
				for b.Loop() {
					if _, err := ds.Sel(ctx, labels, opts); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// Sel finds the same positions on a native datetime64 coordinate, as
// zarr-python writes a NumPy datetime64 array, whatever its unit: CF
// decoding passes it through in that unit.
func TestSelNativeDatetimeUnits(t *testing.T) {
	ctx := t.Context()
	day := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	times := []time.Time{day, day.AddDate(0, 0, 1), day.AddDate(0, 0, 2)}
	for _, unit := range []string{"ns", "us", "ms", "s"} {
		dt := zarr.Datetime64(unit, 1)
		s := zarr.NewMemoryStore()
		if _, err := zarr.CreateGroup(ctx, s, "", zarr.GroupSpec{ZarrFormat: 3}, nil); err != nil {
			t.Fatal(err)
		}
		arr, err := zarr.CreateArray(ctx, s, "time", zarr.ArraySpec{ZarrFormat: 3, Shape: []uint64{3}, ChunkShape: []uint64{3}, Type: dt, DimensionNames: []string{"time"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		a, err := zarr.FromValues([]uint64{3}, dt, times)
		if err != nil {
			t.Fatal(err)
		}
		if err := arr.Write(ctx, []uint64{0}, a); err != nil {
			t.Fatal(err)
		}
		ds, err := geo.Open(ctx, geo.StoreSource(s), "")
		if err != nil {
			t.Fatal(err)
		}
		if got, want := ds.Variable("time").DataType(), "datetime64["+unit+"]"; got != want {
			t.Errorf("time decodes as %s, want %s", got, want)
		}
		for _, c := range []struct {
			label any
			opts  *geo.SelOptions
			want  zarr.DimSelector
		}{
			{times[1], nil, zarr.Index(1)},
			{"2000-01-02", nil, zarr.Index(1)},
			{day.Add(5 * time.Hour), &geo.SelOptions{Method: "nearest"}, zarr.Index(0)},
		} {
			sel, err := ds.Sel(ctx, map[string]any{"time": c.label}, c.opts)
			if err != nil {
				t.Errorf("datetime64[%s] sel %v %+v: %v", unit, c.label, c.opts, err)
			} else if sel["time"] != c.want {
				t.Errorf("datetime64[%s] sel %v %+v: selector %v, want %v", unit, c.label, c.opts, sel["time"], c.want)
			}
		}
	}
}

// Sel finds the same positions on a native timedelta64 coordinate, as
// zarr-python writes a NumPy timedelta64 array, in weeks or a scaled unit
// as in nanoseconds: CF decoding passes it through in its unit (#65).
func TestSelNativeTimedeltaUnits(t *testing.T) {
	ctx := t.Context()
	const week = 7 * 24 * time.Hour
	leads := []time.Duration{week, 2 * week, 3 * week}
	for _, dt := range []zarr.DataType{zarr.Timedelta64("ns", 1), zarr.Timedelta64("s", 1), zarr.Timedelta64("W", 1), zarr.Timedelta64("s", 10)} {
		s := zarr.NewMemoryStore()
		if _, err := zarr.CreateGroup(ctx, s, "", zarr.GroupSpec{ZarrFormat: 3}, nil); err != nil {
			t.Fatal(err)
		}
		arr, err := zarr.CreateArray(ctx, s, "lead", zarr.ArraySpec{ZarrFormat: 3, Shape: []uint64{3}, ChunkShape: []uint64{3}, Type: dt, DimensionNames: []string{"lead"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		a, err := zarr.FromValues([]uint64{3}, dt, leads)
		if err != nil {
			t.Fatal(err)
		}
		if err := arr.Write(ctx, []uint64{0}, a); err != nil {
			t.Fatal(err)
		}
		ds, err := geo.Open(ctx, geo.StoreSource(s), "")
		if err != nil {
			t.Fatal(err)
		}
		if got, want := ds.Variable("lead").DataType(), geo.NumPyType(dt); got != want {
			t.Errorf("lead decodes as %s, want %s", got, want)
		}
		for _, c := range []struct {
			label any
			opts  *geo.SelOptions
			want  zarr.DimSelector
		}{
			{leads[1], nil, zarr.Index(1)},
			{week + 32*time.Hour, &geo.SelOptions{Method: "nearest"}, zarr.Index(0)},
			{week + 32*time.Hour, &geo.SelOptions{Method: "nearest", Tolerance: 2 * 24 * time.Hour}, zarr.Index(0)},
		} {
			sel, err := ds.Sel(ctx, map[string]any{"lead": c.label}, c.opts)
			if err != nil {
				t.Errorf("%s sel %v %+v: %v", geo.NumPyType(dt), c.label, c.opts, err)
			} else if sel["lead"] != c.want {
				t.Errorf("%s sel %v %+v: selector %v, want %v", geo.NumPyType(dt), c.label, c.opts, sel["lead"], c.want)
			}
		}
	}
}
