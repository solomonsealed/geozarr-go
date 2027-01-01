package geozarr

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"math/cmplx"
	"regexp"
	"slices"
	"strconv"
	"strings"

	zarr "github.com/solomonsealed/zarr-go"
)

// A VariableSpec describes a variable to write: its values, decoded (as
// xarray holds them in memory), its attributes, and the encoding xarray's
// to_zarr writes it with.
type VariableSpec struct {
	Name string
	// Dims names the dimensions, in the order of the values' axes.
	Dims []string
	// Data holds the values: Values (an array of any type NumPy has;
	// datetime64 and timedelta64 in seconds, milliseconds, microseconds or
	// nanoseconds) or Dates (cftime dates, of Data.Shape). A nil Dates
	// slice counts as zero dates. With no Shape, Dates is one-dimensional.
	Data *Data
	// Attrs are the variable's attributes, in order.
	Attrs Attrs
	// Encoding is the variable's encoding, as xarray's: CF encoding
	// ("units", "calendar", "dtype", "_FillValue", "missing_value",
	// "scale_factor", "add_offset", "_Unsigned", "coordinates", "bounds",
	// "grid_mapping", ...) and Zarr encoding ("chunks", "shards",
	// "compressors", "filters", "serializer", "fill_value",
	// "write_empty_chunks", "chunk_key_encoding"). A nil value is
	// Python's None. float64, int, int64 and bool values are Python
	// scalars; float32 and the sized integer types NumPy scalars, as
	// NumPy's promotion rules tell them apart. Codecs are
	// []zarr.CodecSpec, chunks an int or []int (ignored if not one per
	// dimension, as xarray does). Other chunks, such as a string, are
	// refused, where xarray ignores those of the wrong length.
	Encoding map[string]any
	// Coord marks a coordinate (dimension coordinates, the variables
	// named as their dimension, are coordinates anyway).
	Coord bool
}

// A DatasetSpec describes a dataset to write.
type DatasetSpec struct {
	Attrs Attrs
	// Variables are the dataset's variables, each with its own name, as
	// in an xarray Dataset: Write refuses a name that appears twice.
	Variables []*VariableSpec
	// Encoding is the dataset's encoding, as xarray's Dataset.encoding:
	// not written, but rioxarray-style writers keep their "grid_mapping"
	// there.
	Encoding map[string]any
}

// Variable returns the named variable, or nil.
func (ds *DatasetSpec) Variable(name string) *VariableSpec {
	for _, v := range ds.Variables {
		if v.Name == name {
			return v
		}
	}
	return nil
}

// cfRelated are the attributes CF encoding moves from the encoding to the
// attributes (xarray's CF_RELATED_DATA).
var cfRelated = []string{"bounds", "grid_mapping", "climatology", "geometry", "node_coordinates", "node_count", "part_node_count", "interior_ring", "cell_measures", "formula_terms"}

// pyDict is a Python dict of encoding values: absent keys and None
// (nil) differ.
type pyDict map[string]any

func (d pyDict) has(k string) bool { _, ok := d[k]; return ok }
func (d pyDict) pop(k string) any {
	v := d[k]
	delete(d, k)
	return v
}

// An encVar is a variable during encoding.
type encVar struct {
	name  string
	dims  []string
	shape []uint64
	// The values of numbers, strings and bytes are those of nd, with changes
	// to make to numbers. col then has the first number, changed, for the type
	// that they get. Times are all in col, or in dates.
	nd      *zarr.NDArray
	changes []func(*column) error
	col     *column
	dates   []Date // cftime dates
	attrs   Attrs
	enc     pyDict
	// existing marks times for an existing variable. It keeps its units,
	// calendar and data type (those of enc), so the numbers must be right
	// for these.
	existing bool
}

func (v *encVar) dtype() dtype {
	switch {
	case v.col != nil:
		return v.col.dt
	case v.dates != nil:
		return dtObject
	}
	return dtypeOf(v.nd.DataType)
}

