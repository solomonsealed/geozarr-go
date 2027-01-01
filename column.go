package geozarr

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"slices"

	zarr "github.com/solomonsealed/zarr-go"
)

// A column holds values of one NumPy dtype, flattened, for the
// arithmetic of CF decoding. Floats are kept as float64 holding values
// exactly representable in their dtype, and every operation rounds to
// that dtype as NumPy does. (Explicit conversions also stop Go from fusing
// a multiply and an add, which NumPy never does.)
type column struct {
	dt dtype
	i  []int64 // 'i', 'M', 'm'
	u  []uint64
	f  []float64
	c  []complex128
	b  []bool
}

func (c *column) len() int {
	switch c.dt.kind {
	case 'i', 'M', 'm':
		return len(c.i)
	case 'u':
		return len(c.u)
	case 'f', 'O':
		return len(c.f)
	case 'c':
		return len(c.c)
	}
	return len(c.b)
}

// columnOf returns the values of nd, whose NumPy dtype is dt.
func columnOf(nd *zarr.NDArray, dt dtype) (column, error) {
	var c column
	err := c.load(nd, dt)
	return c, err
}

// load sets c to the values of nd, whose NumPy dtype is dt. It uses the
// slices of c again.
func (c *column) load(nd *zarr.NDArray, dt dtype) error {
	c.dt = dt
	n, t, b := nd.Len(), dtypeOf(nd.DataType), nd.Data
	if len(b) != n*nd.DataType.Size {
		_, err := nd.Values() // says what is wrong
		return err
	}
	switch t.kind {
	case 'i', 'M', 'm':
		c.i = resize(c.i, n)
		loadInts(c.i, b, t.size)
	case 'u':
		c.u = resize(c.u, n)
		loadInts(c.u, b, t.size)
	case 'f':
		switch t.size {
		case 8:
			c.f = resize(c.f, n)
			for k := range c.f {
				c.f[k] = float64At(b[8*k:])
			}
		case 4:
			c.f = resize(c.f, n)
			for k := range c.f {
				c.f[k] = float32At(b[4*k:])
			}
		default: // float16
			var err error
			if c.f, err = nd.Float64s(); err != nil {
				return err
			}
		}
	case 'c':
		c.c = resize(c.c, n)
		if t.size == 16 {
			for k := range c.c {
				c.c[k] = complex(float64At(b[16*k:]), float64At(b[16*k+8:]))
			}
		} else {
			for k := range c.c {
				c.c[k] = complex(float32At(b[8*k:]), float32At(b[8*k+4:]))
			}
		}
	case 'b':
		c.b = resize(c.b, n)
		for k := range c.b {
			c.b[k] = b[k] != 0
		}
	default:
		return fmt.Errorf("geozarr: cannot decode values of type %s", dt)
	}
	if c.len() != n {
		return fmt.Errorf("geozarr: cannot decode %s values as %s", t, dt)
	}
	return nil
}

func float64At(b []byte) float64 { return math.Float64frombits(binary.LittleEndian.Uint64(b)) }

func float32At(b []byte) float64 {
	return float64(math.Float32frombits(binary.LittleEndian.Uint32(b)))
}

// loadInts reads little-endian integers of size bytes, signed ones into
// int64 and unsigned ones into uint64.
func loadInts[T int64 | uint64](dst []T, b []byte, size int) {
	switch size {
	case 1:
		for k := range dst {
			dst[k] = T(b[k]) << 56 >> 56
		}
	case 2:
		for k := range dst {
			dst[k] = T(binary.LittleEndian.Uint16(b[2*k:])) << 48 >> 48
		}
	case 4:
		for k := range dst {
			dst[k] = T(binary.LittleEndian.Uint32(b[4*k:])) << 32 >> 32
		}
	default:
		for k := range dst {
			dst[k] = T(binary.LittleEndian.Uint64(b[8*k:]))
		}
	}
}

// resize returns a slice of n elements to fill, s if it is long enough.
func resize[T any](s []T, n int) []T { return slices.Grow(s[:0], n)[:n] }

// roundFloat rounds x to the precision of a float of size bytes.
func roundFloat(x float64, size int) float64 {
	switch size {
	case 4:
		return float64(float32(x))
	case 2:
		return roundHalf(x)
	}
	return x
}

