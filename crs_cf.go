package geozarr

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"weak"

	geodesy "github.com/solomonsealed/geodesy-go"
)

// CF grid mappings (https://cfconventions.org, section 5.6), read as
// pyproj's CRS.from_cf reads them (pyproj/crs/_cf1x8.py).

// CRSFromCF returns the CRS of a CF grid mapping variable's attributes:
// its crs_wkt (or GDAL's spatial_ref) if it has one, otherwise its
// grid_mapping_name and parameters. If these do not give the ellipsoid, it is
// that of the datum or geographic CRS they name, as PROJ's database has it.
// If they name none either, it is that of WGS 84.
func CRSFromCF(attrs map[string]any) (*CRS, error) {
	attrs, err := normalizeObject(attrs)
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"crs_wkt", "spatial_ref"} {
		if v, ok := attrs[k]; ok {
			s, isStr := v.(string)
			if !isStr {
				return nil, fmt.Errorf("geozarr: %s is not a string", k)
			}
			return ParseCRS(s)
		}
	}
	c, err := crsFromCFParams(attrs)
	if err != nil {
		return nil, err
	}
	if d, ok := attrs["horizontal_datum_name"].(string); ok && d != "undefined" && d != "unknown" {
		c.Datum = geodesy.DatumName(d)
	}
	rememberCF(c, attrs)
	return c, nil
}

// cfMade holds, by weak pointer, the grid mapping attributes CRSFromCF
// made a CRS from, which WriteCRS writes it with: geodesy.CRS has no field
// for them. An entry goes when its CRS is garbage collected.
var cfMade sync.Map // weak.Pointer[CRS] -> map[string]any

// rememberCF records that CRSFromCF made c from attrs.
func rememberCF(c *CRS, attrs map[string]any) {
	k := weak.Make(c)
	cfMade.Store(k, attrs)
	runtime.AddCleanup(c, func(k weak.Pointer[CRS]) { cfMade.Delete(k) }, k)
}

// cfOf returns the grid mapping attributes CRSFromCF made c from, or nil
// if it did not make c: a copy of a CRS it made has none.
func cfOf(c *CRS) map[string]any {
	if v, ok := cfMade.Load(weak.Make(c)); ok {
		return v.(map[string]any)
	}
	return nil
}