// change changes every value on its own by f, in place. Of the numbers of an
// array only the first is changed here, which tells their new type, or that
// f cannot take theirs. ndarray changes them all, a block at a time.
func (v *encVar) change(f func(*column) error) error {
	if v.nd != nil {
		v.changes = append(v.changes, f)
	}
	return f(v.col)
}

// safeSetitem is xarray's safe_setitem: attributes encoding sets must not
// exist yet.
func (v *encVar) safeSetitem(key string, value any) error {
	if v.attrs.Has(key) {
		return fmt.Errorf("geozarr: key %q already exists in attrs on variable %q, and will not be overwritten", key, v.name)
	}
	v.attrs.Set(key, value)
	return nil
}

// popTo is xarray's pop_to: moves a non-None encoding value to the
// attributes.
func (v *encVar) popTo(key string) (any, error) {
	val := v.enc.pop(key)
	if val != nil {
		if err := v.safeSetitem(key, val); err != nil {
			return nil, err
		}
	}
	return val, nil
}

// newEncVar takes a variable's values for encoding.
func newEncVar(spec *VariableSpec) (*encVar, error) {
	v := &encVar{name: spec.Name, dims: spec.Dims, attrs: spec.Attrs.Clone(), enc: pyDict{}}
	for k, x := range spec.Encoding {
		v.enc[k] = x
	}
	if spec.Name == "" {
		return nil, fmt.Errorf("geozarr: invalid name '' for a variable: names must have at least one character")
	}
	d := spec.Data
	switch {
	case d == nil:
		return nil, fmt.Errorf("geozarr: variable %q has no data", spec.Name)
	case d.Values == nil:
		v.dates, v.shape = d.Dates, spec.shape()
		if !datesMatchShape(v.dates, v.shape) {
			return nil, fmt.Errorf("geozarr: the dates do not match their shape %v (variable %q)", v.shape, v.name)
		}
		if v.dates == nil {
			v.dates = []Date{} // dtype distinguishes dates from other values by a non-nil slice.
		}
	default:
		v.nd, v.shape = d.Values, d.Values.Shape
		dt, values := dtypeOf(d.Values.DataType), *d.Values
		if !numeric(dt) && dt.kind != 'M' && dt.kind != 'm' {
			break
		}
		if n, size := values.Len(), values.DataType.Size; numeric(dt) && n > 1 && len(values.Data) == n*size {
			values.Shape, values.Data = []uint64{1}, values.Data[:size]
		}
		c, err := columnOf(&values, dt)
		if err != nil {
			return nil, err
		}
		v.col = &c
		if !numeric(dt) {
			switch dt.unit {
			case "s", "ms", "us", "ns":
			default:
				return nil, fmt.Errorf("%w: %s values (only s, ms, us and ns, as pandas)", errUnsupported, dt)
			}
			v.nd = nil
		}
	}
	if len(v.shape) != len(v.dims) {
		return nil, fmt.Errorf("geozarr: variable %q has %d dimensions for values of shape %v", v.name, len(v.dims), v.shape)
	}
	return v, nil
}

// datesMatchShape compares the count without overflowing the shape product.
func datesMatchShape(dates []Date, shape []uint64) bool {
	if len(dates) == 0 {
		return slices.Contains(shape, 0)
	}
	n := uint64(len(dates))
	for _, size := range shape {
		if size == 0 || n%size != 0 {
			return false
		}
		n /= size
	}
	return n == 1
}

// encodingDType returns the "dtype" encoding as a NumPy dtype, nil if
// unset. (np.dtype(None) is float64.)
func (v *encVar) encodingDType() (*dtype, error) {
	x, ok := v.enc["dtype"]
	if !ok {
		return nil, nil
	}
	if x == nil {
		return &dtFloat64, nil
	}
	s, ok := x.(string)
	if !ok {
		return nil, fmt.Errorf("geozarr: encoding dtype %v is not a NumPy type name", x)
	}
	dt, err := parseNumpyDType(s)
	if err != nil {
		return nil, err
	}
	return &dt, nil
}

