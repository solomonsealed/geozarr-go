package geozarr

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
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

// find, fill and searchsortedMonotonic find what scanning every label finds,
// on increasing, decreasing, duplicate and unsorted indexes of every kind,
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
			"unsorted duplicates":   append(slices.Clone(dup[1:]), dup[0]),
		}
		if missing := map[string]any{"float64": nan, "float32": float32(nan), "datetime64": int64(nat), "timedelta64": int64(nat)}[c.name]; missing != nil {
			variants["missing labels"] = append(append([]any{missing}, c.values...), missing)
			variants["one missing label"] = append(slices.Clone(c.values), missing)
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
			if !ix.increasing && !ix.decreasing {
				ix.mapOnce.Do(ix.mapLabels)
			}
			if want := !strings.Contains(name, "duplicates") && name != "missing labels"; ix.unique != want {
				t.Errorf("%s %s %v: unique %t", c.name, name, values, ix.unique)
			}
			for _, v := range labels {
				l := ix.convert(v)
				if l.bad {
					continue
				}
				what := fmt.Sprintf("%s %s %v: label %v (%T)", c.name, name, values, v, v)
				var hits []int
				for k := range ix.n {
					if ix.equalAt(k, l) {
						hits = append(hits, k)
					}
				}
				for _, scans := range []int64{0, maxScans} {
					ix.scans.Store(scans)
					if got := ix.find(l); !slices.Equal(got, hits) {
						t.Errorf("%s: find after %d scans = %v; want %v", what, scans, got, hits)
					}
				}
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

var errPanic = errors.New("panic")

// selNoPanic is ix.sel, reporting a panic as an errPanic error.
func selNoPanic(ix *Index, v any, opts SelOptions) (got zarr.DimSelector, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", errPanic, r)
		}
	}()
	return ix.sel(v, opts)
}