// crsFromCFParams reads a grid mapping's grid_mapping_name and parameters
// as the PROJJSON of the CRS pyproj builds from them.
func crsFromCFParams(attrs map[string]any) (*CRS, error) {
	gm, ok := attrs["grid_mapping_name"].(string)
	if !ok {
		return nil, fmt.Errorf("geozarr: CF projection parameters missing 'grid_mapping_name'")
	}
	base, err := cfGeographic(attrs)
	if err != nil {
		return nil, err
	}
	get := func(k string, def float64) (float64, error) {
		v, ok := attrs[k]
		if !ok {
			return def, nil
		}
		return cfNumber(k, v)
	}
	need := func(k string) (float64, error) {
		if _, ok := attrs[k]; !ok {
			return 0, fmt.Errorf("geozarr: CF grid mapping %s needs %s", gm, k)
		}
		return get(k, 0)
	}
	switch gm {
	case "latitude_longitude":
		return geodesy.CRSFromPROJJSON(base)
	case "rotated_latitude_longitude":
		lat, err := need("grid_north_pole_latitude")
		if err != nil {
			return nil, err
		}
		lon, err := need("grid_north_pole_longitude")
		if err != nil {
			return nil, err
		}
		np, err := get("north_pole_grid_longitude", 0)
		if err != nil {
			return nil, err
		}
		return geodesy.CRSFromPROJJSON(map[string]any{
			"type":     "DerivedGeographicCRS",
			"base_crs": base,
			"conversion": map[string]any{
				"method": map[string]any{"name": "Pole rotation (netCDF CF convention)"},
				"parameters": []any{
					cfConvParam{name: "Grid north pole latitude (netCDF CF convention)", value: lat, unit: "degree"}.projjson(),
					cfConvParam{name: "Grid north pole longitude (netCDF CF convention)", value: lon, unit: "degree"}.projjson(),
					cfConvParam{name: "North pole grid longitude (netCDF CF convention)", value: np, unit: "degree"}.projjson(),
				},
			},
		})
	}

	// Projected: build the conversion pyproj builds, which geodesy-go maps
	// to PROJ parameters as for any PROJJSON.
	var code int
	var name string
	var values []cfConvParam
	add := func(epsg int, pname string, k string, def float64, required bool) error {
		var v float64
		var err error
		if required {
			v, err = need(k)
		} else {
			v, err = get(k, def)
		}
		if err != nil {
			return err
		}
		values = append(values, cfConvParam{code: epsg, name: pname, value: v, unit: unitOf(epsg)})
		return nil
	}
	falseOrigin := func(e, n int) error {
		if err := add(e, "false_easting", "false_easting", 0, false); err != nil {
			return err
		}
		return add(n, "false_northing", "false_northing", 0, false)
	}
	var errs []error
	switch gm {
	case "albers_conical_equal_area":
		sp1, sp2, err := cfParallels(attrs)
		if err != nil {
			return nil, err
		}
		code = 9822
		values = append(values, cfConvParam{code: 8823, value: sp1, unit: "degree"}, cfConvParam{code: 8824, value: sp2, unit: "degree"})
		errs = append(errs, add(8821, "", "latitude_of_projection_origin", 0, false), add(8822, "", "longitude_of_central_meridian", 0, false), falseOrigin(8826, 8827))
	case "geostationary":
		sweep, ok := attrs["sweep_angle_axis"].(string)
		if !ok {
			fixed, ok := attrs["fixed_angle_axis"].(string)
			if !ok {
				return nil, fmt.Errorf("geozarr: CF geostationary needs sweep_angle_axis or fixed_angle_axis")
			}
			switch strings.ToLower(fixed) {
			case "x":
				sweep = "y"
			case "y":
				sweep = "x"
			default:
				return nil, fmt.Errorf("geozarr: invalid fixed_angle_axis %q", fixed)
			}
		}
		switch strings.ToLower(sweep) {
		case "x":
			name = "Geostationary Satellite (Sweep X)"
		case "y":
			name = "Geostationary Satellite (Sweep Y)"
		default:
			return nil, fmt.Errorf("geozarr: invalid sweep_angle_axis %q", sweep)
		}
		errs = append(errs, add(0, "Satellite height", "perspective_point_height", 0, true), add(8802, "", "longitude_of_projection_origin", 0, false), falseOrigin(8806, 8807))
	case "lambert_azimuthal_equal_area":
		code = 9820
		errs = append(errs, add(8801, "", "latitude_of_projection_origin", 0, false), add(8802, "", "longitude_of_projection_origin", 0, false), falseOrigin(8806, 8807))
	case "lambert_conformal_conic":
		sp1, sp2, err := cfParallels(attrs)
		if err != nil {
			return nil, err
		}
		if _, two := attrs["standard_parallel"].([]any); two || strings.Contains(fmt.Sprint(attrs["standard_parallel"]), ",") {
			code = 9802
			values = append(values, cfConvParam{code: 8823, value: sp1, unit: "degree"}, cfConvParam{code: 8824, value: sp2, unit: "degree"})
			errs = append(errs, add(8821, "", "latitude_of_projection_origin", 0, false), add(8822, "", "longitude_of_central_meridian", 0, false), falseOrigin(8826, 8827))
		} else {
			code = 9801
			values = append(values, cfConvParam{code: 8801, value: sp1, unit: "degree"}, cfConvParam{code: 8805, value: 1, unit: "unity"})
			errs = append(errs, add(8802, "", "longitude_of_central_meridian", 0, false), falseOrigin(8806, 8807))
		}
	case "lambert_cylindrical_equal_area":
		if _, ok := attrs["scale_factor_at_projection_origin"]; ok {
			return nil, fmt.Errorf("%w: lambert_cylindrical_equal_area with scale_factor_at_projection_origin", errUnsupported)
		}
		code = 9835
		errs = append(errs, add(8823, "", "standard_parallel", 0, false), add(8802, "", "longitude_of_central_meridian", 0, false), falseOrigin(8806, 8807))
	case "mercator":
		if _, ok := attrs["scale_factor_at_projection_origin"]; ok {
			code = 9804
			errs = append(errs, add(8801, "", "standard_parallel", 0, false), add(8805, "", "scale_factor_at_projection_origin", 1, true))
		} else {
			code = 9805
			errs = append(errs, add(8823, "", "standard_parallel", 0, false))
		}
		errs = append(errs, add(8802, "", "longitude_of_projection_origin", 0, false), falseOrigin(8806, 8807))
	case "polar_stereographic":
		if _, ok := attrs["standard_parallel"]; ok {
			code = 9829
			errs = append(errs, add(8832, "", "standard_parallel", 0, true), add(8833, "", "straight_vertical_longitude_from_pole", 0, true))
		} else {
			code = 9810
			errs = append(errs, add(8801, "", "latitude_of_projection_origin", 0, true), add(8802, "", "straight_vertical_longitude_from_pole", 0, true), add(8805, "", "scale_factor_at_projection_origin", 1, false))
		}
		errs = append(errs, falseOrigin(8806, 8807))
	case "sinusoidal":
		name = "Sinusoidal"
		errs = append(errs, add(8802, "", "longitude_of_projection_origin", 0, false), falseOrigin(8806, 8807))
	case "stereographic":
		name = "Stereographic"
		errs = append(errs, add(8801, "", "latitude_of_projection_origin", 0, false), add(8802, "", "longitude_of_projection_origin", 0, false), add(8805, "", "scale_factor_at_projection_origin", 1, false), falseOrigin(8806, 8807))
	case "transverse_mercator":
		code = 9807
		errs = append(errs, add(8801, "", "latitude_of_projection_origin", 0, false), add(8802, "", "longitude_of_central_meridian", 0, false), add(8805, "", "scale_factor_at_central_meridian", 1, false), falseOrigin(8806, 8807))
	default:
		return nil, fmt.Errorf("%w: CF grid mapping %q", errUnsupported, gm)
	}
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	method := map[string]any{"name": name}
	if code != 0 {
		method["id"] = map[string]any{"authority": "EPSG", "code": strconv.Itoa(code)}
	}
	params := make([]any, len(values))
	for i, v := range values {
		params[i] = v.projjson()
	}
	return geodesy.CRSFromPROJJSON(map[string]any{
		"type":       "ProjectedCRS",
		"base_crs":   base,
		"conversion": map[string]any{"method": method, "parameters": params},
	})
}