// encodeCF encodes a variable as xarray's encode_zarr_variable does
// (encode_cf_variable with the Zarr coders).
func (v *encVar) encodeCF() error {
	steps := []func() error{v.encodeDatetime, v.encodeTimedelta, v.encodeScaleOffset, v.encodeMask, v.encodeDType, v.encodeDefaultFill}
	for _, step := range steps {
		if err := step(); err != nil {
			return fmt.Errorf("%w (encoding variable %q)", err, v.name)
		}
	}
	for _, k := range cfRelated {
		if _, err := v.popTo(k); err != nil {
			return err
		}
	}
	if v.dates != nil && len(v.dates) == 0 {
		// ensure_dtype_not_object: an empty object array is float64.
		v.dates, v.col = nil, &column{dt: dtFloat64, f: []float64{}}
	}
	return nil
}

func (v *encVar) strEncoding(key string) (string, error) {
	switch x := v.enc.pop(key).(type) {
	case nil:
		return "", nil
	case string:
		return x, nil
	default:
		return "", fmt.Errorf("geozarr: encoding %s %v is not a string", key, x)
	}
}

// encodeDatetime is CFDatetimeCoder.encode.
func (v *encVar) encodeDatetime() error {
	if len(v.dates) == 0 && (v.col == nil || v.col.dt.kind != 'M') {
		return nil // an empty object array holds no cftime dates
	}
	units, err := v.strEncoding("units")
	if err != nil {
		return err
	}
	calendar, err := v.strEncoding("calendar")
	if err != nil {
		return err
	}
	dt, err := v.encodingDType()
	if err != nil {
		return err
	}
	if v.enc.has("add_offset") || v.enc.has("scale_factor") {
		dt = &dtFloat64
	}
	if v.existing && calendar == "" && (v.dates != nil || !allNaT(v.col.i)) {
		calendar = "standard" // as readers take it, not that of the values
	}
	var out encodedTimes
	if v.dates != nil {
		out, err = encodeCftime(v.dates, units, calendar, dt)
		v.dates = nil
	} else {
		out, err = encodeDatetime64(v.col.i, v.col.dt.unit, units, calendar, dt)
	}
	if err != nil {
		return err
	}
	v.col = &out.col
	if err := v.checkUnits(units, cleanupTimeUnits(units), out.units); err != nil {
		return err
	}
	if err := v.safeSetitem("units", out.units); err != nil {
		return err
	}
	return v.safeSetitem("calendar", out.calendar)
}

func allNaT(times []int64) bool {
	return !slices.ContainsFunc(times, func(t int64) bool { return t != nat })
}

// checkUnits refuses times for an existing variable that were encoded in
// other units than its own. Where these are too coarse for integers, xarray
// encodes in finer ones, but the variable keeps its units attribute, and
// readers take the numbers for the coarser unit. want is units as encoding
// spells them.
func (v *encVar) checkUnits(units, want, got string) error {
	switch {
	case !v.existing || got == want || v.col.len() == 0:
		return nil
	case units == "":
		return fmt.Errorf("geozarr: the existing variable has no time units")
	case v.col.dt.kind == 'i' && allNaT(v.col.i):
		return nil // the same number in all units
	}
	return fmt.Errorf("geozarr: the existing variable is stored as %v in %q, and these times need %q: create it with finer units or a floating-point dtype in its encoding", v.enc["dtype"], units, got)
}

// encodeTimedelta is CFTimedeltaCoder.encode.
func (v *encVar) encodeTimedelta() error {
	if v.col == nil || v.col.dt.kind != 'm' {
		return nil
	}
	dt, err := v.encodingDType()
	if err != nil {
		return err
	}
	units, err := v.strEncoding("units")
	if err != nil {
		return err
	}
	if v.enc.has("add_offset") || v.enc.has("scale_factor") {
		dt = &dtFloat64
	}
	if err := v.safeSetitem("dtype", "timedelta64["+v.col.dt.unit+"]"); err != nil {
		return err
	}
	num, got, err := encodeTimedelta64(v.col.i, v.col.dt.unit, units, dt)
	if err != nil {
		return err
	}
	v.col = &num
	if err := v.checkUnits(units, units, got); err != nil {
		return err
	}
	return v.safeSetitem("units", got)
}

