package geozarr

import (
	"math"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// The first WriteCRS of a process decodes the metadata of its code, and not
// that of the hundreds of others. Other tests may have used some, so this one
// runs again in a process of its own.
func TestFirstCRSMetadata(t *testing.T) {
	const alone = "GEOZARR_TEST_FIRST_CRS"
	if os.Getenv(alone) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestFirstCRSMetadata$")
		cmd.Env = append(os.Environ(), alone+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%v: %s", err, out)
		}
		return
	}
	c, err := CRSFromCode("EPSG:32633")
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := (&DatasetSpec{}).WriteCRS(c, nil); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if n := after.Mallocs - before.Mallocs; n > 2000 {
		t.Errorf("%d allocations to write one CRS", n)
	}
}

// Every built-in code's datum, from its code and from the WKT WriteCRS
// stores for it, is the one pyproj gives the grid mapping of that WKT
// (crs_meta.json.gz's horizontal_datum_name, which omits " ensemble").
func TestBuiltinCRSDatums(t *testing.T) {
	for _, code := range KnownCodes() {
		c, err := CRSFromCode(code)
		if err != nil {
			t.Fatal(err)
		}
		meta, ok := metaOf(code)
		if !ok {
			t.Fatalf("%s: no metadata", code)
		}
		w, err := ParseWKT(meta.WKT)
		if err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		if w.Code != code && code[:4] == "EPSG" {
			t.Errorf("%s: the WKT is of %q", code, w.Code)
		}
		want := strings.TrimSuffix(c.Datum, " ensemble")
		if d, ok := meta.gridMappingAttrs().Get("horizontal_datum_name"); ok && d != want || c.Datum == "" {
			t.Errorf("%s: datum %q, pyproj %v", code, c.Datum, d)
		}
		if strings.TrimSuffix(w.Datum, " ensemble") != want {
			t.Errorf("%s: datum %q from its WKT, want %q", code, w.Datum, want)
		}
	}
}

// What WriteCRS stores for a built-in code gives the coordinates of the code.
// GDAL's text does not for seven of them, such as EPSG:3454, which it replaces
// with EPSG:4457, 169 km away.
func TestStoredCRSPlace(t *testing.T) {
	for _, code := range KnownCodes() {
		c, err := CRSFromCode(code)
		if err != nil {
			t.Fatal(err)
		}
		ds := &DatasetSpec{}
		if err := ds.WriteCRS(c, nil); err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		stored, err := CRSFromCF(ds.Variable("spatial_ref").Attrs.Map())
		if err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		points, worst := 0, 0.0
		for lon := -180.0; lon < 180; lon += 10 {
			for lat := -88.0; lat < 90; lat += 8 {
				x, y, err := c.Forward(lon, lat)
				if err != nil || math.Hypot(x, y) > 1e7 {
					continue // where a projection runs off to infinity, digits of the text count
				}
				points++
				x1, y1, err := stored.Forward(lon, lat)
				if err != nil {
					t.Fatalf("%s: (%v, %v) in the stored CRS: %v", code, lon, lat, err)
				}
				worst = max(worst, math.Hypot(x1-x, y1-y))
			}
		}
		if points == 0 || worst > 1e-3 {
			t.Errorf("%s: %d points are up to %.3f apart in the stored CRS", code, points, worst)
		}
	}
}
