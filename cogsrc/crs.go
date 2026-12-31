package cogsrc

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	geotiff "github.com/solomonsealed/geotiff-go"
	"github.com/solomonsealed/geotiff-go/geokeys"
	geozarr "github.com/solomonsealed/geozarr-go"
	"github.com/solomonsealed/geozarr-go/internal/geoerr"
)

// crsDef is an image's CRS: its definition (an EPSG code, or a PROJ
// string for a user-defined CRS; "" for none), and the CRS geozarr-go
// reads it as, if it does.
type crsDef struct {
	def string
	crs *geozarr.CRS
}

// imageCRS reads the CRS of an image's GeoKeys: its EPSG code, or the PROJ
// string its user-defined keys make. A user-defined CRS cogsrc can't
// translate is an error wrapping geozarr.ErrUnsupported.
func imageCRS(img *geotiff.Image) (crsDef, error) {
	dir := img.GeoKeys()
	if dir == nil {
		return crsDef{}, nil
	}
	if tie, _ := img.Tag(geotiff.TagModelTiepoint); len(tie.Floats()) >= 6 {
		if _, ok := img.Transform(); !ok {
			// Tiepoints that give no transform are ground control points.
			// The CRS is theirs, and GDAL gives none for the pixels.
			return crsDef{}, nil
		}
	}
	if code, ok := img.EPSG(); ok {
		def := "EPSG:" + strconv.Itoa(code)
		c, _ := geozarr.CRSFromCode(def) // nil if not built in: Grid says so
		return crsDef{def: def, crs: c}, nil
	}
	def, err := projString(dir)
	if err != nil || def == "" {
		return crsDef{}, err
	}
	c, _ := geozarr.ParseProjString(def) // nil if not read: Grid says why
	return crsDef{def: def, crs: c}, nil
}

// gridMapping returns spatial_ref's attributes as rioxarray's
// write_transform and write_crs write them: the transform as
// GeoTransform, and the CRS's WKT and CF grid mapping; or, for a CRS
// geozarr-go doesn't write that way, its definition as spatial_ref.
func gridMapping(c crsDef, t geozarr.Affine) (map[string]any, error) {
	spec := &geozarr.DatasetSpec{}
	if err := spec.WriteTransform(t, nil); err != nil {
		return nil, err
	}
	if c.crs != nil {
		err := spec.WriteCRS(c.crs, nil)
		if err == nil {
			return spec.Variable(gridMappingVar).Attrs.Map(), nil
		}
		if !errors.Is(err, geozarr.ErrUnsupported) {
			return nil, err
		}
	}
	attrs := spec.Variable(gridMappingVar).Attrs.Map()
	if c.def != "" {
		attrs["spatial_ref"] = c.def
	}
	return attrs, nil
}

func unsupported(format string, args ...any) error {
	return fmt.Errorf("cogsrc: %w: user-defined CRS: %s", geoerr.Unsupported, fmt.Sprintf(format, args...))
}

// num writes a number for a PROJ string, exactly.
func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// projString translates user-defined GeoKeys into a PROJ string, as
// libgeotiff's GTIFGetProj4Defn does, with parameters read as GDAL reads
// them (GTIFFetchProjParms): each from its key, or the keys GDAL falls
// back to. It translates the projections geozarr-go has, UTM zones given
// by projection code, and the common ellipsoids, datums and units by
// code; anything else is an error. "" means the keys define no CRS.
func projString(dir *geokeys.Directory) (string, error) {
	c := dir.CRS()
	model := c.Model
	if model == 0 {
		switch {
		case c.ProjectedCRS != 0 || c.Projection != 0 || c.Method != 0:
			model = geokeys.ModelProjected
		case c.GeodeticCRS != 0 || c.Datum != 0 || c.Ellipsoid != 0 || c.SemiMajor != 0:
			model = geokeys.ModelGeographic
		default:
			return "", nil
		}
	}
	deg, err := angularUnit(c)
	if err != nil {
		return "", err
	}
	ell, err := ellipsoid(dir, c, deg)
	if err != nil {
		return "", err
	}
	switch model {
	case geokeys.ModelGeographic:
		return "+proj=longlat " + ell, nil
	case geokeys.ModelProjected:
	default:
		return "", unsupported("model type %d", model)
	}
	toMeter, err := linearUnit(c.LinearUnits, c.LinearUnitSize)
	if err != nil {
		return "", err
	}
	p, err := projection(c, deg, toMeter)
	if err != nil {
		return "", err
	}
	s := p + " " + ell
	if toMeter != 1 {
		s += " +to_meter=" + num(toMeter)
	}
	return s, nil
}

// angularUnit returns the conversion of the angular parameters to degrees,
// as GDAL's GTIFAngleToDD converts them.
func angularUnit(c geokeys.CRS) (func(float64) float64, error) {
	switch c.AngularUnits {
	case 0, 9102, 9122: // degree
		return func(v float64) float64 { return v }, nil
	case 9101: // radian
		return func(v float64) float64 { return v * 180 / math.Pi }, nil
	case 9105, 9106: // grad, gon
		return func(v float64) float64 { return v * 180 / 200 }, nil
	case 9103: // arc-minute
		return func(v float64) float64 { return v / 60 }, nil
	case 9104: // arc-second
		return func(v float64) float64 { return v / 3600 }, nil
	case geokeys.UserDefined:
		if size := c.AngularUnitSize; size > 0 { // radians per unit
			return func(v float64) float64 { return v * size * 180 / math.Pi }, nil
		}
	}
	return nil, unsupported("angular unit %d", c.AngularUnits)
}