// encodeScaleOffset is CFScaleOffsetCoder.encode.
func (v *encVar) encodeScaleOffset() error {
	if !v.enc.has("scale_factor") && !v.enc.has("add_offset") {
		return nil
	}
	if v.col == nil {
		return fmt.Errorf("geozarr: cannot scale %s values", v.dtype())
	}
	dt := v.col.dt
	if !v.enc.has("_FillValue") && !v.enc.has("missing_value") {
		var err error
		if dt, err = chooseEncodingFloat(dt, v.enc); err != nil {
			return err
		}
	}
	if err := v.change(func(c *column) error { return c.castTo(c, dt) }); err != nil {
		return err
	}
	for _, k := range []string{"add_offset", "scale_factor"} {
		if !v.enc.has(k) {
			continue
		}
		val, err := v.popTo(k)
		if err != nil {
			return err
		}
		if val == nil {
			return fmt.Errorf("geozarr: unsupported operand type(s): None %s", k)
		}
		s, err := goScalar(val)
		if err != nil {
			return err
		}
		op := byte('-')
		if k == "scale_factor" {
			op = '/'
		}
		if err := v.change(func(c *column) error { return inPlace(c, op, s) }); err != nil {
			return err
		}
	}
	return nil
}

// chooseEncodingFloat is _choose_float_dtype, with the types of the
// encoding's scale_factor and add_offset.
func chooseEncodingFloat(t dtype, enc pyDict) (dtype, error) {
	sf, offs := enc["scale_factor"], enc["add_offset"]
	if sf != nil || offs != nil {
		typeOf := func(x any) (dtype, error) {
			s, err := goScalar(x)
			if err != nil {
				return dtype{}, err
			}
			switch {
			case !s.weak:
				return s.dt, nil
			case s.dt.kind == 'b':
				return dtBool, nil
			case s.i != nil:
				return dtInt64, nil
			}
			return dtFloat64, nil
		}
		var st, ot dtype
		var err error
		if sf != nil {
			if st, err = typeOf(sf); err != nil {
				return dtype{}, err
			}
		}
		if offs != nil {
			if ot, err = typeOf(offs); err != nil {
				return dtype{}, err
			}
		}
		if sf != nil && offs != nil && ot == st && st.kind == 'f' && st.size >= 4 {
			if t.size == 4 && t.isInt() {
				return dtFloat64, nil
			}
			return st, nil
		}
		if offs != nil {
			return dtFloat64, nil
		}
		if st.kind != 'f' {
			return dtype{}, fmt.Errorf("%w: scale_factor of type %s", errUnsupported, st)
		}
		return st, nil
	}
	switch {
	case t.kind == 'f' && t.size <= 4:
		return dtFloat32, nil
	case t.isInt() && t.size <= 2:
		return dtFloat32, nil
	}
	return dtFloat64, nil
}

// fillInteger truncates a float before range checking or wrapping it.
func fillInteger(f float64) (*big.Int, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("geozarr: cannot convert float %v to integer", f)
	}
	n, _ := new(big.Float).SetFloat64(f).Int(nil)
	return n, nil
}