// Copies of one timedelta coordinate stored in different timedelta64
// units, scaled ones included, select the same positions with Duration
// labels and tolerances: NewIndex holds them in nanoseconds, as their
// labels are, and pandas compares durations across units. A number as a
// tolerance is in nanoseconds, as pandas reads it (#65).
func TestTimedeltaIndexUnits(t *testing.T) {
	const week = 7 * 24 * time.Hour
	cases := []struct {
		name  string
		label any
		opts  SelOptions
		want  zarr.DimSelector // nil: not found
	}{
		{"Duration", 2 * week, SelOptions{}, zarr.Index(1)},
		{"a nanosecond off", 2*week + 1, SelOptions{}, nil},
		{"list", []time.Duration{3 * week, week}, SelOptions{}, zarr.Indices(2, 0)},
		{"nearest", week + 32*time.Hour, SelOptions{Method: "nearest"}, zarr.Index(0)},
		{"nearest past the middle", 2*week - 32*time.Hour, SelOptions{Method: "nearest"}, zarr.Index(1)},
		{"nearest within tolerance", week + 32*time.Hour, SelOptions{Method: "nearest", Tolerance: 48 * time.Hour}, zarr.Index(0)},
		{"nearest beyond tolerance", week + 32*time.Hour, SelOptions{Method: "nearest", Tolerance: 24 * time.Hour}, nil},
		{"tolerance in nanoseconds", week + 32*time.Hour, SelOptions{Method: "nearest", Tolerance: int64(48 * time.Hour)}, zarr.Index(0)},
		{"tolerance of 172800 nanoseconds", week + 32*time.Hour, SelOptions{Method: "nearest", Tolerance: 172800}, nil},
		{"pad", 2*week - time.Nanosecond, SelOptions{Method: "pad"}, zarr.Index(0)},
		{"backfill", week + time.Nanosecond, SelOptions{Method: "backfill"}, zarr.Index(1)},
		{"slice", LabelSlice{Start: week + time.Hour, Stop: 3 * week}, SelOptions{}, zarr.SliceStep(1, 3, 1)},
		{"a number", int64(2), SelOptions{}, nil},
	}
	for _, dt := range []zarr.DataType{
		zarr.Timedelta64("ns", 1), zarr.Timedelta64("us", 1), zarr.Timedelta64("ms", 1), zarr.Timedelta64("s", 1),
		zarr.Timedelta64("m", 1), zarr.Timedelta64("h", 1), zarr.Timedelta64("D", 1), zarr.Timedelta64("W", 1),
		zarr.Timedelta64("s", 10), zarr.Timedelta64("h", 6), zarr.Timedelta64("D", 7), zarr.Timedelta64("ps", 1),
	} {
		a, err := zarr.FromValues([]uint64{3}, dt, []time.Duration{week, 2 * week, 3 * week})
		if err != nil {
			t.Fatal(err)
		}
		ix, err := NewIndex("lead", &Data{Values: a})
		if err != nil {
			t.Fatalf("%s: %v", NumPyType(dt), err)
		}
		for _, c := range cases {
			got, err := selNoPanic(ix, c.label, c.opts)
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

// A timedelta64 index below a nanosecond rounds down to nanoseconds, as
// NumPy casts it (pandas indexes it so), keeps NaT, and refuses durations
// beyond timedelta64[ns] and units of no fixed length. A Duration label
// finds a position or an error, without panicking, for every unit
// NewIndex accepts (#65).
func TestTimedeltaIndexOtherUnits(t *testing.T) {
	for _, c := range []struct {
		dt     zarr.DataType
		counts []int64
		want   []int64 // nanoseconds; nil: refused
	}{
		{zarr.Timedelta64("ps", 1), []int64{-1500, -1, 0, 1, 1500, 3500}, []int64{-2, -1, 0, 0, 1, 3}},
		{zarr.Timedelta64("fs", 1), []int64{1, 2, 3}, []int64{0, 0, 0}},
		{zarr.Timedelta64("as", 1), []int64{-1_500_000_000, 2_000_000_000, 3_000_000_000}, []int64{-2, 2, 3}},
		{zarr.Timedelta64("as", 10), []int64{math.MaxInt64}, []int64{92_233_720_368}},
		{zarr.Timedelta64("ps", 500), []int64{-3, 3}, []int64{-2, 1}},
		{zarr.Timedelta64("W", 1), []int64{-1, int64(nat), 2}, []int64{-604_800e9, nat, 1_209_600e9}},
		{zarr.Timedelta64("W", 1), []int64{1, 15_250}, []int64{604_800e9, 15_250 * 604_800e9}},
		{zarr.Timedelta64("W", 1), []int64{1, 15_251}, nil}, // 292 years and a week
		{zarr.Timedelta64("W", 1), []int64{-15_251}, nil},
		{zarr.Timedelta64("s", 1), []int64{math.MaxInt64 / 1_000_000_000}, []int64{math.MaxInt64 / 1_000_000_000 * 1_000_000_000}},
		{zarr.Timedelta64("s", 1), []int64{math.MaxInt64/1_000_000_000 + 1}, nil},
		{zarr.Timedelta64("ns", 2), []int64{math.MaxInt64/2 + 1}, nil},
		{zarr.Timedelta64("ns", 2), []int64{-3, math.MaxInt64 / 2}, []int64{-6, math.MaxInt64 - 1}},
		{zarr.Timedelta64("Y", 1), []int64{1, 2, 3}, nil},
		{zarr.Timedelta64("M", 1), []int64{1, 2, 3}, nil},
		{zarr.Timedelta64("generic", 1), []int64{1, 2, 3}, nil},
	} {
		a, err := zarr.FromValues([]uint64{uint64(len(c.counts))}, c.dt, c.counts)
		if err != nil {
			t.Fatal(err)
		}
		ix, err := NewIndex("lead", &Data{Values: a})
		switch {
		case c.want == nil:
			if !errors.Is(err, ErrUnsupported) {
				t.Errorf("%s %v: error %v; want ErrUnsupported", NumPyType(c.dt), c.counts, err)
			}
		case err != nil:
			t.Errorf("%s %v: %v", NumPyType(c.dt), c.counts, err)
		case !slices.Equal(ix.i, c.want):
			t.Errorf("%s %v: indexed as %v ns, want %v", NumPyType(c.dt), c.counts, ix.i, c.want)
		}
	}

	for _, unit := range []string{"Y", "M", "W", "D", "h", "m", "s", "ms", "us", "ns", "ps", "fs", "as", "generic"} {
		for _, scale := range []int{1, 10} {
			dt := zarr.Timedelta64(unit, scale)
			a, err := zarr.FromValues([]uint64{3}, dt, []int64{1, 2, 3})
			if err != nil {
				t.Fatal(err)
			}
			ix, err := NewIndex("lead", &Data{Values: a})
			if err != nil {
				if !errors.Is(err, ErrUnsupported) {
					t.Errorf("%s: NewIndex: %v; want ErrUnsupported", NumPyType(dt), err)
				}
				continue
			}
			for _, label := range []time.Duration{0, time.Nanosecond, 2 * time.Second, 14 * 24 * time.Hour} {
				for _, method := range []string{"", "nearest", "pad", "backfill"} {
					opts := SelOptions{Method: method}
					if method != "" {
						opts.Tolerance = time.Hour
					}
					if _, err := selNoPanic(ix, label, opts); errors.Is(err, errPanic) {
						t.Errorf("%s: sel %v (method %q): %v", NumPyType(dt), label, method, err)
					}
				}
			}
		}
	}
}

// Making an index allocates no more for many labels than for few. Only a list
// of labels, or many lookups, map the labels of an index in no order, and
// only if none of them appears twice.
func TestIndexAllocations(t *testing.T) {
	index := func(n int, label func(k int) int64) *Data {
		v := make([]int64, n)
		for k := range v {
			v[k] = label(k)
		}
		a, err := zarr.FromSlice([]uint64{uint64(n)}, v)
		if err != nil {
			t.Fatal(err)
		}
		return &Data{Values: a}
	}
	const few, many = 100, 10_000
	for order, label := range map[string]func(k int) int64{
		"increasing": func(k int) int64 { return int64(k) },
		"decreasing": func(k int) int64 { return int64(-k) },
		"unsorted":   func(k int) int64 { return int64(k * 7919 % 10_007) },
	} {
		allocs := func(n int) float64 {
			d := index(n, label)
			return testing.AllocsPerRun(5, func() {
				ix, err := NewIndex("x", d)
				if err != nil {
					t.Fatal(err)
				}
				if hits := ix.find(intLabel(label(n / 2))); len(hits) != 1 || hits[0] != n/2 {
					t.Fatalf("%s: found label %d at %v", order, n/2, hits)
				}
			})
		}
		if a, b := allocs(few), allocs(many); b > a {
			t.Errorf("%s: %.0f allocations for an index of %d labels, %.0f for %d", order, a, few, b, many)
		}
	}
	ix, err := NewIndex("x", index(many, func(k int) int64 { return int64(k % 5000) }))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 * maxScans {
		if hits := ix.find(intLabel(3)); !slices.Equal(hits, []int{3, 5003}) {
			t.Fatalf("found 3 at %v", hits)
		}
	}
	if ix.byNumber != nil {
		t.Error("an index with duplicates keeps a map")
	}
}

// Several goroutines can look labels up in one unsorted index (run with
// -race).
func TestConcurrentLookups(t *testing.T) {
	a, err := zarr.FromSlice([]uint64{5}, []int64{30, 10, 50, 20, 40})
	if err != nil {
		t.Fatal(err)
	}
	ix, err := NewIndex("x", &Data{Values: a})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range maxScans {
				if hits := ix.find(intLabel(20)); len(hits) != 1 || hits[0] != 3 {
					t.Errorf("found 20 at %v", hits)
				}
			}
			if pos, err := ix.getIndexer([]any{40, 30, 5}, "", nil); err != nil || !slices.Equal(pos, []int{4, 0, -1}) {
				t.Errorf("found 40, 30 and 5 at %v, %v", pos, err)
			}
		})
	}
	wg.Wait()
}