// A cfConvParam is a parameter of the conversion pyproj builds from a grid
// mapping: its EPSG code (0 if none), name and value, in unit.
type cfConvParam struct {
	code  int
	name  string
	value float64
	unit  string
}

// projjson returns the parameter as PROJJSON.
func (p cfConvParam) projjson() map[string]any {
	m := map[string]any{"name": p.name, "value": p.value, "unit": p.unit}
	if p.code != 0 {
		m["id"] = map[string]any{"authority": "EPSG", "code": strconv.Itoa(p.code)}
	}
	return m
}

// unitOf is the unit of a parameter, by its EPSG code: degrees for
// angles, unity for scale factors, metres otherwise.
func unitOf(epsg int) string {
	switch epsg {
	case 8801, 8802, 8821, 8822, 8823, 8824, 8832, 8833:
		return "degree"
	case 8805:
		return "unity"
	}
	return "metre"
}

// cfNumber reads a numeric CF attribute (a number, or a string Python
// would convert with float()).
func cfNumber(k string, v any) (float64, error) {
	if f, ok := toFloat(v); ok {
		return f, nil
	}
	if s, ok := v.(string); ok {
		if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return f, nil
		}
	}
	return 0, fmt.Errorf("geozarr: CF attribute %s: %v is not a number", k, v)
}