// typedScalar returns dt.type(x): x converted to a NumPy scalar of dt.
func typedScalar(x any, dt dtype) (scalar, error) {
	s, err := fillScalar(x, dt)
	if err != nil {
		return scalar{}, err
	}
	if numeric(dt) && s.i == nil && !numeric(s.dt) {
		return scalar{}, fmt.Errorf("geozarr: cannot convert %v to %s", s, dt)
	}
	out := scalar{dt: dt}
	switch dt.kind {
	case 'f':
		if s.i != nil {
			out.f = bigToFloat(s.i, dt.size)
		} else {
			out.f = roundFloat(s.float(), dt.size)
		}
	case 'i', 'u':
		var n *big.Int
		switch {
		case s.i != nil || s.dt.kind == 'b':
			n = s.bigInt()
		case s.dt.kind == 'f':
			n, err = fillInteger(s.f)
			if err != nil {
				return scalar{}, err
			}
		default:
			return scalar{}, fmt.Errorf("geozarr: cannot convert %v to %s", s, dt)
		}
		lo, hi := intRange(dt)
		if n.Cmp(lo) < 0 || n.Cmp(hi) > 0 {
			return scalar{}, fmt.Errorf("geozarr: Python integer %s out of bounds for %s", n, dt)
		}
		out.i = n
	case 'b':
		out.b = s.dt.kind == 'b' && s.b || s.i != nil && s.i.Sign() != 0 || s.dt.kind == 'f' && s.f != 0
	case 'c':
		out.c = complex(roundFloat(s.float(), dt.size/2), 0)
		if s.dt.kind == 'c' {
			out.c = complex(roundFloat(real(s.c), dt.size/2), roundFloat(imag(s.c), dt.size/2))
		}
	default:
		return s, nil
	}
	return out, nil
}

// unsignedFillInteger checks the value before any cast to the stored type.
func unsignedFillInteger(x any) (*big.Int, error) {
	s, err := goScalar(x)
	if err != nil {
		return nil, err
	}
	if s.i == nil && s.dt.kind == 'f' {
		return fillInteger(s.f)
	}
	return s.bigInt(), nil
}

// encodeUnsignedFill is _encode_unsigned_fill_value.
func encodeUnsignedFill(x any, dt dtype) (scalar, error) {
	n, err := unsignedFillInteger(x)
	if err != nil {
		return scalar{}, err
	}
	if dt.size == 0 {
		return scalar{}, fmt.Errorf("%w: cannot encode an _Unsigned fill value for %s without an explicit dtype", errUnsupported, dt)
	}
	lo, hi := intRange(dt)
	if n.Cmp(lo) >= 0 && n.Cmp(hi) <= 0 {
		return scalar{dt: dt, i: n}, nil
	}
	// The fill value of the in-memory type, viewed as the on-disk type.
	mask := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(8*dt.size)), big.NewInt(1))
	m := new(big.Int).And(n, mask)
	if dt.kind == 'i' && m.Cmp(hi) > 0 {
		m.Sub(m, new(big.Int).Lsh(big.NewInt(1), uint(8*dt.size)))
	}
	return scalar{dt: dt, i: m}, nil
}

// allcloseOrEquiv is duck_array_ops.allclose_or_equiv of two scalars.
func allcloseOrEquiv(a, b any) bool {
	sa, err1 := fillScalar(a, dtype{kind: 'c'})
	sb, err2 := fillScalar(b, dtype{kind: 'c'})
	if err1 != nil || err2 != nil {
		return pyEqual(a, b)
	}
	x, y := sa.complex(), sb.complex()
	if cmplx.IsNaN(x) || cmplx.IsNaN(y) {
		return cmplx.IsNaN(x) && cmplx.IsNaN(y)
	}
	if cmplx.IsInf(x) || cmplx.IsInf(y) {
		return x == y
	}
	return cmplx.Abs(x-y) <= 1e-8+1e-5*cmplx.Abs(y)
}

