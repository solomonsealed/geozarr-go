package geozarr_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"runtime"
	"strings"
	"testing"

	geodesy "github.com/solomonsealed/geodesy-go"
	geo "github.com/solomonsealed/geozarr-go"
)

// The CRS code is geodesy-go's, whose tests cover it. These check, through
// this package's API, that the six defects of its former copy (issue #66,
// geodesy-go issues 2, 3, 5, 7, 8 and 9) stay fixed, with PROJ 9.7.1's
// answers.

// +es and +e give the ellipsoid's shape (geodesy-go#2): they were ignored,
// putting the point 30 km north of PROJ's.
//
//	echo "10 45" | proj -f %.6f +proj=merc +a=6378137 +es=0.0066943799901413165
func TestProjStringEccentricity(t *testing.T) {
	for _, def := range []string{
		"+proj=merc +a=6378137 +es=0.0066943799901413165",
		"+proj=merc +a=6378137 +e=0.0818191908426215",
	} {
		c, err := geo.ParseProjString(def)
		if err != nil {
			t.Errorf("%s: %v", def, err)
			continue
		}
		if x, y, err := c.Forward(10, 45); err != nil || math.Hypot(x-1113194.907933, y-5591295.918553) > 1e-6 {
			t.Errorf("%s: Forward(10, 45) = (%.6f, %.6f, %v), PROJ (1113194.907933, 5591295.918553)", def, x, y, err)
		}
	}
}

// A DMS value of minus zero degrees keeps its sign (geodesy-go#5).
//
//	echo "0 0" | proj -f %.6f +proj=tmerc +lat_0=0 +lon_0=$v +k=1 +x_0=0 +y_0=0 +ellps=GRS80
func TestProjStringDMSSign(t *testing.T) {
	for _, tc := range []struct {
		v       string
		lon0, x float64
	}{
		{"-0d30'", -0.5, 55660.456627},
		{`-0d0'30"`, -1. / 120, 927.662427},
	} {
		c, err := geo.ParseProjString("+proj=tmerc +lat_0=0 +lon_0=" + tc.v + " +k=1 +x_0=0 +y_0=0 +ellps=GRS80")
		if err != nil {
			t.Errorf("+lon_0=%s: %v", tc.v, err)
			continue
		}
		_, p := c.Projection()
		x, y, err := c.Forward(0, 0)
		if p["lon_0"] != tc.lon0 || err != nil || math.Abs(x-tc.x) > 1e-6 || y != 0 {
			t.Errorf("+lon_0=%s: lon_0 %v, Forward(0, 0) = (%.6f, %v, %v), want %v and PROJ's (%.6f, 0)", tc.v, p["lon_0"], x, y, err, tc.lon0, tc.x)
		}
	}
}

