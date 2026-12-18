package geozarr

import (
	"strings"
	"testing"
)

// Every built-in code's datum, from its code and from the WKT GDAL writes
// for it, is the one pyproj gives the grid mapping rioxarray writes for it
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
			continue // deprecated: GDAL wrote its replacement (EPSG:2163 as EPSG:9311)
		}
		want := strings.TrimSuffix(c.Datum, " ensemble")
		if d, ok := meta.gridMappingAttrs().Get("horizontal_datum_name"); ok && d != want || c.Datum == "" {
			t.Errorf("%s: datum %q, pyproj %v", code, c.Datum, d)
		}
		if w.Datum != want {
			t.Errorf("%s: datum %q from its WKT, want %q", code, w.Datum, want)
		}
	}
}