// cfParallels reads standard_parallel: one or two latitudes (a list, or a
// comma-separated string); the second is 0 when absent.
func cfParallels(attrs map[string]any) (float64, float64, error) {
	v, ok := attrs["standard_parallel"]
	if !ok {
		return 0, 0, fmt.Errorf("geozarr: CF grid mapping needs standard_parallel")
	}
	if s, ok := v.(string); ok && strings.Contains(s, ",") {
		var l []any
		for _, part := range strings.Split(s, ",") {
			f, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
			if err != nil {
				return 0, 0, fmt.Errorf("geozarr: invalid standard_parallel %q", s)
			}
			l = append(l, f)
		}
		v = l
	}
	if l, ok := v.([]any); ok {
		if len(l) != 2 {
			return 0, 0, fmt.Errorf("geozarr: standard_parallel %v must have two values", l)
		}
		a, err := cfNumber("standard_parallel", l[0])
		if err != nil {
			return 0, 0, err
		}
		b, err := cfNumber("standard_parallel", l[1])
		return a, b, err
	}
	a, err := cfNumber("standard_parallel", v)
	return a, 0, err
}

// cfGeographic returns the PROJJSON of the geographic CRS of a CF grid
// mapping, as pyproj builds it: its ellipsoid and prime meridian.
func cfGeographic(attrs map[string]any) (map[string]any, error) {
	ell, err := cfEllipsoid(attrs)
	if err != nil {
		return nil, err
	}
	datum := map[string]any{"type": "GeodeticReferenceFrame", "ellipsoid": ell}
	pm, err := cfPrimeMeridian(attrs)
	if err != nil {
		return nil, err
	}
	if pm != nil {
		datum["prime_meridian"] = pm
	}
	return map[string]any{"type": "GeographicCRS", "datum": datum}, nil
}

// cfEllipsoid reads the ellipsoid of a CF grid mapping as pyproj does, as
// a PROJJSON ellipsoid: a known horizontal_datum_name's, else the one
// semi_major_axis, semi_minor_axis, inverse_flattening or earth_radius
// give, else a known reference_ellipsoid_name's, else that of the datum or
// geographic CRS that horizontal_datum_name or geographic_crs_name names in
// PROJ's database, else WGS 84.
func cfEllipsoid(attrs map[string]any) (map[string]any, error) {
	name := func(k string) string {
		if n, _ := attrs[k].(string); n != "undefined" && n != "unknown" {
			return n
		}
		return ""
	}
	if e, ok := cfDatums[normName(name("horizontal_datum_name"))]; ok {
		return namedEllipsoid(e), nil
	}
	e := map[string]any{}
	for cf, pj := range map[string]string{"semi_major_axis": "semi_major_axis", "semi_minor_axis": "semi_minor_axis", "inverse_flattening": "inverse_flattening", "earth_radius": "radius"} {
		if v, ok := attrs[cf]; ok && v != nil {
			f, err := cfNumber(cf, v)
			if err != nil {
				return nil, err
			}
			e[pj] = f
		}
	}
	ell := name("reference_ellipsoid_name")
	if len(e) > 0 {
		// geodesy-go reads the ellipsoid as PROJ does, or refuses it.
		_, err := geodesy.CRSFromPROJJSON(map[string]any{"type": "GeographicCRS", "datum": map[string]any{"ellipsoid": e}})
		if err == nil {
			return e, nil
		}
		if ell == "" {
			return nil, err
		}
	}
	if key, ok := cfEllipsoids[normName(ell)]; ok {
		return namedEllipsoid(key), nil
	}
	meridian := attrs["longitude_of_prime_meridian"] != nil || name("prime_meridian_name") != ""
	named := func(k string) (map[string]any, error) { // nil and nil if the database has no such name
		n := name(k)
		if n == "" {
			return nil, nil
		}
		g := crsNames()[nameKey(n)]
		if g.meridian != "" && !meridian {
			return nil, fmt.Errorf("%w: %s %q, with the prime meridian of %s", errUnsupported, k, n, g.meridian)
		}
		return g.ellipsoid, nil
	}
	if e, err := named("horizontal_datum_name"); e != nil || err != nil {
		return e, err
	}
	if ell != "" {
		return nil, fmt.Errorf("%w: reference_ellipsoid_name %q", errUnsupported, ell)
	}
	if e, err := named("geographic_crs_name"); e != nil || err != nil {
		return e, err
	}
	if crs := name("geographic_crs_name"); crs != "" {
		if c, err := ParseCRS(crs); err == nil && c.IsGeographic() { // a code
			a, rf := c.Ellipsoid()
			return map[string]any{"semi_major_axis": a, "inverse_flattening": rf}, nil
		}
		// pyproj refuses the name if there is no prime meridian to make a
		// datum of. Longitudes and latitudes do not depend on the ellipsoid.
		if gm := attrs["grid_mapping_name"]; !meridian && gm != "latitude_longitude" && gm != "rotated_latitude_longitude" {
			return nil, fmt.Errorf("%w: geographic_crs_name %q", errUnsupported, crs)
		}
	}
	return namedEllipsoid("WGS84"), nil
}