// A CRS whose prime meridian is not Greenwich is refused in every form
// (geodesy-go#3), CF grid mappings included: its longitudes were taken as
// Greenwich's, putting Paris 171.6 km from PROJ's answer in EPSG:27572.
// pyproj's CRS.from_cf takes the prime meridian from
// longitude_of_prime_meridian, else from prime_meridian_name, unless
// horizontal_datum_name names a datum it knows.
//
//	projinfo -o $form -q --single-line EPSG:27572 # or EPSG:4801
func TestPrimeMeridianRefused(t *testing.T) {
	for _, def := range []string{
		`PROJCS["NTF (Paris) / Lambert zone II",GEOGCS["NTF (Paris)",DATUM["Nouvelle_Triangulation_Francaise_Paris",SPHEROID["Clarke 1880 (IGN)",6378249.2,293.466021293627,AUTHORITY["EPSG","7011"]],AUTHORITY["EPSG","6807"]],PRIMEM["Paris",2.33722917,AUTHORITY["EPSG","8903"]],UNIT["grad",0.0157079632679489,AUTHORITY["EPSG","9105"]],AUTHORITY["EPSG","4807"]],PROJECTION["Lambert_Conformal_Conic_1SP"],PARAMETER["latitude_of_origin",52],PARAMETER["central_meridian",0],PARAMETER["scale_factor",0.99987742],PARAMETER["false_easting",600000],PARAMETER["false_northing",2200000],UNIT["metre",1,AUTHORITY["EPSG","9001"]],AXIS["Easting",EAST],AXIS["Northing",NORTH],AUTHORITY["EPSG","27572"]]`,
		`GEOGCRS["CH1903 (Bern)",DATUM["CH1903 (Bern)",ELLIPSOID["Bessel 1841",6377397.155,299.1528128,LENGTHUNIT["metre",1]]],PRIMEM["Bern",7.43958333333333,ANGLEUNIT["degree",0.0174532925199433]],CS[ellipsoidal,2],AXIS["geodetic latitude (Lat)",north,ORDER[1],ANGLEUNIT["degree",0.0174532925199433]],AXIS["geodetic longitude (Lon)",east,ORDER[2],ANGLEUNIT["degree",0.0174532925199433]],ID["EPSG",4801]]`,
		`{"type":"GeographicCRS","name":"CH1903 (Bern)","datum":{"type":"GeodeticReferenceFrame","name":"CH1903 (Bern)","ellipsoid":{"name":"Bessel 1841","semi_major_axis":6377397.155,"inverse_flattening":299.1528128},"prime_meridian":{"name":"Bern","longitude":7.43958333333333}},"coordinate_system":{"subtype":"ellipsoidal","axis":[{"name":"Geodetic latitude","abbreviation":"Lat","direction":"north","unit":"degree"},{"name":"Geodetic longitude","abbreviation":"Lon","direction":"east","unit":"degree"}]},"id":{"authority":"EPSG","code":4801}}`,
	} {
		if c, err := geo.ParseCRS(def); !errors.Is(err, geo.ErrUnsupported) || !strings.Contains(err.Error(), "prime meridian") {
			t.Errorf("%.40s: %v, %v, want ErrUnsupported for the prime meridian", def, c, err)
		}
	}

	tmerc := func(more map[string]any) map[string]any {
		m := map[string]any{
			"grid_mapping_name": "transverse_mercator", "latitude_of_projection_origin": 0.0,
			"longitude_of_central_meridian": 3.0, "scale_factor_at_central_meridian": 0.9996,
			"false_easting": 500000.0, "semi_major_axis": 6378137.0, "inverse_flattening": 298.257223563,
		}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	for _, tc := range []struct {
		attrs   map[string]any
		refused bool
	}{
		{tmerc(map[string]any{"longitude_of_prime_meridian": 2.33722917, "prime_meridian_name": "Paris"}), true},
		{tmerc(map[string]any{"longitude_of_prime_meridian": "2.33722917"}), true},
		{tmerc(map[string]any{"prime_meridian_name": "Paris"}), true},
		{map[string]any{"grid_mapping_name": "latitude_longitude", "longitude_of_prime_meridian": 7.43958333333333}, true},
		{tmerc(map[string]any{"longitude_of_prime_meridian": 0.0, "prime_meridian_name": "Greenwich"}), false},
		{tmerc(map[string]any{"prime_meridian_name": "Greenwich"}), false},
		{tmerc(map[string]any{"prime_meridian_name": "unknown"}), false},
		// pyproj takes WGS 84's datum, and its prime meridian, by name.
		{tmerc(map[string]any{"horizontal_datum_name": "WGS84", "longitude_of_prime_meridian": 2.33722917}), false},
	} {
		c, err := geo.CRSFromCF(tc.attrs)
		if refused := errors.Is(err, geo.ErrUnsupported) && strings.Contains(err.Error(), "prime meridian"); refused != tc.refused {
			t.Errorf("CRSFromCF(%v): %v, %v, want it refused: %v", tc.attrs, c, err, tc.refused)
			continue
		}
		if tc.refused {
			continue
		}
		// PROJ's answer for Greenwich:
		//
		//	echo "5 45" | proj -f %.6f +proj=tmerc +lon_0=3 +k=0.9996 +x_0=500000 +ellps=WGS84
		if x, y, err := c.Forward(5, 45); err != nil || math.Hypot(x-657630.640730, y-4984896.171272) > 1e-6 {
			t.Errorf("CRSFromCF(%v): Forward(5, 45) = (%.6f, %.6f, %v)", tc.attrs, x, y, err)
		}
	}
}

// Invalid JSON is rejected in time and memory linear in its size
// (geodesy-go#7): the scan for Python's NaN and Infinity tokens copied the
// rest of the document at every byte, so 200 kB of invalid PROJJSON took
// 3.2 s, and 100 kB of an invalid zarr.json allocated 5 GB in
// ValidateNode, which shares that scan. The bound is 32 bytes a byte.
func TestInvalidJSONLinear(t *testing.T) {
	for _, doc := range []string{
		"{" + strings.Repeat("x", 50_000),
		`{"a":` + strings.Repeat(`"\"",NaN,`, 5_000),
	} {
		for name, read := range map[string]func() error{
			"ParseCRS": func() error {
				_, err := geo.ParseCRS(doc)
				return err
			},
			"ValidateNode": func() error { return geo.ProjConvention.ValidateNode([]byte(doc), "") },
		} {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			err := read()
			runtime.ReadMemStats(&after)
			if err == nil {
				t.Errorf("%s(%.20q...) accepted invalid JSON", name, doc)
			}
			if n := after.TotalAlloc - before.TotalAlloc; n > 32*uint64(len(doc)) {
				t.Errorf("%s of %d bytes of invalid JSON allocated %d bytes, more than 32 a byte", name, len(doc), n)
			}
		}
	}
}

// WKT and PROJJSON nested deeper than 64 levels are refused
// (geodesy-go#8): the WKT parser recursed without a limit, and 200 000
// levels overflowed a 64 MiB stack, which Go cannot recover from.
func TestNestingLimit(t *testing.T) {
	for _, tc := range []struct {
		name, def string
		refused   bool
	}{
		{"WKT at the limit", strings.Repeat("A[", 64) + "1" + strings.Repeat("]", 64), false},
		{"WKT past the limit", strings.Repeat("A[", 65) + "1" + strings.Repeat("]", 65), true},
		{"WKT nested 100 000 levels, unterminated", strings.Repeat("A[", 100_000), true},
		{"PROJJSON past the limit", strings.Repeat(`{"type":"BoundCRS","source_crs":`, 64) + `{"type":"GeographicCRS"}` + strings.Repeat("}", 64), true},
	} {
		_, err := geo.ParseCRS(tc.def)
		if refused := err != nil && strings.Contains(err.Error(), "nested deeper than 64 levels"); refused != tc.refused {
			t.Errorf("%s: ParseCRS error %v, want it refused for nesting: %v", tc.name, err, tc.refused)
		}
	}
}

// A GTX file shorter than its header claims fails having allocated in
// proportion to what it holds (geodesy-go#9): 40 bytes claiming 8192 ×
// 8192 nodes allocated 512 MiB. The claim here is 4096 × 4096, so that the
// test costs 128 MiB, not 512, if the defect returns.
func TestReadGTXTruncated(t *testing.T) {
	var file bytes.Buffer
	binary.Write(&file, binary.BigEndian, struct {
		Lat0, Lon0, DLat, DLon float64
		Rows, Cols             int32
	}{0, 0, 1e-3, 1e-3, 4096, 4096})
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := geo.ReadGTX(&file)
	runtime.ReadMemStats(&after)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("err = %v, want io.ErrUnexpectedEOF", err)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
		t.Errorf("40 bytes of GTX claiming 4096 × 4096 nodes: allocated %d bytes", n)
	}
}

