package geozarr

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	zarr "github.com/solomonsealed/zarr-go"
)

// Integers compare exactly with floats, and their differences do not
// overflow.
func TestI128(t *testing.T) {
	maxU, minI := u128(math.MaxUint64), i128Of(math.MinInt64)
	span := maxU.sub(minI) // 2⁶⁴ - 1 + 2⁶³
	for _, c := range []struct {
		a    i128
		f    float64
		want int
	}{
		{i128{}, 0, 0},
		{i128{}, math.Copysign(0, -1), 0},
		{i128{}, 0.5, -1},
		{i128{}, -0.5, 1},
		{i128Of(-1), -0.5, -1},
		{i128Of(-1), -1.5, 1},
		{maxU, 0x1p64, -1},                  // float64(MaxUint64) is 2⁶⁴
		{maxU, 0x1p64 - 2048, 1},            // the float below 2⁶⁴
		{u128(1 << 63), 0x1p63, 0},          // 2⁶³
		{i128Of(math.MaxInt64), 0x1p63, -1}, // float64(MaxInt64) is 2⁶³
		{minI, -0x1p63, 0},
		{minI, -0x1p63 - 2048, 1},
		{span, 1.5 * 0x1p64, -1},
		{span, 1.5*0x1p64 - 4096, 1},
		{maxU, math.Inf(1), -1},
		{minI, math.Inf(-1), 1},
		{maxU, 0x1p127, -1},
		{minI, -0x1p127, 1},
	} {
		if got := cmpI128Float(c.a, c.f); got != c.want {
			t.Errorf("cmpI128Float(%+v, %g) = %d, want %d", c.a, c.f, got, c.want)
		}
	}
	if span.cmp(i128{hi: 1, lo: 1<<63 - 1}) != 0 {
		t.Errorf("MaxUint64 - MinInt64 = %+v", span)
	}
	if d := minI.sub(maxU).abs(); d != span {
		t.Errorf("|MinInt64 - MaxUint64| = %+v", d)
	}
	if d := i128Of(-5).abs(); d != u128(5) {
		t.Errorf("|-5| = %+v", d)
	}
}

// fillScan and searchsortedScan are fill and searchsortedMonotonic as they
// were before they searched decreasing indexes and exact matches by
// bisection, scanning every label.
func fillScan(ix *Index, l label, back bool) int {
	for k := range ix.n {
		if ix.equalAt(k, l) {
			return k
		}
	}
	pos, _ := searchsortedScan(ix, l, back)
	if !back {
		return pos - 1
	}
	if pos == ix.n {
		return -1
	}
	return pos
}

func searchsortedScan(ix *Index, l label, right bool) (int, bool) {
	switch {
	case ix.increasing:
		return ix.searchsorted(l, right), true
	case ix.decreasing:
		n := 0
		for k := range ix.n {
			c := ix.cmpTotal(k, l)
			if (!right && c <= 0) || (right && c < 0) {
				n++
			}
		}
		return ix.n - n, true
	}
	return 0, false
}

