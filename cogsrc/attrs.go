package cogsrc

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	geotiff "github.com/solomonsealed/geotiff-go"
	"github.com/solomonsealed/geotiff-go/geokeys"
	zarr "github.com/solomonsealed/zarr-go"
)

// dataAttrs returns band_data's attributes as a Zarr store written by
// xarray would hold them, from rioxarray's _get_rasterio_attrs: the
// dataset's and the first band's metadata items, nodata, scales and
// offsets, descriptions and units, and the grid mapping as a coordinate.
func dataAttrs(img *geotiff.Image, dt zarr.DataType) (map[string]any, error) {
	attrs := map[string]any{}
	for _, md := range []map[string]string{img.Metadata(""), img.BandMetadata(0, "")} {
		for k, v := range md {
			k, v := parseTag(k, v)
			attrs[k] = v
		}
	}
	// What rasterio says otherwise (FILL_VALUE_NAMES and
	// UNWANTED_RIO_ATTRS), and the scales and offsets, which are the bands'
	// below. Items of these names are not: GDAL's netCDF driver adds them to
	// a packed variable's band, and they stay when its values are unscaled.
	for _, k := range []string{"_FillValue", "missing_value", "fill_value", "nodata", "nodatavals", "is_tiled", "res", "scale_factor", "add_offset", "scales", "offsets"} {
		delete(attrs, k)
	}
	if text, _ := img.NoDataText(); text != "" { // old GDALs empty the tag to remove the value
		v, _ := img.NoData()
		if fill, ok := fillValue(text, v, dt); ok {
			attrs["_FillValue"] = fill
		}
	}

	n := img.Bands()
	perBand := func(get func(int) (float64, bool), def float64) (vals []any, set bool) {
		vals = make([]any, n)
		for b := range n {
			v, ok := get(b)
			if !ok {
				v = def
			}
			vals[b], set = v, set || ok
		}
		return vals, set
	}
	for _, p := range []struct {
		one, many string
		get       func(int) (float64, bool)
		def       float64
	}{{"scale_factor", "scales", img.Scale, 1}, {"add_offset", "offsets", img.Offset, 0}} {
		vals, set := perBand(p.get, p.def)
		switch {
		case !set:
		case allEqual(vals):
			attrs[p.one] = vals[0]
		default:
			attrs[p.many] = vals
		}
	}
	if scale, offset, ok := verticalScale(img); ok { // before the items, as in GDAL
		attrs["scale_factor"], attrs["add_offset"] = scale, offset
	}

	descs, units, heights := make([]any, n), make([]any, n), verticalUnit(img)
	var anyDesc, anyUnit bool
	for b := range n {
		if d := img.Description(b); d != "" {
			descs[b], anyDesc = d, true
		}
		u := img.Unit(b)
		if u == "" {
			u = heights
		}
		units[b], anyUnit = u, anyUnit || u != ""
	}
	switch {
	case !anyDesc:
	case allEqual(descs):
		attrs["long_name"] = descs[0]
	default:
		attrs["long_name"] = descs
	}
	switch {
	case !anyUnit:
	case n == 1:
		attrs["units"] = units[0]
	default:
		attrs["units"] = units
	}

	attrs["coordinates"] = gridMappingVar
	attrs["grid_mapping"] = gridMappingVar
	return attrs, nil
}

// verticalScale returns the scale and offset in the Z values of
// ModelPixelScale and ModelTiepoint. For one band with a vertical CRS, GDAL
// stores them there and not as metadata items. ok is false if they are 1 and
// 0, and for a scale of 0, which files with a 2-D location have. GDAL does not
// read them with GeoTIFF 1.0 keys, whose vertical CRS it leaves out.
func verticalScale(img *geotiff.Image) (scale, offset float64, ok bool) {
	keys := img.GeoKeys()
	if keys == nil || img.Bands() != 1 || keys.Version == 1 && keys.Revision == 1 && keys.Minor == 0 {
		return 0, 0, false
	}
	c := keys.CRS()
	vertical := max(c.VerticalCRS, c.VerticalDatum, c.VerticalUnits)
	if vertical == 0 || vertical > geokeys.UserDefined || c.ProjectedCRS == 0 && c.GeodeticCRS == 0 {
		return 0, 0, false
	}
	pixel, _ := img.Tag(geotiff.TagModelPixelScale)
	tie, _ := img.Tag(geotiff.TagModelTiepoint)
	s, p := pixel.Floats(), tie.Floats()
	if len(s) < 3 || slices.Contains(s[:3], 0) || len(p) < 6 {
		return 0, 0, false
	}
	scale, offset = s[2], p[5]-float64(p[2]*s[2])
	for _, v := range []float64{scale, offset} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, 0, false
		}
	}
	return scale, offset, scale != 1 || offset != 0
}