// geozarr-go's errors and types are geodesy-go's.
func TestGeodesyAliases(t *testing.T) {
	_, err := geo.ParseProjString("+proj=nonesuch")
	if !errors.Is(err, geo.ErrUnsupported) {
		t.Errorf("unknown projection: %v, want ErrUnsupported", err)
	}
	c, err := geo.CRSFromCode("EPSG:32633")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Forward(15, 91); !errors.Is(err, geo.ErrOutsideDomain) {
		t.Errorf("Forward(15, 91) = %v, want ErrOutsideDomain", err)
	}
	if c.Builtin() != "EPSG:32633" {
		t.Errorf("Builtin() = %q", c.Builtin())
	}
}

func TestOwnedErrorPrefixes(t *testing.T) {
	_, err := geo.NewIndex("time", &geo.Data{})
	if !errors.Is(err, geo.ErrUnsupported) || !errors.Is(err, geodesy.ErrUnsupported) || err.Error() != "geozarr: unsupported: indexing cftime dates" {
		t.Errorf("GeoZarr's unsupported index: %v", err)
	}
	// Parsing uses the geodesy implementation. Preserve its error and identity.
	const def = "+proj=nonesuch"
	_, dependencyErr := geodesy.ParseProjString(def)
	_, err = geo.ParseProjString(def)
	if !errors.Is(err, geo.ErrUnsupported) || !errors.Is(err, geodesy.ErrUnsupported) || err.Error() != dependencyErr.Error() || !strings.HasPrefix(err.Error(), "geodesy:") {
		t.Errorf("dependency error: %v, want %v", err, dependencyErr)
	}
}