// roundHalf rounds x to the nearest float16 value (ties to even), as
// NumPy's double-to-half conversion does.
func roundHalf(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) || x == 0 {
		return x
	}
	_, exp := math.Frexp(x) // |x| = frac * 2^exp, frac in [0.5, 1)
	e := max(exp-1, -14)    // binade, subnormals below 2^-14
	q := math.Ldexp(1, e-10)
	r := math.RoundToEven(x/q) * q
	if math.Abs(r) > 65504 {
		return math.Copysign(math.Inf(1), x)
	}
	return r
}

// toFloatValue returns element k converted to a float of the given size,
// rounding once from the exact value as NumPy's casts do.
func (c *column) toFloatValue(k, size int) float64 {
	switch c.dt.kind {
	case 'i', 'M', 'm':
		if size == 4 {
			return float64(float32(c.i[k]))
		}
		return roundFloat(float64(c.i[k]), size)
	case 'u':
		if size == 4 {
			return float64(float32(c.u[k]))
		}
		return roundFloat(float64(c.u[k]), size)
	case 'f':
		return roundFloat(c.f[k], size)
	case 'c':
		return roundFloat(real(c.c[k]), size)
	case 'b':
		if c.b[k] {
			return 1
		}
		return 0
	}
	return math.NaN()
}

// astype returns the values cast to t, as ndarray.astype(t) does.
func (c column) astype(t dtype) (column, error) {
	if c.dt == t {
		return c.copy(), nil
	}
	var out column
	err := c.castTo(&out, t)
	return out, err
}

// castTo sets out, which may be c, to the values cast to t. It uses the
// slices of out again.
func (c *column) castTo(out *column, t dtype) error {
	if out == c && c.dt == t {
		return nil
	}
	n := c.len()
	switch t.kind {
	case 'f':
		out.f = resize(out.f, n)
		switch c.dt.kind {
		case 'i':
			toFloats(out.f, c.i, t.size)
		case 'u':
			toFloats(out.f, c.u, t.size)
		case 'f':
			toFloats(out.f, c.f, t.size)
		default:
			for k := range n {
				out.f[k] = c.toFloatValue(k, t.size)
			}
		}
	case 'i':
		out.i = resize(out.i, n)
		for k := range n {
			switch c.dt.kind {
			case 'i':
				out.i[k] = wrapInt(c.i[k], t.size)
			case 'u':
				out.i[k] = wrapInt(int64(c.u[k]), t.size)
			case 'b':
				out.i[k] = int64(b2i(c.b[k]))
			case 'f':
				out.i[k] = wrapInt(castInt64(c.f[k]), t.size)
			default:
				return fmt.Errorf("geozarr: cannot cast %s to %s", c.dt, t)
			}
		}
	case 'u':
		out.u = resize(out.u, n)
		for k := range n {
			switch c.dt.kind {
			case 'i':
				out.u[k] = uint64(wrapInt(c.i[k], t.size)) & sizeMask(t.size)
			case 'u':
				out.u[k] = c.u[k] & sizeMask(t.size)
			case 'b':
				out.u[k] = uint64(b2i(c.b[k]))
			default:
				return fmt.Errorf("geozarr: cannot cast %s to %s", c.dt, t)
			}
		}
	case 'O':
		// Python bools, as 0 and 1 (NaN once masked).
		if c.dt.kind != 'b' {
			return fmt.Errorf("geozarr: cannot cast %s to %s", c.dt, t)
		}
		out.f = resize(out.f, n)
		for k, v := range c.b {
			out.f[k] = float64(b2i(v))
		}
	case 'b':
		out.b = resize(out.b, n)
		for k := range n {
			switch c.dt.kind {
			case 'O':
				out.b[k] = c.f[k] != 0 // NaN is true
			case 'i':
				out.b[k] = c.i[k] != 0
			case 'u':
				out.b[k] = c.u[k] != 0
			case 'f':
				out.b[k] = c.f[k] != 0 // NaN is true
			case 'c':
				out.b[k] = c.c[k] != 0
			default:
				out.b[k] = false
			}
		}
	case 'c':
		out.c = resize(out.c, n)
		for k := range n {
			if c.dt.kind == 'c' {
				out.c[k] = complex(roundFloat(real(c.c[k]), t.size/2), roundFloat(imag(c.c[k]), t.size/2))
			} else {
				out.c[k] = complex(c.toFloatValue(k, t.size/2), 0)
			}
		}
	default:
		return fmt.Errorf("geozarr: cannot cast %s to %s", c.dt, t)
	}
	out.dt = t
	return nil
}

