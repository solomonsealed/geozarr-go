package geozarr

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/bits"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	zarr "github.com/solomonsealed/zarr-go"
)

// Label-based selection follows xarray's sel, which looks labels up in a
// pandas.Index of each dimension coordinate: Index.get_loc for single
// labels, get_indexer for lists and for the nearest, pad and backfill
// methods, and slice_indexer for slices, with pandas' rules for
// duplicates, unsorted coordinates, ties and partial date strings.

// ErrNotFound is wrapped by errors for labels not in an index.
var ErrNotFound = errors.New("geozarr: not all values found in index")

// A LabelSlice selects the labels from Start to Stop, both included (nil
// for open ends), as a Python slice of labels does.
type LabelSlice struct {
	Start, Stop any
	// Step selects every Step-th position (0 means 1).
	Step int
}

// SelOptions tunes Sel.
type SelOptions struct {
	// Method finds labels that are not in the index: "nearest", "pad"
	// (or "ffill") or "backfill" (or "bfill"). "" requires exact matches.
	Method string
	// Tolerance limits the distance of inexact matches (a number, or a
	// time.Duration for times, where a number is in nanoseconds, as
	// pandas reads it); nil means no limit.
	Tolerance any
}

// An Index holds the labels of a dimension coordinate.
type Index struct {
	// Dim is the dimension.
	Dim  string
	n    int
	kind byte // 'f', 'i', 'u', 'M' (datetime64), 'm' (timedelta64), 'U' (strings); times of any unit are held in ns
	size int  // float size, for casting labels
	f    []float64
	i    []int64 // 'i', 'M', 'm'
	u    []uint64
	s    []string

	increasing, decreasing bool
	unique                 bool // if neither, known after mapLabels

	resolution func() int // findResolution, called once

	// For an index that is neither increasing nor decreasing: how often find
	// went through every label, and what mapLabels makes to end that.
	scans    atomic.Int64
	mapOnce  sync.Once
	byNumber map[uint64]int
	byString map[string]int
}

// Len returns the number of labels.
func (ix *Index) Len() int { return ix.n }

// Index returns the index of dimension dim, read from its coordinate. It
// may be called from several goroutines: the first call for a dimension
// reads the coordinate and the others wait for it, or read it themselves
// if that read fails (its context may have been cancelled).
func (ds *Dataset) Index(ctx context.Context, dim string) (*Index, error) {
	return ds.indexes.get(ctx, dim, func() (*Index, error) { return ds.readIndex(ctx, dim) })
}

// loads holds values that are read once, by name. Its zero value is empty.
type loads[T any] struct {
	mu sync.Mutex
	m  map[string]*load[T]
}

// A load is a value being read, or read: done is closed when the read ends,
// and ok tells whether it succeeded.
type load[T any] struct {
	done  chan struct{}
	value T
	ok    bool
}

// get returns the value of name. The first call reads it and the others wait
// for that. A read that fails is forgotten, and each of them reads it itself.
func (l *loads[T]) get(ctx context.Context, name string, read func() (T, error)) (T, error) {
	for {
		l.mu.Lock()
		ld, loading := l.m[name]
		if !loading {
			if l.m == nil {
				l.m = map[string]*load[T]{}
			}
			ld = &load[T]{done: make(chan struct{})}
			l.m[name] = ld
		}
		l.mu.Unlock()
		if !loading {
			return l.read(name, ld, read)
		}
		select {
		case <-ld.done:
			if ld.ok {
				return ld.value, nil
			}
		case <-ctx.Done():
			var none T
			return none, ctx.Err()
		}
	}
}

// ready returns the value of name if it has been read.
func (l *loads[T]) ready(name string) (v T, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ld := l.m[name]; ld != nil && ld.ok {
		return ld.value, true
	}
	return v, false
}

func (l *loads[T]) read(name string, ld *load[T], read func() (T, error)) (T, error) {
	defer func() { // also if read panics
		l.mu.Lock()
		if !ld.ok {
			delete(l.m, name)
		}
		l.mu.Unlock()
		close(ld.done)
	}()
	v, err := read()
	if err == nil {
		l.mu.Lock()
		ld.value, ld.ok = v, true
		l.mu.Unlock()
	}
	return v, err
}

// readIndex reads the index of dimension dim.
func (ds *Dataset) readIndex(ctx context.Context, dim string) (*Index, error) {
	v := ds.Variables[dim]
	switch {
	case v == nil:
		return nil, fmt.Errorf("geozarr: no index for dimension %q (it has no coordinate)", dim)
	case len(v.Dims) != 1 || v.Dims[0] != dim:
		// As xarray, which makes no index of a coordinate of several
		// dimensions.
		return nil, fmt.Errorf("geozarr: no index for dimension %q (its coordinate has dimensions %v)", dim, v.Dims)
	}
	d, err := v.Read(ctx)
	if err != nil {
		return nil, err
	}
	return NewIndex(dim, d)
}

