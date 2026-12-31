package geozarr

import (
	"errors"
	"math"
	"testing"
)

// A CF grid mapping can name its datum or its geographic CRS without giving
// the ellipsoid. It is that of the named one, not of WGS 84: 10°E 60°N in UTM
// zone 32N is up to 700 m away. The ellipsoids and coordinates are pyproj
// 3.8.0's (CRS.from_cf), but where a case says otherwise.
func TestCFNames(t *testing.T) {
	const datum, crs, ell = "horizontal_datum_name", "geographic_crs_name", "reference_ellipsoid_name"
	wgs84 := [4]float64{6378137, 298.257223563, 555776.2668, 6651832.7354}
	grs80 := [4]float64{6378137, 298.257222101, 555776.2668, 6651832.7355}
	intl := [4]float64{6378388, 297, 555779.0565, 6651988.2711}
	bessel := [4]float64{6377397.155, 299.1528128, 555769.3763, 6651136.2632}
	airy := [4]float64{6377563.396, 299.3249646, 555770.7495, 6651324.0284}
	clarke := [4]float64{6378206.4, 294.9786982138982, 555778.4352, 6651626.1876}
	krass := [4]float64{6378245, 298.3, 555777.1911, 6651948.9686}
	refused := [4]float64{}
	for _, c := range []struct {
		attrs []any
		want  [4]float64
	}{
		{[]any{datum, "European Datum 1950"}, intl},
		{[]any{datum, "Amersfoort"}, bessel},
		{[]any{datum, "Pulkovo 1942"}, krass},
		{[]any{datum, "D_European_1950"}, intl},
		{[]any{datum, "ITRF2014"}, grs80},
		{[]any{datum, "World Geodetic System 1984 (G1762)"}, wgs84},
		{[]any{crs, "NAD27"}, clarke},
		{[]any{crs, "OSGB36"}, airy},
		{[]any{crs, "GCS_European_1950"}, intl},
		{[]any{crs, "WGS 1984"}, wgs84},
		{[]any{crs, "EPSG:4267"}, clarke},
		{[]any{datum, "Amersfoort", crs, "unknown"}, bessel},
		{[]any{datum, "undefined", crs, "NAD27"}, clarke},
		{[]any{datum, "Pulkovo 1942", ell, "Krassowsky 1940"}, krass},
		// pyproj does not know this spelling, and takes WGS 84.
		{[]any{datum, "european_datum-1950"}, intl},
		// Nor does it look at the name here.
		{[]any{crs, "NAD27", "longitude_of_prime_meridian", 0.0}, clarke},
		// Neither knows the datum, which can be another name for WGS 84.
		{[]any{datum, "World Geodetic Survey 1984"}, wgs84},
		{[]any{datum, "unknown"}, wgs84},
		// The ellipsoid's own parameters and name come first, as before.
		{[]any{datum, "European Datum 1950", "semi_major_axis", 6378137.0, "inverse_flattening", 298.257222101}, grs80},
		{[]any{crs, "NAD27", ell, "Airy 1830"}, airy},
		{[]any{crs, "no such CRS"}, refused},
		{[]any{crs, "no such CRS", "longitude_of_prime_meridian", 0.0}, wgs84},
		{[]any{ell, "no such ellipsoid"}, refused},
		// pyproj knows this ellipsoid.
		{[]any{crs, "Pulkovo 1942", ell, "Krassowsky 1940"}, refused},
		// Longitudes from Paris, which would be 2.3° off.
		{[]any{datum, "Nouvelle Triangulation Francaise (Paris)"}, refused},
		{[]any{crs, "NTF (Paris)"}, refused},
		{[]any{crs, "NTF (Paris)", "prime_meridian_name", "Greenwich"}, [4]float64{6378249.2, 293.4660212936269, 555779.5418, 6651540.0261}},
	} {
		attrs := NewAttrs("grid_mapping_name", "transverse_mercator", "longitude_of_central_meridian", 9.0, "scale_factor_at_central_meridian", 0.9996, "false_easting", 500000.0)
		attrs = append(attrs, NewAttrs(c.attrs...)...)
		got, err := CRSFromCF(attrs.Map())
		if c.want == refused || err != nil {
			if !errors.Is(err, ErrUnsupported) || c.want != refused {
				t.Errorf("%v: %v, %v; want %v", c.attrs, got, err, c.want)
			}
			continue
		}
		a, rf := got.Ellipsoid()
		x, y, err := got.Forward(10, 60)
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(a-c.want[0]) > 1e-3 || math.Abs(rf-c.want[1]) > 1e-6 || math.Hypot(x-c.want[2], y-c.want[3]) > 1e-3 {
			t.Errorf("%v: ellipsoid %v, 1/%v, 10°E 60°N at %.4f, %.4f; want %v", c.attrs, a, rf, x, y, c.want)
		}
	}
}

// Longitudes and latitudes do not depend on the ellipsoid, so a grid mapping
// that has nothing else keeps reading with a name that nobody knows.
func TestCFNamesOfDegrees(t *testing.T) {
	pole := NewAttrs("grid_mapping_name", "rotated_latitude_longitude", "grid_north_pole_latitude", 30.0, "grid_north_pole_longitude", 10.0)
	for _, attrs := range []Attrs{NewAttrs("grid_mapping_name", "latitude_longitude"), pole} {
		for name, want := range map[string]float64{"no such CRS": 6378137, "OSGB36": 6377563.396} {
			c, err := CRSFromCF(append(attrs.Clone(), Attr{"geographic_crs_name", name}).Map())
			if err != nil {
				t.Errorf("%s, %v: %v", name, attrs, err)
			} else if a, _ := c.Ellipsoid(); a != want {
				t.Errorf("%s, %v: semi-major axis %v, want %v", name, attrs, a, want)
			}
		}
		if c, err := CRSFromCF(append(attrs.Clone(), Attr{"geographic_crs_name", "NTF (Paris)"}).Map()); !errors.Is(err, ErrUnsupported) {
			t.Errorf("longitudes from Paris: %v, %v", c, err)
		}
	}
}

// The names of the table are spelled as nameKey spells what it looks up.
func TestCRSNameKeys(t *testing.T) {
	names := crsNames()
	if len(names) < 2900 {
		t.Errorf("%d names", len(names))
	}
	for name := range names {
		if nameKey(name) != name {
			t.Errorf("%q is spelled %q", name, nameKey(name))
		}
	}
	for name, want := range map[string]string{"D_North_American_1927": "northamerican27", "WGS 1984": "wgs84", "1984": "1984", "ETRS89/01/2005": "etrs89012005", "": ""} {
		if got := nameKey(name); got != want {
			t.Errorf("nameKey(%q) = %q, want %q", name, got, want)
		}
	}
}