// toFloats converts numbers to floats of size bytes, rounding each once.
func toFloats[T int64 | uint64 | float64](dst []float64, src []T, size int) {
	dst = dst[:len(src)]
	switch size {
	case 8:
		for k, v := range src {
			dst[k] = float64(v)
		}
	case 4:
		for k, v := range src {
			dst[k] = float64(float32(v))
		}
	default:
		for k, v := range src {
			dst[k] = roundFloat(float64(v), size)
		}
	}
}

func sizeMask(size int) uint64 {
	if size >= 8 {
		return math.MaxUint64
	}
	return 1<<(8*size) - 1
}

// wrapInt truncates v to a signed integer of size bytes (C casts).
func wrapInt(v int64, size int) int64 {
	switch size {
	case 1:
		return int64(int8(v))
	case 2:
		return int64(int16(v))
	case 4:
		return int64(int32(v))
	}
	return v
}

// pick returns the elements at the given positions.
func (c column) pick(idx ...int) column {
	out := column{dt: c.dt}
	for _, k := range idx {
		switch c.dt.kind {
		case 'i', 'M', 'm':
			out.i = append(out.i, c.i[k])
		case 'u':
			out.u = append(out.u, c.u[k])
		case 'f':
			out.f = append(out.f, c.f[k])
		case 'c':
			out.c = append(out.c, c.c[k])
		case 'b':
			out.b = append(out.b, c.b[k])
		}
	}
	return out
}

func (c column) copy() column {
	return column{dt: c.dt, i: clone(c.i), u: clone(c.u), f: clone(c.f), c: clone(c.c), b: clone(c.b)}
}

func clone[T any](s []T) []T {
	if s == nil {
		return nil
	}
	return append([]T(nil), s...)
}

// comparisonType returns the dtype NumPy compares c's values with s in:
// NEP 50 for weak (Python) scalars, np.result_type otherwise.
func comparisonType(t dtype, s scalar) (dtype, bool) {
	if s.weak {
		switch {
		case s.i != nil || s.dt.kind == 'b':
			switch t.kind {
			case 'b':
				if s.dt.kind == 'b' {
					return dtBool, true
				}
				return dtInt64, true
			case 'i', 'u', 'f', 'c':
				return t, true
			}
		case s.dt.kind == 'f':
			switch t.kind {
			case 'f', 'c':
				return t, true
			case 'b', 'i', 'u':
				return dtFloat64, true
			}
		}
		return dtype{}, false
	}
	return promote(t, s.dt)
}

// A fillMask finds fill values among the values of a column. It holds them
// in the types NumPy compares them in.
type fillMask struct {
	ints      valueSet[int64]
	floats    valueSet[float64]
	complexes valueSet[complex128]
}

// newFillMask returns the mask of the values of type t that are in fills.
func newFillMask(t dtype, fills []scalar) (*fillMask, error) {
	m := &fillMask{}
	for _, s := range fills {
		if t.kind == 'O' {
			// Python's == between bools, held as 0 and 1, and the fill value.
			if r, ok := scalarRat(s); ok {
				f, _ := r.Float64()
				m.floats.add(f)
			}
			continue
		}
		ct, ok := comparisonType(t, s)
		if !ok {
			return nil, fmt.Errorf("geozarr: cannot compare %s values with fill value %v", t, s)
		}
		if ct.kind == 'i' {
			if n := s.bigInt(); n.IsInt64() { // no int64 equals the others
				m.ints.add(n.Int64())
			}
			continue
		}
		v, err := scalarIn(s, ct)
		if err != nil {
			return nil, err
		}
		switch {
		case ct.kind == 'f':
			m.floats.add(v.f[0])
		case t.kind == 'c':
			m.complexes.add(v.c[0])
		case imag(v.c[0]) == 0: // no real value equals the others
			m.floats.add(real(v.c[0]))
		}
	}
	return m, nil
}