// NewIndex makes an index of decoded coordinate values. Datetimes and
// timedeltas of every unit are indexed in nanoseconds, as their labels
// are, so a value beyond datetime64[ns] or timedelta64[ns] is refused, as
// are timedeltas in years, months or the generic unit, which have no
// fixed length.
func NewIndex(dim string, d *Data) (*Index, error) {
	if d.Values == nil {
		return nil, fmt.Errorf("%w: indexing cftime dates", errUnsupported)
	}
	ix := &Index{Dim: dim, n: d.Len()}
	t := dtypeOf(d.Values.DataType)
	switch t.kind {
	case 'f':
		ix.kind, ix.size = 'f', t.size
		c, err := columnOf(d.Values, t)
		if err != nil {
			return nil, err
		}
		ix.f = c.f
	case 'i', 'b':
		c, err := columnOf(d.Values, t)
		if err != nil {
			return nil, err
		}
		if t.kind == 'b' {
			c, _ = c.astype(dtInt64)
		}
		ix.kind, ix.i = 'i', c.i
	case 'u':
		c, err := columnOf(d.Values, t)
		if err != nil {
			return nil, err
		}
		ix.kind, ix.u = 'u', c.u
	case 'M', 'm':
		c, err := columnOf(d.Values, t)
		if err != nil {
			return nil, err
		}
		ix.kind, ix.i = t.kind, c.i
		if t.unit != "ns" {
			// A native datetime64 or timedelta64 array keeps its unit
			// through CF decoding. Pandas compares times and durations
			// of different units by their instants and lengths.
			if t.kind == 'M' {
				ix.i, err = datetimeNanos(d.Values, c.i)
			} else {
				ix.i, err = timedeltaNanos(d.Values.DataType, c.i)
			}
			if err != nil {
				return nil, err
			}
		}
	case 'U', 'T', 'O':
		v, err := d.Values.Values()
		if err != nil {
			return nil, err
		}
		s, ok := v.([]string)
		if !ok {
			return nil, fmt.Errorf("%w: indexing %s values", errUnsupported, t)
		}
		ix.kind, ix.s = 'U', s
	default:
		return nil, fmt.Errorf("%w: indexing %s values", errUnsupported, t)
	}
	ix.increasing, ix.decreasing, ix.unique = true, true, true
	for k := 1; k < ix.n && (ix.increasing || ix.decreasing); k++ {
		c, comparable := ix.cmpAt(k-1, k)
		ix.increasing = ix.increasing && comparable && c <= 0
		ix.decreasing = ix.decreasing && comparable && c >= 0
		ix.unique = ix.unique && c != 0
	}
	ix.resolution = sync.OnceValue(ix.findResolution)
	return ix, nil
}

// datetimeNanos converts counts, the values of the datetime64 array nd,
// to nanoseconds since 1970, keeping NaT.
func datetimeNanos(nd *zarr.NDArray, counts []int64) ([]int64, error) {
	times, err := nd.Times()
	if err != nil {
		return nil, fmt.Errorf("%w: indexing %s values: %w", errUnsupported, NumPyType(nd.DataType), err)
	}
	ns := make([]int64, len(counts))
	for k, v := range counts {
		if v == nat {
			ns[k] = nat
			continue
		}
		n, ok := timeToNanos(times[k])
		if !ok {
			return nil, fmt.Errorf("%w: indexing %s value %s, beyond datetime64[ns]", errUnsupported, NumPyType(nd.DataType), times[k].Format(time.RFC3339))
		}
		ns[k] = n
	}
	return ns, nil
}

// timedeltaNanos converts counts, the values of a timedelta64 array of
// type dt, to nanoseconds, keeping NaT. Units below a nanosecond round
// down, as NumPy casts them to timedelta64[ns]. Years, months and the
// generic unit have no fixed length (NumPy and pandas give them different
// ones), and are refused, as are durations beyond timedelta64[ns].
func timedeltaNanos(dt zarr.DataType, counts []int64) ([]int64, error) {
	// A unit is num/den nanoseconds.
	var num, den uint64 = 1, 1
	switch dt.Unit {
	case "W":
		num = 7 * 86400e9
	case "D":
		num = 86400e9
	case "h":
		num = 3600e9
	case "m":
		num = 60e9
	case "s":
		num = 1e9
	case "ms":
		num = 1e6
	case "us":
		num = 1e3
	case "ns":
	case "ps":
		den = 1e3
	case "fs":
		den = 1e6
	case "as":
		den = 1e9
	default:
		return nil, fmt.Errorf("%w: indexing %s values: years, months and the generic unit have no fixed length", errUnsupported, NumPyType(dt))
	}
	// A count is step/den nanoseconds; a step beyond uint64 leaves only 0
	// in range.
	over, step := bits.Mul64(num, uint64(max(dt.ScaleFactor, 1)))
	ns := make([]int64, len(counts))
	for k, v := range counts {
		if v == nat {
			ns[k] = nat
			continue
		}
		n, ok := scaleCount(v, step, den)
		if !ok || over != 0 && v != 0 {
			return nil, fmt.Errorf("%w: indexing %s value %d, beyond timedelta64[ns]", errUnsupported, NumPyType(dt), v)
		}
		ns[k] = n
	}
	return ns, nil
}

// scaleCount returns count·step/den, rounded down, or false if that is
// not an int64 other than NaT's count.
func scaleCount(count int64, step, den uint64) (int64, bool) {
	a := uint64(count)
	if count < 0 {
		a = -a
	}
	hi, lo := bits.Mul64(a, step)
	if hi >= den {
		return 0, false // the quotient needs more than 64 bits
	}
	q, r := bits.Div64(hi, lo, den)
	const limit = 1 << 63
	if q >= limit {
		return 0, false
	}
	if count >= 0 {
		return int64(q), true
	}
	if r != 0 {
		q++ // rounding down a negative count
	}
	if q >= limit {
		return 0, false // -2⁶³ is NaT's count
	}
	return -int64(q), true
}