// fill and searchsortedMonotonic find what scanning every label finds, on
// increasing, decreasing, duplicate and unsorted indexes of every kind,
// for labels on, between and beyond the labels of the index, and of other
// types.
func TestFillBisects(t *testing.T) {
	f64, _ := zarr.ParseDataType("float64")
	f32, _ := zarr.ParseDataType("float32")
	i64, _ := zarr.ParseDataType("int64")
	u64, _ := zarr.ParseDataType("uint64")
	const p, b = 1 << 53, 1 << 63
	day := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	hours := func(h ...int) []any {
		var out []any
		for _, x := range h {
			out = append(out, day.Add(time.Duration(x)*time.Hour))
		}
		return out
	}
	nan, inf := math.NaN(), math.Inf(1)
	for _, c := range []struct {
		name   string
		dt     zarr.DataType
		values []any // unique, increasing
		labels []any // besides the values
	}{
		{"float64", f64, []any{-inf, -2.5, 0.0, 1.0, 3.5, 0x1p53, inf}, []any{
			-3, -1, math.Copysign(0, -1), 0.5, int64(1), uint64(1), 2, 4, p + 1, 1e300, uint64(math.MaxUint64), nan, "a"}},
		{"float32", f32, []any{float32(-1.5), float32(0.25), float32(3), float32(1 << 24), float32(1<<24 + 2)}, []any{
			-2, 0, 0.3, 1<<24 + 1, int64(1<<24 + 3), 1e40, -1e40, nan}},
		{"int64", i64, []any{int64(math.MinInt64), int64(-3), int64(0), int64(p), int64(p + 1), int64(math.MaxInt64)}, []any{
			-4, -2.5, 0.0, 0.5, float64(p), float64(p) + 2, p + 2, uint64(b), 0x1p63, -0x1p63, uint64(math.MaxUint64), nan, inf, -inf, "a"}},
		{"uint64", u64, []any{uint64(0), uint64(5), uint64(b - 1), uint64(b), uint64(b + 1), uint64(math.MaxUint64)}, []any{
			-1, 4.5, 6, int64(math.MaxInt64), uint64(b + 2), 0x1p63, 0x1p64, nan, inf}},
		{"datetime64", zarr.Datetime64("ns", 1), hours(-30, 0, 1, 7, 48), append(hours(-31, -1, 2, 8, 49), "2000-01-01", day.Add(time.Nanosecond), 3)},
		{"timedelta64", zarr.Timedelta64("s", 1), []any{int64(-10), int64(0), int64(3), int64(7)}, []any{
			-11 * time.Second, -10 * time.Second, time.Duration(0), 1500 * time.Millisecond, 3 * time.Second, 3*time.Second + 1, 7 * time.Second, 8 * time.Second}},
		{"string", zarr.FixedLengthUTF32(2), []any{"a", "b", "ba", "c"}, []any{"", "aa", "bb", "d", 1}},
		{"NaN", f64, []any{nan}, []any{0.0, inf, -inf}},
		{"NaT", zarr.Datetime64("ns", 1), []any{int64(nat)}, hours(0)},
	} {
		n := len(c.values)
		dup := slices.Insert(slices.Clone(c.values), 1, c.values[min(1, n-1)])
		variants := map[string][]any{
			"increasing":            c.values,
			"decreasing":            slices.Clone(c.values),
			"duplicates":            dup,
			"decreasing duplicates": slices.Clone(dup),
			"unsorted":              append(slices.Clone(c.values[1:]), c.values[0]),
		}
		slices.Reverse(variants["decreasing"])
		slices.Reverse(variants["decreasing duplicates"])
		labels := append(slices.Clone(c.values), c.labels...)
		for name, values := range variants {
			a, err := zarr.FromValues([]uint64{uint64(len(values))}, c.dt, values)
			if err != nil {
				t.Fatal(err)
			}
			ix, err := NewIndex("x", &Data{Values: a})
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range labels {
				l := ix.convert(v)
				if l.bad {
					continue
				}
				what := fmt.Sprintf("%s %s %v: label %v (%T)", c.name, name, values, v, v)
				for _, right := range []bool{false, true} {
					got, gotOK := ix.searchsortedMonotonic(l, right)
					want, wantOK := searchsortedScan(ix, l, right)
					if got != want || gotOK != wantOK {
						t.Errorf("%s: searchsortedMonotonic(right %t) = %d, %t; want %d, %t", what, right, got, gotOK, want, wantOK)
					}
				}
				if !ix.unique || !ix.increasing && !ix.decreasing {
					continue // getIndexer refuses to fill
				}
				for _, back := range []bool{false, true} {
					if got, want := ix.fill(l, back), fillScan(ix, l, back); got != want {
						t.Errorf("%s: fill(back %t) = %d; want %d", what, back, got, want)
					}
				}
			}
		}
	}
}