// encodeMask is CFMaskCoder.encode.
func (v *encVar) encodeMask() error {
	dt := v.dtype()
	edt, err := v.encodingDType()
	if err != nil {
		return err
	}
	if edt != nil {
		dt = *edt
	}
	hasUnsigned := v.enc["_Unsigned"] != nil
	fv, mv := v.enc["_FillValue"], v.enc["missing_value"]
	if fv == nil && mv == nil {
		return nil
	}
	if parts, ok := fv.([]any); ok && dt.kind == 'c' && len(parts) == 2 {
		// The real and imaginary part, as Variable.Encoding has them.
		re, okRe := toFloat(parts[0])
		im, okIm := toFloat(parts[1])
		if okRe && okIm {
			fv = complex(re, im)
		}
	}
	if fv != nil && mv != nil && !allcloseOrEquiv(fv, mv) {
		return fmt.Errorf("geozarr: variable %q has conflicting _FillValue (%v) and missing_value (%v)", v.name, fv, mv)
	}
	packed := v.enc.has("add_offset") || v.enc.has("scale_factor")
	var fill any
	if fv != nil {
		switch {
		case hasUnsigned:
			s, err := encodeUnsignedFill(fv, dt)
			if err != nil {
				return err
			}
			v.enc["_FillValue"] = s
		case !packed:
			s, err := typedScalar(fv, dt)
			if err != nil {
				return err
			}
			v.enc["_FillValue"] = s
		}
		if fill, err = v.popTo("_FillValue"); err != nil {
			return err
		}
	}
	if mv != nil {
		if a, ok := v.attrs.Get("_FillValue"); ok {
			// Check missing_value but store the attribute. Empty dates
			// have no integer width to cast to.
			if hasUnsigned {
				if _, err := unsignedFillInteger(mv); err != nil {
					return err
				}
			}
			v.enc["missing_value"] = a
		} else if hasUnsigned {
			s, err := encodeUnsignedFill(mv, dt)
			if err != nil {
				return err
			}
			v.enc["missing_value"] = s
		} else if !packed {
			s, err := typedScalar(mv, dt)
			if err != nil {
				return err
			}
			v.enc["missing_value"] = s
		}
		if fill, err = v.popTo("missing_value"); err != nil {
			return err
		}
	}
	if fill != nil && v.col != nil {
		fs, err := goScalar(fill)
		if err != nil {
			return err
		}
		if !fs.isNull() {
			units, _ := v.attrs.Get("units")
			if timeLike(units) != "" && v.col.dt.isInt() {
				// NaT, as the minimum int64, becomes the fill value.
				rt, err := resultType(v.col.dt, fs)
				if err != nil {
					return err
				}
				fc, err := scalarIn(fs, rt)
				if err != nil {
					return err
				}
				if err := v.change(func(c *column) error {
					var ints []int64
					if c.dt.kind == 'i' {
						ints = c.i
					}
					err := c.castTo(c, rt)
					for k, x := range ints {
						if x == math.MinInt64 && err == nil {
							c.setFrom(k, fc, 0)
						}
					}
					return err
				}); err != nil {
					return err
				}
			} else {
				if err := v.change(func(c *column) error { return fillna(c, fs) }); err != nil {
					return err
				}
				if timeLike(units) != "" && (fs.dt.kind == 'i' || fs.dt.kind == 'u' || fs.i != nil) {
					t := fs.dt
					if fs.weak {
						t = dtInt64
					}
					if err := v.change(func(c *column) error { return v.castInts(c, t) }); err != nil {
						return err
					}
				}
			}
		}
	}
	if fill != nil && hasUnsigned {
		if _, err := v.popTo("_Unsigned"); err != nil {
			return err
		}
		if v.col != nil {
			signed := dtype{kind: 'i', size: v.col.dt.size}
			if err := v.change(func(c *column) error {
				around(c)
				if err := castColumn(c, signed); err != nil {
					return err
				}
				return castColumn(c, dt)
			}); err != nil {
				return err
			}
		}
		v.attrs.Set("_FillValue", fill)
	}
	return nil
}