// mapLabels maps the labels to their positions, and finds out whether they
// are unique. It keeps no map if they are not. Two NaN are the same label,
// and so are two NaT, as in pandas.
func (ix *Index) mapLabels() {
	switch ix.kind {
	case 'U':
		ix.byString = positions(ix.s, func(s string) string { return s })
	case 'f':
		ix.byNumber = positions(ix.f, floatKey)
	case 'u':
		ix.byNumber = positions(ix.u, func(x uint64) uint64 { return x })
	default:
		ix.byNumber = positions(ix.i, func(x int64) uint64 { return uint64(x) })
	}
	ix.unique = ix.byString != nil || ix.byNumber != nil
}

// positions maps the keys of labels to their positions. It returns nil if two
// labels have the same key.
func positions[T any, K comparable](labels []T, key func(T) K) map[K]int {
	m := map[K]int{}
	for k, v := range labels {
		m[key(v)] = k
		if len(m) <= k {
			return nil
		}
	}
	return m
}

// floatKey returns the same key for equal floats, and for every NaN.
func floatKey(f float64) uint64 {
	switch {
	case f == 0: // or -0
		return 0
	case math.IsNaN(f):
		f = math.NaN()
	}
	return math.Float64bits(f)
}

// cmpAt compares labels a and b; NaN and NaT are not comparable.
func (ix *Index) cmpAt(a, b int) (int, bool) {
	switch ix.kind {
	case 'f':
		x, y := ix.f[a], ix.f[b]
		if math.IsNaN(x) || math.IsNaN(y) {
			return 0, false
		}
		return cmpFloat(x, y), true
	case 'u':
		return cmpOrdered(ix.u[a], ix.u[b]), true
	case 'U':
		return strings.Compare(ix.s[a], ix.s[b]), true
	}
	if (ix.kind == 'M' || ix.kind == 'm') && (ix.i[a] == nat || ix.i[b] == nat) {
		return 0, false
	}
	return cmpOrdered(ix.i[a], ix.i[b]), true
}