// Copies of one datetime coordinate stored in different datetime64 units
// (a native datetime64 Zarr array passes through CF decoding in its own
// unit) select the same positions, as pandas compares times across units.
func TestDatetimeIndexUnits(t *testing.T) {
	day := func(d int, after time.Duration) time.Time {
		return time.Date(2000, 1, d, 0, 0, 0, 0, time.UTC).Add(after)
	}
	cases := []struct {
		name  string
		label any
		opts  SelOptions
		want  zarr.DimSelector // nil: not found
	}{
		{"time.Time", day(2, 0), SelOptions{}, zarr.Index(1)},
		{"date string", "2000-01-02", SelOptions{}, zarr.Index(1)},
		{"Date", Date{Year: 2000, Month: 1, Day: 2, Calendar: "standard"}, SelOptions{}, zarr.Index(1)},
		{"a nanosecond off", day(2, time.Nanosecond), SelOptions{}, nil},
		{"list", []time.Time{day(3, 0), day(1, 0)}, SelOptions{}, zarr.Indices(2, 0)},
		{"nearest", day(1, 5*time.Hour), SelOptions{Method: "nearest"}, zarr.Index(0)},
		{"nearest after noon", day(1, 13*time.Hour), SelOptions{Method: "nearest"}, zarr.Index(1)},
		{"nearest within tolerance", day(1, 5*time.Hour), SelOptions{Method: "nearest", Tolerance: 6 * time.Hour}, zarr.Index(0)},
		{"nearest beyond tolerance", day(1, 5*time.Hour), SelOptions{Method: "nearest", Tolerance: 4 * time.Hour}, nil},
		{"pad", day(2, 23*time.Hour), SelOptions{Method: "pad"}, zarr.Index(1)},
		{"backfill", day(1, time.Hour), SelOptions{Method: "backfill"}, zarr.Index(1)},
		{"month string", "2000-01", SelOptions{}, zarr.Slice(0, 3)},
		{"slice of date strings", LabelSlice{Start: "2000-01-02"}, SelOptions{}, zarr.SliceStep(1, 3, 1)},
		{"slice of times", LabelSlice{Start: day(1, time.Hour), Stop: day(3, 0)}, SelOptions{}, zarr.SliceStep(1, 3, 1)},
	}
	for _, dt := range []zarr.DataType{
		zarr.Datetime64("ns", 1), zarr.Datetime64("us", 1), zarr.Datetime64("ms", 1), zarr.Datetime64("s", 1),
		zarr.Datetime64("m", 1), zarr.Datetime64("h", 1), zarr.Datetime64("D", 1), zarr.Datetime64("h", 6),
	} {
		a, err := zarr.FromValues([]uint64{3}, dt, []time.Time{day(1, 0), day(2, 0), day(3, 0)})
		if err != nil {
			t.Fatal(err)
		}
		ix, err := NewIndex("time", &Data{Values: a})
		if err != nil {
			t.Fatalf("%s: %v", NumPyType(dt), err)
		}
		for _, c := range cases {
			got, err := ix.sel(c.label, c.opts)
			switch {
			case c.want == nil:
				if !errors.Is(err, ErrNotFound) {
					t.Errorf("%s %s: selector %v, error %v; want ErrNotFound", NumPyType(dt), c.name, got, err)
				}
			case err != nil:
				t.Errorf("%s %s: %v", NumPyType(dt), c.name, err)
			case !reflect.DeepEqual(got, c.want):
				t.Errorf("%s %s: selector %v, want %v", NumPyType(dt), c.name, got, c.want)
			}
		}
	}
}

// A datetime64 index in a calendar unit selects by the instants its
// values start at, keeps NaT, and refuses values beyond datetime64[ns].
func TestDatetimeIndexOtherUnits(t *testing.T) {
	month := func(m int) time.Time { return time.Date(2000, time.Month(m), 1, 0, 0, 0, 0, time.UTC) }
	a, err := zarr.FromValues([]uint64{3}, zarr.Datetime64("M", 1), []time.Time{month(1), month(2), month(3)})
	if err != nil {
		t.Fatal(err)
	}
	ix, err := NewIndex("time", &Data{Values: a})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		label any
		want  zarr.DimSelector
	}{
		{month(2), zarr.Index(1)},
		{"2000-02-01", zarr.Index(1)},
		{"2000-02", zarr.Slice(1, 2)},
	} {
		if got, err := ix.sel(c.label, SelOptions{}); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("datetime64[M] %v: selector %v, error %v; want %v", c.label, got, err, c.want)
		}
	}

	a, err = zarr.FromValues([]uint64{3}, zarr.Datetime64("s", 1), []any{month(1), int64(nat), month(3)})
	if err != nil {
		t.Fatal(err)
	}
	if ix, err = NewIndex("time", &Data{Values: a}); err != nil {
		t.Fatal(err)
	}
	if ix.i[1] != nat {
		t.Errorf("NaT became %d", ix.i[1])
	}
	if got, err := ix.sel(month(3), SelOptions{}); err != nil || got != zarr.Index(2) {
		t.Errorf("datetime64[s] with NaT: selector %v, error %v; want 2", got, err)
	}

	far := time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC)
	a, err = zarr.FromValues([]uint64{2}, zarr.Datetime64("s", 1), []time.Time{month(1), far})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewIndex("time", &Data{Values: a}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("datetime64[s] in the year 3000: error %v; want ErrUnsupported", err)
	}
}