// namedEllipsoid returns the PROJJSON of one of PROJ's ellipsoids, by its
// +ellps name, as PROJ defines it: by its inverse flattening or, if it has
// none, its semi-minor axis.
func namedEllipsoid(name string) map[string]any {
	a, rf, b, _ := geodesy.NamedEllipsoid(name)
	if rf == 0 && b != 0 {
		return map[string]any{"semi_major_axis": a, "semi_minor_axis": b}
	}
	return map[string]any{"semi_major_axis": a, "inverse_flattening": rf}
}

// cfPrimeMeridian reads the prime meridian of a CF grid mapping as pyproj
// does, as PROJJSON, nil for Greenwich: a known horizontal_datum_name's
// (Greenwich), else longitude_of_prime_meridian, else the one
// prime_meridian_name names. geodesy-go refuses CRSs whose prime meridian
// is not Greenwich, and so does this.
func cfPrimeMeridian(attrs map[string]any) (map[string]any, error) {
	if d, ok := attrs["horizontal_datum_name"].(string); ok && d != "" && d != "undefined" && d != "unknown" {
		if _, ok := cfDatums[normName(d)]; ok {
			return nil, nil
		}
	}
	name, _ := attrs["prime_meridian_name"].(string)
	if v, ok := attrs["longitude_of_prime_meridian"]; ok && v != nil {
		lon, err := cfNumber("longitude_of_prime_meridian", v)
		if err != nil {
			return nil, err
		}
		return map[string]any{"name": name, "longitude": lon}, nil
	}
	if name != "" && name != "undefined" && name != "unknown" && normName(name) != "greenwich" {
		return nil, fmt.Errorf("%w: prime meridian %q", errUnsupported, name)
	}
	return nil, nil
}

// normName normalizes a datum, ellipsoid or prime meridian name for
// matching: lower case, runs of other characters as one underscore
// ("WGS 84" -> "wgs_84").
func normName(s string) string {
	var b strings.Builder
	pending := false
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if pending && b.Len() > 0 {
				b.WriteByte('_')
			}
			pending = false
			b.WriteRune(r)
		} else {
			pending = true
		}
	}
	return b.String()
}

// Datum and ellipsoid names (normalized) of the PROJ database that CF
// files commonly carry.
var cfDatums = map[string]string{
	"wgs84": "WGS84", "wgs_1984": "WGS84", "world_geodetic_system_1984": "WGS84", "d_wgs_1984": "WGS84",
	"nad83": "GRS80", "north_american_datum_1983": "GRS80",
	"nad27": "clrk66", "north_american_datum_1927": "clrk66",
	"etrs89": "GRS80", "european_terrestrial_reference_system_1989": "GRS80",
}

var cfEllipsoids = map[string]string{
	"wgs_84": "WGS84", "wgs84": "WGS84", "grs_1980": "GRS80", "grs80": "GRS80",
	"clarke_1866": "clrk66", "airy_1830": "airy", "bessel_1841": "bessel",
	"international_1924": "intl", "wgs_72": "WGS72",
}

// CRS returns the coordinate reference system of the proj convention's
// data: its WKT2 if it has one (which takes precedence, the convention
// says), otherwise its PROJJSON, otherwise its code.
func (p *Proj) CRS() (*CRS, error) {
	switch {
	case p == nil:
		return nil, fmt.Errorf("geozarr: no proj properties")
	case p.WKT2 != "":
		c, err := ParseCRS(p.WKT2)
		if err == nil && c.Code == "" {
			c.Code = p.Code
		}
		return c, err
	case p.PROJJSON != nil:
		c, err := CRSFromPROJJSON(p.PROJJSON)
		if err == nil && c.Code == "" {
			c.Code = p.Code
		}
		return c, err
	}
	return CRSFromCode(p.Code)
}