// encodeDType is NonStringCoder.encode: the cast to the encoding's dtype.
func (v *encVar) encodeDType() error {
	x, ok := v.enc["dtype"]
	if !ok || x == "S1" {
		return nil
	}
	dt, err := v.encodingDType()
	if err != nil {
		return err
	}
	delete(v.enc, "dtype")
	if dt == nil || *dt == v.dtype() {
		return nil
	}
	if v.dates != nil && len(v.dates) == 0 && numeric(*dt) {
		// An empty object array casts to anything.
		c, err := (&column{dt: dtFloat64, f: []float64{}}).astype(*dt)
		if err != nil {
			return err
		}
		v.dates, v.col = nil, &c
		return nil
	}
	if v.col == nil {
		return fmt.Errorf("%w: casting %s values to %s", errUnsupported, v.dtype(), *dt)
	}
	return v.change(func(c *column) error {
		if dt.isInt() {
			return v.castInts(c, *dt)
		}
		return castColumn(c, *dt)
	})
}

// castInts rounds values and casts them to an integer type. NumPy's cast
// wraps the numbers that do not fit and takes NaN for 0, which gives other
// times: those for an existing variable are refused then.
func (v *encVar) castInts(c *column, t dtype) error {
	around(c)
	if !v.existing {
		return castColumn(c, t)
	}
	times := c.copy()
	if err := castColumn(c, t); err != nil {
		return err
	}
	for k := range c.len() {
		if c.toFloatValue(k, 8) != times.toFloatValue(k, 8) {
			return fmt.Errorf("geozarr: the existing variable is stored as %s, which cannot hold these times: they are out of its range, or NaT without a _FillValue", t)
		}
	}
	return nil
}

// encodeDefaultFill is DefaultFillvalueCoder.encode: floats get a NaN
// _FillValue.
func (v *encVar) encodeDefaultFill() error {
	if v.attrs.Has("_FillValue") || v.enc.has("_FillValue") || v.dtype().kind != 'f' {
		return nil
	}
	v.attrs.Set("_FillValue", scalar{dt: v.dtype(), f: nanValue()})
	return nil
}

// attrValue is encode_zarr_attr_value: NumPy scalars as Python values.
func attrValue(x any) (any, error) {
	s, ok := x.(scalar)
	if !ok {
		return x, nil
	}
	switch {
	case s.null:
		return nil, nil
	case s.i != nil:
		return exactInt(s.i), nil
	case s.dt.kind == 'f':
		return s.f, nil
	case s.dt.kind == 'b':
		return s.b, nil
	case s.dt.kind == 'U' || s.dt.kind == 'T':
		return s.s, nil
	}
	return nil, fmt.Errorf("geozarr: cannot write attribute value %v", s)
}

// fillValueCoder is xarray's FillValueCoder.encode (Zarr v3 _FillValue
// attributes), for values of dtype dt.
func fillValueCoder(x any, dt dtype) (any, error) {
	s, err := fillScalar(x, dt)
	if err != nil {
		if b, ok := x.([]byte); ok && dt.kind == 'S' {
			return base64.StdEncoding.EncodeToString(b), nil
		}
		return nil, err
	}
	switch dt.kind {
	case 'b':
		return s.dt.kind == 'b' && s.b || s.i != nil && s.i.Sign() != 0 || s.dt.kind == 'f' && s.f != 0 || s.dt.kind == 'U' && s.s != "", nil
	case 'i', 'u':
		switch {
		case s.i != nil:
			return exactInt(s.i), nil
		case s.dt.kind == 'f' && !math.IsNaN(s.f) && !math.IsInf(s.f, 0):
			n, _ := new(big.Float).SetFloat64(s.f).Int(nil)
			return exactInt(n), nil
		}
		return nil, fmt.Errorf("geozarr: failed to encode fill_value: expected int or float for dtype %s, got %v", dt, s)
	case 'f':
		if s.i == nil && s.dt.kind != 'f' {
			return nil, fmt.Errorf("geozarr: failed to encode fill_value: expected int or float for dtype %s, got %v", dt, s)
		}
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], math.Float64bits(s.float()))
		return base64.StdEncoding.EncodeToString(b[:]), nil
	case 'c':
		if s.dt.kind != 'c' {
			return nil, fmt.Errorf("geozarr: failed to encode fill_value: expected complex for dtype %s", dt)
		}
		enc := func(f float64) string {
			var b [8]byte
			binary.LittleEndian.PutUint64(b[:], math.Float64bits(f))
			return base64.StdEncoding.EncodeToString(b[:])
		}
		return []any{enc(real(s.c)), enc(imag(s.c))}, nil
	case 'U':
		return pyStr(s), nil
	}
	return nil, fmt.Errorf("geozarr: failed to encode fill_value: unsupported dtype %s", dt)
}