func cmpFloat(x, y float64) int {
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

func cmpOrdered[T int64 | uint64](x, y T) int {
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

// A label is a label converted to the index's type: num for numbers (and
// datetimes and timedeltas, as int64 counts), str for strings. Labels that
// cannot be in the index (wrong type) have bad set.
type label struct {
	num float64
	// exact marks an integer (or a time), held exactly by inum, or by
	// unum (with big set) above math.MaxInt64.
	exact bool
	inum  int64
	unum  uint64
	big   bool
	str   string
	nan   bool
	bad   bool
	// partial date strings: the period [lo, hi] and its resolution
	partial bool
	lo, hi  int64
	reso    int
}

// The resolutions of dates, coarsest last (as pandas orders them).
const (
	resoNano = iota
	resoMicro
	resoMilli
	resoSecond
	resoMinute
	resoHour
	resoDay
	resoMonth
	resoYear
)

// convert returns v as a label of the index.
func (ix *Index) convert(v any) label {
	switch ix.kind {
	case 'U':
		s, ok := v.(string)
		return label{str: s, bad: !ok}
	case 'M':
		switch x := v.(type) {
		case time.Time:
			ns, ok := timeToNanos(x)
			return label{inum: ns, exact: true, num: float64(ns), bad: !ok}
		case string:
			lo, hi, reso, ok := parseDateString(x)
			if !ok {
				return label{bad: true}
			}
			return label{inum: lo, exact: true, num: float64(lo), partial: true, lo: lo, hi: hi, reso: reso}
		case Date:
			ns, ok := nanosOfDate(x)
			return label{inum: ns, exact: true, num: float64(ns), bad: !ok || !isStandardCalendar(x.Calendar)}
		}
		return label{bad: true}
	case 'm':
		d, ok := v.(time.Duration)
		return label{inum: int64(d), exact: true, num: float64(d), bad: !ok}
	}
	l, ok := numberLabel(v)
	if !ok {
		return label{bad: true}
	}
	if ix.kind == 'f' {
		// xarray casts labels to a float coordinate's type.
		f := roundFloat(l.num, ix.size)
		if l.exact {
			f = intToFloat(l, ix.size)
		}
		return label{num: f, nan: math.IsNaN(f)}
	}
	return l
}

// intToFloat converts an integer label to a float of size bytes, rounding
// once.
func intToFloat(l label, size int) float64 {
	switch {
	case size == 4 && l.big:
		return float64(float32(l.unum))
	case size == 4:
		return float64(float32(l.inum))
	case l.big:
		return roundFloat(float64(l.unum), size)
	}
	return roundFloat(float64(l.inum), size)
}

// numberLabel converts a numeric label, keeping integers of the int64 and
// uint64 ranges exact (as pandas compares them).
func numberLabel(v any) (label, bool) {
	switch x := v.(type) {
	case int:
		return intLabel(int64(x)), true
	case int8:
		return intLabel(int64(x)), true
	case int16:
		return intLabel(int64(x)), true
	case int32:
		return intLabel(int64(x)), true
	case int64:
		return intLabel(x), true
	case uint:
		return uintLabel(uint64(x)), true
	case uint8:
		return intLabel(int64(x)), true
	case uint16:
		return intLabel(int64(x)), true
	case uint32:
		return intLabel(int64(x)), true
	case uint64:
		return uintLabel(x), true
	case float32:
		return floatLabel(float64(x)), true
	case float64:
		return floatLabel(x), true
	}
	return label{}, false
}

func intLabel(x int64) label {
	return label{num: float64(x), inum: x, exact: true}
}

func uintLabel(x uint64) label {
	if x <= math.MaxInt64 {
		return intLabel(int64(x))
	}
	return label{num: float64(x), unum: x, big: true, exact: true}
}

// floatLabel is a float label, exact if it is an integer of the int64 or
// uint64 range.
func floatLabel(f float64) label {
	switch {
	case f != math.Trunc(f): // a fraction, or NaN
		return label{num: f, nan: math.IsNaN(f)}
	case f >= -0x1p63 && f < 0x1p63:
		return intLabel(int64(f))
	case f >= 0x1p63 && f < 0x1p64:
		return uintLabel(uint64(f))
	}
	return label{num: f} // an infinity, or beyond every integer label
}

func timeToNanos(t time.Time) (int64, bool) {
	s := t.Unix()
	if s > math.MaxInt64/1_000_000_000-1 || s < math.MinInt64/1_000_000_000+1 {
		return 0, false
	}
	return t.UnixNano(), true
}

// cmpLabel compares label k with l (ok false for NaN and NaT).
func (ix *Index) cmpLabel(k int, l label) (int, bool) {
	switch ix.kind {
	case 'f':
		if math.IsNaN(ix.f[k]) || l.nan {
			return 0, false
		}
		return cmpFloat(ix.f[k], l.num), true
	case 'U':
		return strings.Compare(ix.s[k], l.str), true
	}
	if (ix.kind == 'M' || ix.kind == 'm') && ix.i[k] == nat {
		return 0, false
	}
	switch {
	case l.exact:
		return ix.intAt(k).cmp(l.integer()), true
	case l.nan:
		return 0, false
	}
	return cmpI128Float(ix.intAt(k), l.num), true
}

// intAt returns label k of an index of integers, datetimes or timedeltas.
func (ix *Index) intAt(k int) i128 {
	if ix.kind == 'u' {
		return u128(ix.u[k])
	}
	return i128Of(ix.i[k])
}

// integer returns an exact label.
func (l label) integer() i128 {
	if l.big {
		return u128(l.unum)
	}
	return i128Of(l.inum)
}

// An i128 is a 128-bit two's complement integer, hi·2⁶⁴ + lo: wide enough
// for every int64 and uint64 label and the distances between them.
type i128 struct {
	hi int64
	lo uint64
}

func i128Of(x int64) i128 { return i128{hi: x >> 63, lo: uint64(x)} }

func u128(x uint64) i128 { return i128{lo: x} }

func (a i128) sub(b i128) i128 {
	lo, borrow := bits.Sub64(a.lo, b.lo, 0)
	return i128{hi: a.hi - b.hi - int64(borrow), lo: lo}
}

func (a i128) abs() i128 {
	if a.hi < 0 {
		return i128{}.sub(a)
	}
	return a
}

func (a i128) cmp(b i128) int {
	if c := cmpOrdered(a.hi, b.hi); c != 0 {
		return c
	}
	return cmpOrdered(a.lo, b.lo)
}

// cmpI128Float compares an integer with a float that is not NaN, exactly.
func cmpI128Float(a i128, f float64) int {
	switch {
	case f >= 0x1p126:
		return -1
	case f < -0x1p126:
		return 1
	}
	t := math.Floor(f)
	if c := a.cmp(i128OfFloat(t)); c != 0 {
		return c
	}
	if f > t {
		return -1
	}
	return 0
}

// i128OfFloat converts an integral float of magnitude at most 2¹²⁶.
func i128OfFloat(t float64) i128 {
	if t < 0 {
		return i128{}.sub(i128OfFloat(-t))
	}
	hi := math.Floor(t / 0x1p64)
	return i128{hi: int64(hi), lo: uint64(t - hi*0x1p64)}
}

// equalAt reports whether label k equals l (NaN matching NaN, as pandas
// finds NaN in a float index).
func (ix *Index) equalAt(k int, l label) bool {
	if ix.kind == 'f' && l.nan {
		return math.IsNaN(ix.f[k])
	}
	c, ok := ix.cmpLabel(k, l)
	return ok && c == 0
}

// A dist is the distance between two labels: exact between integers (and
// times), a float otherwise.
type dist struct {
	exact bool
	i     i128
	f     float64
}

// less compares two distances from one label (or with orEqual, reports
// a <= b).
func (a dist) less(b dist, orEqual bool) bool {
	if a.exact {
		c := a.i.cmp(b.i)
		return c < 0 || orEqual && c == 0
	}
	if orEqual {
		return a.f <= b.f
	}
	return a.f < b.f
}

// within reports whether the distance is at most tol.
func (a dist) within(tol float64) bool {
	if a.exact {
		return !math.IsNaN(tol) && cmpI128Float(a.i, tol) <= 0
	}
	return a.f <= tol
}

// distance returns |label k - l|, as pandas computes it for nearest and
// tolerance (in nanoseconds for times), but without overflowing
// (pandas subtracts unsigned integers with wraparound, so that on an index
// [0, 10] the nearest label to 1 is 10).
func (ix *Index) distance(k int, l label) dist {
	switch ix.kind {
	case 'f':
		return dist{f: math.Abs(ix.f[k] - l.num)}
	case 'U':
		return dist{f: math.NaN()}
	}
	if l.exact {
		return dist{exact: true, i: ix.intAt(k).sub(l.integer()).abs()}
	}
	if ix.kind == 'u' {
		return dist{f: math.Abs(float64(ix.u[k]) - l.num)}
	}
	return dist{f: math.Abs(float64(ix.i[k]) - l.num)}
}

// cmpTotal compares label k with l in NumPy's sort order, where NaN (and
// NaT) come after every other value and equal each other.
func (ix *Index) cmpTotal(k int, l label) int {
	missing := false
	switch ix.kind {
	case 'f':
		missing = math.IsNaN(ix.f[k])
	case 'M', 'm':
		missing = ix.i[k] == nat
	}
	switch {
	case missing && l.nan:
		return 0
	case missing:
		return 1
	case l.nan:
		return -1
	}
	c, _ := ix.cmpLabel(k, l)
	return c
}

// searchsorted is NumPy's searchsorted of l in an increasing index.
func (ix *Index) searchsorted(l label, right bool) int {
	return sort.Search(ix.n, func(k int) bool {
		c := ix.cmpTotal(k, l)
		if right {
			return c > 0
		}
		return c >= 0
	})
}

// searchsortedMonotonic is pandas' _searchsorted_monotonic: searchsorted,
// on the reversed index for a decreasing one.
func (ix *Index) searchsortedMonotonic(l label, right bool) (int, bool) {
	switch {
	case ix.increasing:
		return ix.searchsorted(l, right), true
	case ix.decreasing:
		// len(self) - self[::-1].searchsorted(label, other side): the
		// labels at or below l (below it, with right) end the index, so
		// this is where they start.
		return sort.Search(ix.n, func(k int) bool {
			c := ix.cmpTotal(k, l)
			if right {
				return c < 0
			}
			return c <= 0
		}), true
	}
	return 0, false
}

// getLoc is Index.get_loc of a single label: a position, a slice of a run
// of equal labels (monotonic index), or a mask (otherwise).
func (ix *Index) getLoc(v any) (zarr.DimSelector, error) {
	l := ix.convert(v)
	if l.bad {
		return nil, fmt.Errorf("%w %q: %v", ErrNotFound, ix.Dim, v)
	}
	if l.partial && ix.kind == 'M' && l.reso > ix.resolution() {
		return ix.partialDateSlice(l)
	}
	return ix.getLocLabel(l, v)
}

// maxScans is how often find goes through all labels of an index that is
// neither increasing nor decreasing before it maps them. The map takes as
// long to make as 10 to 40 scans, and more memory than the labels.
const maxScans = 16

// find returns the positions of the labels equal to l.
func (ix *Index) find(l label) []int {
	var hits []int
	if ix.increasing || ix.decreasing {
		first, _ := ix.searchsortedMonotonic(l, false)
		end, _ := ix.searchsortedMonotonic(l, true)
		for k := first; k < end; k++ {
			hits = append(hits, k)
		}
		return hits
	}
	if ix.scans.Add(1) > maxScans {
		ix.mapOnce.Do(ix.mapLabels)
		if ix.unique {
			return ix.lookUp(l)
		}
	}
	for k := range ix.n {
		if ix.equalAt(k, l) {
			hits = append(hits, k)
		}
	}
	return hits
}

// lookUp is find for an index whose labels are mapped.
func (ix *Index) lookUp(l label) []int {
	var k int
	var ok bool
	switch {
	case ix.kind == 'U':
		k, ok = ix.byString[l.str]
	case ix.kind == 'f':
		k, ok = ix.byNumber[floatKey(l.num)]
	case l.big:
		k, ok = ix.byNumber[l.unum]
	default:
		k, ok = ix.byNumber[uint64(l.inum)]
	}
	// A label that no label of the index can equal, such as a fraction, may
	// have the key of another one.
	if !ok || !ix.equalAt(k, l) {
		return nil
	}
	return []int{k}
}

// getLocLabel is get_loc of a converted label.
func (ix *Index) getLocLabel(l label, v any) (zarr.DimSelector, error) {
	hits := ix.find(l)
	// pandas returns a position for a single match (even in an index with
	// duplicates), a slice for a run in an increasing index, and a mask
	// otherwise.
	switch {
	case len(hits) == 0:
		return nil, fmt.Errorf("%w %q: %v (try setting the method, e.g. \"nearest\")", ErrNotFound, ix.Dim, v)
	case len(hits) == 1:
		return zarr.Index(int64(hits[0])), nil
	case ix.increasing:
		return zarr.Slice(int64(hits[0]), int64(hits[len(hits)-1]+1)), nil
	}
	mask := make([]bool, ix.n)
	for _, k := range hits {
		mask[k] = true
	}
	return zarr.Mask(mask...), nil
}

// findResolution is pandas' DatetimeIndex resolution: the finest one its
// values need.
func (ix *Index) findResolution() int {
	r := resoDay
	for _, v := range ix.i {
		if v == nat {
			continue
		}
		ns := floorMod(v, 86400e9)
		switch {
		case ns%1000 != 0:
			return resoNano
		case ns%1e6 != 0:
			r = min(r, resoMicro)
		case ns%1e9 != 0:
			r = min(r, resoMilli)
		case ns%60e9 != 0:
			r = min(r, resoSecond)
		case ns%3600e9 != 0:
			r = min(r, resoMinute)
		case ns != 0:
			r = min(r, resoHour)
		}
	}
	return r
}

// partialDateSlice is pandas' _partial_date_slice: the labels within the
// period a partial date string names.
func (ix *Index) partialDateSlice(l label) (zarr.DimSelector, error) {
	if ix.increasing {
		if ix.n > 0 && ((l.lo < ix.i[0] && l.hi < ix.i[0]) || (l.lo > ix.i[ix.n-1] && l.hi > ix.i[ix.n-1])) {
			return nil, fmt.Errorf("%w %q: no dates in the period", ErrNotFound, ix.Dim)
		}
		left := ix.searchsorted(label{inum: l.lo, exact: true}, false)
		right := ix.searchsorted(label{inum: l.hi, exact: true}, true)
		return zarr.Slice(int64(left), int64(right)), nil
	}
	var pos []int64
	for k, v := range ix.i {
		if v != nat && v >= l.lo && v <= l.hi {
			pos = append(pos, int64(k))
		}
	}
	return zarr.Indices(pos...), nil
}

// getIndexer is Index.get_indexer: the position of each label, -1 where
// there is none.
func (ix *Index) getIndexer(labels []any, method string, tolerance any) ([]int, error) {
	if !ix.increasing && !ix.decreasing {
		ix.mapOnce.Do(ix.mapLabels)
		ix.scans.Store(maxScans) // find has a map now
	}
	if !ix.unique {
		return nil, fmt.Errorf("geozarr: index %q: reindexing only valid with uniquely valued Index objects", ix.Dim)
	}
	switch method {
	case "", "nearest", "pad", "ffill", "backfill", "bfill":
	default:
		return nil, fmt.Errorf("geozarr: invalid fill method %q", method)
	}
	out := make([]int, len(labels))
	if ix.n == 0 {
		// No label has a candidate, whatever the method (as in pandas).
		for j := range out {
			out[j] = -1
		}
		return out, nil
	}
	if method != "" && !ix.increasing && !ix.decreasing {
		return nil, fmt.Errorf("geozarr: index %q must be monotonic increasing or decreasing", ix.Dim)
	}
	if method == "nearest" && ix.kind == 'U' {
		return nil, fmt.Errorf("geozarr: index %q: nearest needs numbers or times, not strings", ix.Dim)
	}
	tol, hasTol, err := ix.tolerance(tolerance)
	if err != nil {
		return nil, err
	}
	for j, v := range labels {
		l := ix.convert(v)
		out[j] = -1
		if l.bad {
			continue
		}
		switch method {
		case "":
			if hits := ix.find(l); len(hits) > 0 {
				out[j] = hits[0]
			}
		case "pad", "ffill":
			out[j] = ix.fill(l, false)
		case "backfill", "bfill":
			out[j] = ix.fill(l, true)
		case "nearest":
			left, right := ix.fill(l, false), ix.fill(l, true)
			// pandas measures a missing (-1) side from the last label.
			at := func(k int) int {
				if k < 0 {
					return ix.n - 1
				}
				return k
			}
			dl, dr := ix.distance(at(left), l), ix.distance(at(right), l)
			if dl.less(dr, !ix.increasing) || right == -1 {
				out[j] = left
			} else {
				out[j] = right
			}
		}
		if hasTol && method != "" && out[j] >= 0 && !ix.distance(out[j], l).within(tol) {
			out[j] = -1
		}
	}
	return out, nil
}

// fill is pandas' fill indexer of one label: exact matches first, then
// for "pad" the position before searchsorted(left) and for "backfill"
// searchsorted(right), on the reversed index for a decreasing one. -1 if
// none. getIndexer fills only on a unique monotonic index, where an exact
// match can only be at searchsorted(left), and without one
// searchsorted(right) is the same position.
func (ix *Index) fill(l label, back bool) int {
	pos, _ := ix.searchsortedMonotonic(l, false)
	switch {
	case pos < ix.n && ix.equalAt(pos, l):
		return pos
	case !back:
		return pos - 1
	case pos == ix.n:
		return -1
	}
	return pos
}

// tolerance converts a tolerance to the index's units (nanoseconds for
// times).
func (ix *Index) tolerance(t any) (float64, bool, error) {
	if t == nil {
		return 0, false, nil
	}
	if d, ok := t.(time.Duration); ok {
		if ix.kind != 'M' && ix.kind != 'm' {
			return 0, false, fmt.Errorf("geozarr: a duration tolerance for index %q of numbers", ix.Dim)
		}
		return float64(d), true, nil
	}
	l, ok := numberLabel(t)
	if !ok {
		return 0, false, fmt.Errorf("geozarr: invalid tolerance %v", t)
	}
	return l.num, true, nil
}

// sliceBound is pandas' get_slice_bound: the position of the left or
// right (one past) end of a label.
func (ix *Index) sliceBound(v any, right bool) (int, error) {
	l := ix.convert(v)
	if l.bad {
		return 0, fmt.Errorf("%w %q: %v", ErrNotFound, ix.Dim, v)
	}
	if l.partial && ix.kind == 'M' {
		// A date string bounds its whole period.
		b := l.lo
		if right {
			b = l.hi
		}
		l = label{inum: b, exact: true, num: float64(b)}
	}
	sel, err := ix.getLocLabel(l, v)
	if err != nil {
		pos, ok := ix.searchsortedMonotonic(l, right)
		if !ok {
			return 0, fmt.Errorf("%w %q: cannot get a slice bound for a non-monotonic index with a missing label %v", ErrNotFound, ix.Dim, v)
		}
		return pos, nil
	}
	switch x := sel.(type) {
	case zarr.IndexSelector:
		if right {
			return int(x) + 1, nil
		}
		return int(x), nil
	case zarr.SliceSelector:
		if right {
			return int(x.Stop), nil
		}
		return int(x.Start), nil
	case zarr.MaskSelector:
		// A mask is fine if its true values are contiguous.
		first, last := -1, -1
		for k, m := range x {
			if m {
				if first < 0 {
					first = k
				}
				last = k
			}
		}
		for k := first; k <= last; k++ {
			if !x[k] {
				return 0, fmt.Errorf("geozarr: cannot get a slice bound for non-unique label %v of index %q", v, ix.Dim)
			}
		}
		if right {
			return last + 1, nil
		}
		return first, nil
	}
	return 0, fmt.Errorf("geozarr: unexpected selector %T", sel)
}

// sliceIndexer is Index.slice_indexer (pandas' slice_locs): positions
// from the start label to the stop label, both included.
func (ix *Index) sliceIndexer(s LabelSlice) (zarr.DimSelector, error) {
	step := int64(s.Step)
	if step == 0 {
		step = 1
	}
	strOrNil := func(v any) bool {
		_, isStr := v.(string)
		return v == nil || isStr
	}
	if ix.kind == 'M' && !ix.increasing && strOrNil(s.Start) && strOrNil(s.Stop) {
		return ix.unsortedDateSlice(s, step)
	}
	start, stop := s.Start, s.Stop
	if step < 0 {
		start, stop = stop, start
	}
	lo, hi := 0, ix.n
	var err error
	if start != nil {
		if lo, err = ix.sliceBound(start, false); err != nil {
			return nil, err
		}
	}
	if stop != nil {
		if hi, err = ix.sliceBound(stop, true); err != nil {
			return nil, err
		}
	}
	if step < 0 {
		hi, lo = lo-1, hi-1
		if hi == -1 {
			hi -= ix.n
		}
		if lo == -1 {
			lo -= ix.n
		}
	}
	return zarr.SliceStep(int64(lo), int64(hi), step), nil
}

// unsortedDateSlice is pandas' slice of a datetime index that is not
// increasing by date strings: the dates in the range, which xarray only
// accepts when they are all of them.
func (ix *Index) unsortedDateSlice(s LabelSlice, step int64) (zarr.DimSelector, error) {
	mask := make([]bool, ix.n)
	for k := range mask {
		mask[k] = true
	}
	inIndex := true
	for _, b := range []struct {
		v     any
		right bool
	}{{s.Start, false}, {s.Stop, true}} {
		if b.v == nil {
			continue
		}
		l := ix.convert(b.v)
		if l.bad {
			return nil, fmt.Errorf("%w %q: %v", ErrNotFound, ix.Dim, b.v)
		}
		t := l.lo
		if b.right {
			t = l.hi
		}
		found := false
		for k, v := range ix.i {
			if v == t {
				found = true
			}
			if v == nat || (b.right && v > t) || (!b.right && v < t) {
				mask[k] = false
			}
		}
		inIndex = inIndex && found
	}
	if !inIndex {
		return nil, fmt.Errorf("%w %q: value based partial slicing on non-monotonic DatetimeIndexes with non-existing keys is not allowed", ErrNotFound, ix.Dim)
	}
	n := 0
	for _, m := range mask {
		if m {
			n++
		}
	}
	if step != 1 || n != ix.n {
		return nil, fmt.Errorf("geozarr: cannot represent labeled-based slice indexer for coordinate %q with a slice over integer positions; the index is unsorted or non-unique", ix.Dim)
	}
	return zarr.All(), nil
}

// sel resolves the label selection of one dimension to positions.
func (ix *Index) sel(v any, opts SelOptions) (zarr.DimSelector, error) {
	if s, ok := v.(LabelSlice); ok {
		if opts.Method != "" || opts.Tolerance != nil {
			return nil, fmt.Errorf("geozarr: cannot use a method or tolerance with a slice of labels")
		}
		return ix.sliceIndexer(s)
	}
	if mask, ok := v.([]bool); ok {
		if len(mask) != ix.n {
			return nil, fmt.Errorf("geozarr: a mask of %d values for index %q of %d", len(mask), ix.Dim, ix.n)
		}
		return zarr.Mask(mask...), nil
	}
	if list, ok := labelList(v); ok {
		pos, err := ix.getIndexer(list, opts.Method, opts.Tolerance)
		if err != nil {
			return nil, err
		}
		out := make([]int64, len(pos))
		for k, p := range pos {
			if p < 0 {
				return nil, fmt.Errorf("%w %q", ErrNotFound, ix.Dim)
			}
			out[k] = int64(p)
		}
		return zarr.Indices(out...), nil
	}
	if opts.Method != "" {
		pos, err := ix.getIndexer([]any{v}, opts.Method, opts.Tolerance)
		if err != nil {
			return nil, err
		}
		if pos[0] < 0 {
			return nil, fmt.Errorf("%w %q: %v", ErrNotFound, ix.Dim, v)
		}
		return zarr.Index(int64(pos[0])), nil
	}
	return ix.getLoc(v)
}

// labelList returns v's elements if it is a list of labels.
func labelList(v any) ([]any, bool) {
	switch x := v.(type) {
	case []any:
		return x, true
	case []float64:
		return toAnyList(x), true
	case []float32:
		return toAnyList(x), true
	case []int:
		return toAnyList(x), true
	case []int8:
		return toAnyList(x), true
	case []int16:
		return toAnyList(x), true
	case []int32:
		return toAnyList(x), true
	case []int64:
		return toAnyList(x), true
	case []uint:
		return toAnyList(x), true
	case []uint8:
		return toAnyList(x), true
	case []uint16:
		return toAnyList(x), true
	case []uint32:
		return toAnyList(x), true
	case []uint64:
		return toAnyList(x), true
	case []string:
		return toAnyList(x), true
	case []time.Time:
		return toAnyList(x), true
	case []time.Duration:
		return toAnyList(x), true
	}
	return nil, false
}

func toAnyList[T any](v []T) []any {
	out := make([]any, len(v))
	for i, x := range v {
		out[i] = x
	}
	return out
}

// Sel resolves labels of dimension coordinates to positions, as xarray's
// Dataset.sel does: each label is a single label (the dimension is
// dropped, unless the label matches a run of equal labels or is a partial
// date string), a list of labels, a LabelSlice, or a []bool mask. The
// result maps the dimensions to zarr-go selectors, for Variable.Read via
// Selectors. It reads the coordinates that it needs at the same time, and may
// be called from several goroutines.
func (ds *Dataset) Sel(ctx context.Context, labels map[string]any, opts *SelOptions) (map[string]zarr.DimSelector, error) {
	if opts == nil {
		opts = &SelOptions{}
	}
	dims := slices.Sorted(maps.Keys(labels))
	for _, dim := range dims {
		if _, ok := ds.Dims[dim]; !ok {
			return nil, fmt.Errorf("geozarr: %q is not a dimension", dim)
		}
	}
	indexes, errs := make([]*Index, len(dims)), make([]error, len(dims))
	var wg sync.WaitGroup
	for i, dim := range dims {
		if ix, ok := ds.indexes.ready(dim); ok {
			indexes[i] = ix
			continue
		}
		wg.Go(func() { indexes[i], errs[i] = ds.Index(ctx, dim) })
	}
	wg.Wait()
	out := map[string]zarr.DimSelector{}
	for i, dim := range dims {
		if errs[i] != nil {
			return nil, errs[i]
		}
		sel, err := indexes[i].sel(labels[dim], *opts)
		if err != nil {
			return nil, err
		}
		out[dim] = sel
	}
	return out, nil
}

// Selectors orders a selection by a variable's dimensions, selecting all
// of the dimensions it does not name.
func (v *Variable) Selectors(sel map[string]zarr.DimSelector) []zarr.DimSelector {
	out := make([]zarr.DimSelector, len(v.Dims))
	for i, d := range v.Dims {
		if s, ok := sel[d]; ok {
			out[i] = s
		} else {
			out[i] = zarr.All()
		}
	}
	return out
}

// parseDateString parses a date string as pandas does for partial date
// indexing ("2000", "2000-01", "2000-01-01T06:00", ...), returning the
// period it names in nanoseconds since 1970 (both included) and its
// resolution.
var partialDate = regexp.MustCompile(`^(\d{4})(?:-(\d{1,2})(?:-(\d{1,2})(?:[T ](\d{1,2})(?::(\d{2})(?::(\d{2})(?:\.(\d{1,9}))?)?)?)?)?)?$`)

func parseDateString(s string) (lo, hi int64, reso int, ok bool) {
	m := partialDate.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, 0, 0, false
	}
	n := func(i, def int) int {
		if m[i] == "" {
			return def
		}
		v, _ := strconv.Atoi(m[i])
		return v
	}
	year, month, day, hour, minute, sec := n(1, 0), n(2, 1), n(3, 1), n(4, 0), n(5, 0), n(6, 0)
	if month < 1 || month > 12 || day < 1 || day > monthDays[b2i(gregorianLeap(int64(year)))][month-1] || hour > 23 || minute > 59 || sec > 59 {
		return 0, 0, 0, false
	}
	start := time.Date(year, time.Month(month), day, hour, minute, sec, 0, time.UTC)
	var end time.Time
	switch {
	case m[7] != "":
		frac := m[7] + strings.Repeat("0", 9-len(m[7]))
		ns, _ := strconv.Atoi(frac)
		start = start.Add(time.Duration(ns))
		switch {
		case len(m[7]) <= 3:
			reso, end = resoMilli, start.Add(time.Millisecond)
		case len(m[7]) <= 6:
			reso, end = resoMicro, start.Add(time.Microsecond)
		default:
			reso, end = resoNano, start.Add(time.Nanosecond)
		}
	case m[6] != "":
		reso, end = resoSecond, start.Add(time.Second)
	case m[5] != "":
		reso, end = resoMinute, start.Add(time.Minute)
	case m[4] != "":
		reso, end = resoHour, start.Add(time.Hour)
	case m[3] != "":
		reso, end = resoDay, start.AddDate(0, 0, 1)
	case m[2] != "":
		reso, end = resoMonth, start.AddDate(0, 1, 0)
	default:
		reso, end = resoYear, start.AddDate(1, 0, 0)
	}
	lo, ok1 := timeToNanos(start)
	hi, ok2 := timeToNanos(end)
	if !ok1 || !ok2 {
		return 0, 0, 0, false
	}
	return lo, hi - 1, reso, true
}