// linearUnit returns the size of a linear unit in metres, as GDAL gives
// them.
func linearUnit(code int, size float64) (float64, error) {
	switch code {
	case 0, 9001: // metre
		return 1, nil
	case 9002: // foot
		return 0.3048, nil
	case 9003: // US survey foot
		return 0.3048006096012192, nil
	case 9036: // kilometre
		return 1000, nil
	case geokeys.UserDefined:
		if size > 0 {
			return size, nil
		}
	}
	return 0, unsupported("linear unit %d", code)
}

// ellipsoids are common EPSG ellipsoids: semi-major axis and inverse
// flattening.
var ellipsoids = map[int][2]float64{
	7030: {6378137, 298.257223563},       // WGS 84
	7019: {6378137, 298.257222101},       // GRS 1980
	7043: {6378135, 298.26},              // WGS 72
	7008: {6378206.4, 294.9786982138982}, // Clarke 1866
	7022: {6378388, 297},                 // International 1924
	7004: {6377397.155, 299.1528128},     // Bessel 1841
	7001: {6377563.396, 299.3249646},     // Airy 1830
	7024: {6378245, 298.3},               // Krassowsky 1940
}

// datums are common EPSG datums and their ellipsoids.
var datums = map[int]int{
	6326: 7030, // WGS 84
	6269: 7019, // NAD83
	6267: 7008, // NAD27
	6258: 7019, // ETRS89
	6283: 7019, // GDA94
	1168: 7019, // GDA2020
	6322: 7043, // WGS 72
	6230: 7022, // ED50
	6277: 7001, // OSGB36
	6314: 7004, // DHDN
	6284: 7024, // Pulkovo 1942
}

// ellipsoid returns the PROJ parameters of the CRS's ellipsoid, prime
// meridian and TOWGS84: from its geodetic CRS's code, else its ellipsoid's
// or datum's code, else the axes the keys give.
func ellipsoid(dir *geokeys.Directory, c geokeys.CRS, deg func(float64) float64) (string, error) {
	var a, rf float64
	known := func(code int) bool { return code != 0 && code != geokeys.UserDefined }
	switch {
	case known(c.GeodeticCRS):
		g, err := geozarr.CRSFromCode("EPSG:" + strconv.Itoa(c.GeodeticCRS))
		if err != nil {
			return "", fmt.Errorf("cogsrc: the geodetic CRS of a user-defined CRS: %w", err)
		}
		a, rf = g.Ellipsoid()
	case known(c.Ellipsoid) || known(c.Datum):
		code := c.Ellipsoid
		if !known(code) {
			var ok bool
			if code, ok = datums[c.Datum]; !ok {
				return "", unsupported("datum %d", c.Datum)
			}
		}
		e, ok := ellipsoids[code]
		if !ok {
			return "", unsupported("ellipsoid %d", code)
		}
		a, rf = e[0], e[1]
	case c.SemiMajor > 0:
		// Axes are in GeogLinearUnits.
		code, _ := dir.Short(geokeys.GeogLinearUnits)
		size, _ := dir.Double(geokeys.GeogLinearUnitSize)
		u, err := linearUnit(code, size)
		if err != nil {
			return "", err
		}
		a = c.SemiMajor * u
		switch b := c.SemiMinor * u; {
		case c.InvFlat != 0:
			rf = c.InvFlat
		case b > 0 && b != a:
			rf = a / (a - b) // GDAL's OSRCalcInvFlattening
		}
	default:
		return "", unsupported("no ellipsoid")
	}
	s := "+R=" + num(a)
	if rf != 0 {
		s = "+a=" + num(a) + " +rf=" + num(rf)
	}
	switch pm := c.PrimeMeridian; {
	case known(pm) && pm != 8901: // Greenwich
		return "", unsupported("prime meridian %d", pm)
	case c.PrimeMeridianLong != 0:
		s += " +pm=" + num(deg(c.PrimeMeridianLong))
	}
	if len(c.TOWGS84) > 0 {
		parts := make([]string, len(c.TOWGS84))
		for i, v := range c.TOWGS84 {
			parts[i] = num(v)
		}
		s += " +towgs84=" + strings.Join(parts, ",")
	}
	return s, nil
}