// goFill returns a fill value as a Go value of the element type of dt,
// for zarr-go.
func goFill(x any, dt dtype) (any, error) {
	s, err := fillScalar(x, dt)
	if err != nil {
		return nil, err
	}
	switch dt.kind {
	case 'f':
		if s.i != nil {
			return bigToFloat(s.i, 8), nil
		}
		if !numeric(s.dt) {
			return nil, fmt.Errorf("geozarr: cannot convert %v to %s", s, dt)
		}
		return s.float(), nil
	case 'i':
		t, err := typedScalar(x, dt)
		if err != nil {
			return nil, err
		}
		return t.i.Int64(), nil
	case 'u':
		t, err := typedScalar(x, dt)
		if err != nil {
			return nil, err
		}
		return t.i.Uint64(), nil
	case 'b':
		t, err := typedScalar(x, dt)
		if err != nil {
			return nil, err
		}
		return t.b, nil
	case 'c':
		t, err := typedScalar(x, dt)
		if err != nil {
			return nil, err
		}
		return t.c, nil
	}
	return x, nil
}

// numpyDTypeName parses NumPy dtype strings: "int16", "float32", "<f4",
// "i2", "u1", "bool", "complex64", "datetime64[ns]", "S1".
var numpyDTypeName = regexp.MustCompile(`^([<>|=]?)([biufcMmSU])(\d+)(?:\[(\w+)\])?$`)

// parseNumpyDType parses the NumPy dtype strings numpyDTypeName does, and
// "StringDType()", the variable-length string type xarray decodes Zarr
// string arrays to (and Open reports in their encoding).
func parseNumpyDType(s string) (dtype, error) {
	if s == "StringDType()" {
		return dtype{kind: 'T'}, nil
	}
	names := map[string]string{
		"bool": "b1", "int8": "i1", "int16": "i2", "int32": "i4", "int64": "i8",
		"uint8": "u1", "uint16": "u2", "uint32": "u4", "uint64": "u8",
		"float16": "f2", "float32": "f4", "float64": "f8", "complex64": "c8", "complex128": "c16",
		"?": "b1", "byte": "i1", "short": "i2", "intc": "i4", "int": "i8", "long": "i8", "longlong": "i8",
		"ubyte": "u1", "ushort": "u2", "uintc": "u4", "uint": "u8", "ulonglong": "u8",
		"half": "f2", "single": "f4", "double": "f8", "float": "f8", "complex": "c16",
	}
	if n, ok := names[s]; ok {
		s = n
	}
	if strings.HasPrefix(s, "datetime64[") || strings.HasPrefix(s, "M8[") {
		return dtype{kind: 'M', size: 8, unit: strings.TrimSuffix(s[strings.Index(s, "[")+1:], "]")}, nil
	}
	if strings.HasPrefix(s, "timedelta64[") || strings.HasPrefix(s, "m8[") {
		return dtype{kind: 'm', size: 8, unit: strings.TrimSuffix(s[strings.Index(s, "[")+1:], "]")}, nil
	}
	m := numpyDTypeName.FindStringSubmatch(s)
	if m == nil {
		return dtype{}, fmt.Errorf("geozarr: data type %q not understood", s)
	}
	n, _ := strconv.Atoi(m[3])
	k := m[2][0]
	switch k {
	case 'b':
		return dtBool, nil
	case 'U':
		return dtype{kind: 'U', size: n}, nil
	case 'S':
		return dtype{kind: 'S', size: n}, nil
	}
	return dtype{kind: k, size: n}, nil
}