// apply replaces the fill values in c by NaN or, if it holds integers, NaT.
func (m *fillMask) apply(c *column) {
	switch c.dt.kind {
	case 'f', 'O':
		m.floats.replace(c.f, math.NaN())
	case 'c':
		m.complexes.replace(c.c, complex(math.NaN(), math.NaN()))
	case 'i':
		if len(m.floats.list) > 0 {
			for k, v := range c.i {
				if m.floats.has[float64(v)] {
					c.i[k] = nat
				}
			}
		}
		m.ints.replace(c.i, nat)
	}
}

// A valueSet holds fill values both as a list and as a map: comparing with
// each of a few takes less time than a map, but not with many.
type valueSet[T comparable] struct {
	list []T
	has  map[T]bool
}

func (s *valueSet[T]) add(v T) {
	if s.has == nil {
		s.has = map[T]bool{}
	}
	s.list, s.has[v] = append(s.list, v), true
}

// replace sets the values that are in s to missing.
func (s *valueSet[T]) replace(values []T, missing T) {
	if len(s.list) > 16 {
		for k, v := range values {
			if s.has[v] {
				values[k] = missing
			}
		}
		return
	}
	for _, f := range s.list {
		for k, v := range values {
			if v == f {
				values[k] = missing
			}
		}
	}
}

// bigToFloat rounds an integer to a float of size bytes, once.
func bigToFloat(v *big.Int, size int) float64 {
	f := new(big.Float).SetInt(v)
	if size == 4 {
		f32, _ := f.Float32()
		return float64(f32)
	}
	f64, _ := f.Float64()
	return roundFloat(f64, size)
}

// ndarray returns the column as a zarr-go array of the given shape.
func (c *column) ndarray(shape []uint64) (*zarr.NDArray, error) {
	zt, err := c.dt.zarrType()
	if err != nil {
		return nil, err
	}
	data := make([]byte, c.len()*c.dt.size)
	c.store(data)
	return &zarr.NDArray{Shape: shape, DataType: zt, Data: data}, nil
}

// store writes the values, of a type with a Zarr data type, to data.
func (c *column) store(data []byte) {
	switch c.dt.kind {
	case 'b':
		for k, v := range c.b {
			data[k] = byte(b2i(v))
		}
	case 'i', 'M', 'm':
		for k, v := range c.i {
			putUint(data[k*c.dt.size:], uint64(v), c.dt.size)
		}
	case 'u':
		for k, v := range c.u {
			putUint(data[k*c.dt.size:], v, c.dt.size)
		}
	case 'f':
		switch c.dt.size {
		case 2:
			for k, v := range c.f {
				binary.LittleEndian.PutUint16(data[2*k:], halfBits(v))
			}
		case 4:
			for k, v := range c.f {
				binary.LittleEndian.PutUint32(data[4*k:], math.Float32bits(float32(v)))
			}
		default:
			for k, v := range c.f {
				binary.LittleEndian.PutUint64(data[8*k:], math.Float64bits(v))
			}
		}
	case 'c':
		half := c.dt.size / 2
		for k, v := range c.c {
			if half == 4 {
				binary.LittleEndian.PutUint32(data[8*k:], math.Float32bits(float32(real(v))))
				binary.LittleEndian.PutUint32(data[8*k+4:], math.Float32bits(float32(imag(v))))
			} else {
				binary.LittleEndian.PutUint64(data[16*k:], math.Float64bits(real(v)))
				binary.LittleEndian.PutUint64(data[16*k+8:], math.Float64bits(imag(v)))
			}
		}
	}
}

func putUint(b []byte, v uint64, size int) {
	switch size {
	case 1:
		b[0] = byte(v)
	case 2:
		binary.LittleEndian.PutUint16(b, uint16(v))
	case 4:
		binary.LittleEndian.PutUint32(b, uint32(v))
	default:
		binary.LittleEndian.PutUint64(b, v)
	}
}

// halfBits returns the float16 encoding of x, which is a float16 value.
func halfBits(x float64) uint16 {
	sign := uint16(0)
	if math.Signbit(x) {
		sign = 0x8000
		x = -x
	}
	switch {
	case math.IsNaN(x):
		return 0x7e00
	case math.IsInf(x, 0):
		return sign | 0x7c00
	case x == 0:
		return sign
	}
	frac, exp := math.Frexp(x) // x = frac * 2^exp
	e := exp - 1
	if e < -14 { // subnormal: x = m * 2^-24
		return sign | uint16(x*(1<<24))
	}
	m := uint16((frac*2 - 1) * 1024)
	return sign | uint16(e+15)<<10 | m
}