// projection returns the PROJ projection and parameters of a projected
// CRS's keys, with angles in degrees and false eastings and northings in
// metres, as PROJ takes them.
func projection(c geokeys.CRS, deg func(float64) float64, toMeter float64) (string, error) {
	if p := c.Projection; p != 0 && p != geokeys.UserDefined {
		switch {
		case p >= 16001 && p <= 16060:
			return fmt.Sprintf("+proj=utm +zone=%d", p-16000), nil
		case p >= 16101 && p <= 16160:
			return fmt.Sprintf("+proj=utm +zone=%d +south", p-16100), nil
		}
		return "", unsupported("projection %d", p)
	}
	get := func(keys ...uint16) (float64, bool) {
		for _, k := range keys {
			if v, ok := c.Parameters[k]; ok {
				return v, true
			}
		}
		return 0, false
	}
	angle := func(keys ...uint16) string {
		v, _ := get(keys...)
		return num(deg(v))
	}
	scale := "1"
	if v, ok := get(geokeys.ProjScaleAtNatOrigin, geokeys.ProjScaleAtCenter); ok {
		scale = num(v)
	}
	fe, _ := get(geokeys.ProjFalseEasting, geokeys.ProjCenterEasting, geokeys.ProjFalseOriginEasting)
	fn, _ := get(geokeys.ProjFalseNorthing, geokeys.ProjCenterNorthing, geokeys.ProjFalseOriginNorthing)
	xy := " +x_0=" + num(fe*toMeter) + " +y_0=" + num(fn*toMeter)
	natLat := angle(geokeys.ProjNatOriginLat, geokeys.ProjFalseOriginLat, geokeys.ProjCenterLat)
	natLong := angle(geokeys.ProjNatOriginLong, geokeys.ProjFalseOriginLong, geokeys.ProjCenterLong)
	falseLat := angle(geokeys.ProjFalseOriginLat, geokeys.ProjNatOriginLat, geokeys.ProjCenterLat)
	falseLong := angle(geokeys.ProjFalseOriginLong, geokeys.ProjNatOriginLong, geokeys.ProjCenterLong)
	centerLat := angle(geokeys.ProjCenterLat, geokeys.ProjNatOriginLat, geokeys.ProjFalseOriginLat)
	centerLong := angle(geokeys.ProjCenterLong, geokeys.ProjNatOriginLong, geokeys.ProjFalseOriginLong)
	sp1, sp2 := angle(geokeys.ProjStdParallel1), angle(geokeys.ProjStdParallel2)

	switch c.Method {
	case 1: // CT_TransverseMercator
		return "+proj=tmerc +lat_0=" + natLat + " +lon_0=" + natLong + " +k=" + scale + xy, nil
	case 27: // CT_TransvMercator_SouthOriented
		return "+proj=tmerc +lat_0=" + natLat + " +lon_0=" + natLong + " +k=" + scale + xy + " +axis=wsu", nil
	case 7: // CT_Mercator: 2SP if it has a standard parallel
		if _, ok := get(geokeys.ProjStdParallel1); ok {
			return "+proj=merc +lat_ts=" + sp1 + " +lon_0=" + natLong + xy, nil
		}
		return "+proj=merc +lon_0=" + natLong + " +k=" + scale + xy, nil
	case 8: // CT_LambertConfConic_2SP
		return "+proj=lcc +lat_0=" + falseLat + " +lon_0=" + falseLong + " +lat_1=" + sp1 + " +lat_2=" + sp2 + xy, nil
	case 9: // CT_LambertConfConic_1SP
		return "+proj=lcc +lat_1=" + natLat + " +lat_0=" + natLat + " +lon_0=" + natLong + " +k_0=" + scale + xy, nil
	case 10: // CT_LambertAzimEqualArea
		return "+proj=laea +lat_0=" + centerLat + " +lon_0=" + centerLong + xy, nil
	case 11: // CT_AlbersEqualArea
		return "+proj=aea +lat_1=" + sp1 + " +lat_2=" + sp2 + " +lat_0=" + natLat + " +lon_0=" + natLong + xy, nil
	case 14: // CT_Stereographic
		return "+proj=stere +lat_0=" + centerLat + " +lon_0=" + centerLong + " +k=" + scale + xy, nil
	case 15: // CT_PolarStereographic
		lat, _ := get(geokeys.ProjNatOriginLat, geokeys.ProjFalseOriginLat, geokeys.ProjCenterLat)
		pole := "90"
		if deg(lat) < 0 {
			pole = "-90"
		}
		lon := angle(geokeys.ProjStraightVertPoleLong, geokeys.ProjNatOriginLong, geokeys.ProjFalseOriginLong, geokeys.ProjCenterLong)
		return "+proj=stere +lat_0=" + pole + " +lat_ts=" + num(deg(lat)) + " +lon_0=" + lon + " +k=" + scale + xy, nil
	case 16: // CT_ObliqueStereographic
		return "+proj=sterea +lat_0=" + natLat + " +lon_0=" + natLong + " +k=" + scale + xy, nil
	case 17: // CT_Equirectangular
		return "+proj=eqc +lat_ts=" + sp1 + " +lat_0=" + centerLat + " +lon_0=" + centerLong + xy, nil
	case 24: // CT_Sinusoidal
		return "+proj=sinu +lon_0=" + centerLong + xy, nil
	case 28: // CT_CylindricalEqualArea
		return "+proj=cea +lat_ts=" + sp1 + " +lon_0=" + natLong + xy, nil
	}
	return "", unsupported("projection method %d", c.Method)
}