func allEqual(v []any) bool {
	for _, x := range v[1:] {
		if x != v[0] {
			return false
		}
	}
	return true
}

// fillValue returns a nodata value (its tag's text, and the float64 GDAL
// reads it as) as band_data's _FillValue attribute: cast to the data type
// (as rioxarray casts it), then as xarray writes a _FillValue to Zarr v3,
// which for floats is the base64 of the little-endian float64. int64 and
// uint64 values keep the text's exact value. A value an integer type
// can't hold is left out, as no pixel can equal it.
func fillValue(text string, v float64, dt zarr.DataType) (any, bool) {
	name := dt.String()
	switch name {
	case "float32", "float64":
		if name == "float32" {
			v = float64(float32(v))
		}
		bits := math.Float64bits(v)
		if math.IsNaN(v) {
			bits = 0x7ff8000000000000 // NaN as Python's float has it
		}
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], bits)
		return base64.StdEncoding.EncodeToString(b[:]), true
	case "int64":
		if i, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64); err == nil {
			return i, true
		}
	case "uint64":
		if u, err := strconv.ParseUint(strings.TrimSpace(text), 10, 64); err == nil {
			return u, true
		}
	}
	if math.IsNaN(v) {
		return nil, false
	}
	t := math.Trunc(v) // NumPy's cast of a float to an integer type
	bits := 8 * dt.Size
	if strings.HasPrefix(name, "uint") {
		if t < 0 || t >= math.Ldexp(1, bits) {
			return nil, false
		}
		return uint64(t), true
	}
	if t < -math.Ldexp(1, bits-1) || t >= math.Ldexp(1, bits-1) {
		return nil, false
	}
	return int64(t), true
}

// parseTag is rioxarray's _parse_tag: a key without a netCDF NC_GLOBAL#
// prefix, and a value that reads as an integer, a float, or (in braces) a
// list of floats is that number or list. Values that are not finite stay
// text, as JSON holds no NaN.
func parseTag(key, value string) (string, any) {
	if i := strings.LastIndex(key, "NC_GLOBAL#"); i >= 0 {
		key = key[i+len("NC_GLOBAL#"):]
	}
	if inner := strings.Trim(value, "{}"); strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}") && strings.TrimSpace(inner) != "" {
		// NumPy's fromstring(..., sep=","), which fails unless every item
		// is a float (and takes no underscores).
		var list []any
		for _, part := range strings.Split(inner, ",") {
			f, ok := pyFloat(part)
			if !ok || strings.Contains(part, "_") {
				return key, toNumeric(value)
			}
			if math.IsNaN(f) || math.IsInf(f, 0) {
				return key, value
			}
			list = append(list, f)
		}
		return key, list
	}
	return key, toNumeric(value)
}

// toNumeric is rioxarray's _to_numeric: Python's int(value), else
// float(value), else the text.
func toNumeric(value string) any {
	s := strings.TrimSpace(value)
	if pyIntSyntax.MatchString(s) {
		digits := strings.ReplaceAll(strings.TrimPrefix(s, "+"), "_", "")
		if i, err := strconv.ParseInt(digits, 10, 64); err == nil {
			return i
		}
		if u, err := strconv.ParseUint(digits, 10, 64); err == nil {
			return u
		}
		neg := strings.HasPrefix(digits, "-")
		digits = strings.TrimLeft(strings.TrimPrefix(digits, "-"), "0")
		if neg {
			digits = "-" + digits
		}
		return json.Number(digits)
	}
	if f, ok := pyFloat(s); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return f
	}
	return value
}

var (
	pyIntSyntax   = regexp.MustCompile(`^[+-]?[0-9]+(_[0-9]+)*$`)
	pyFloatSyntax = regexp.MustCompile(`^[+-]?(([0-9]+(_[0-9]+)*)?\.?[0-9]+(_[0-9]+)*|[0-9]+(_[0-9]+)*\.)([eE][+-]?[0-9]+(_[0-9]+)*)?$`)
	pySpecial     = regexp.MustCompile(`(?i)^[+-]?(inf|infinity|nan)$`)
)

// pyFloat is Python's float() of a string.
func pyFloat(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	switch {
	case pySpecial.MatchString(s):
		f, err := strconv.ParseFloat(s, 64)
		if err != nil { // "-nan", which Go doesn't take
			return math.NaN(), true
		}
		return f, true
	case pyFloatSyntax.MatchString(s):
		f, err := strconv.ParseFloat(strings.ReplaceAll(s, "_", ""), 64)
		if err != nil && !math.IsInf(f, 0) { // overflow is ±inf, as in Python
			return 0, false
		}
		return f, true
	}
	return 0, false
}
