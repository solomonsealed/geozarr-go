package geozarr

import (
	"runtime"
	"testing"
	"time"
)

// WriteCRS writes a CRS from CRSFromCF with its grid mapping, after a
// garbage collection too, but not a copy of it, whose grid mapping
// CRSFromCF does not know.
func TestWriteCRSFromCF(t *testing.T) {
	c, err := CRSFromCF(map[string]any{"grid_mapping_name": "transverse_mercator", "longitude_of_central_meridian": 15.0, "scale_factor_at_central_meridian": 0.9996, "false_easting": 500000.0})
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	_, attrs, err := rioxarrayAttrs(c)
	if err != nil {
		t.Fatal(err)
	}
	if gm, _ := attrs.Get("grid_mapping_name"); gm != "transverse_mercator" {
		t.Errorf("grid_mapping_name %v in %v", gm, attrs)
	}
	cp := *c
	if _, _, err := rioxarrayAttrs(&cp); err == nil {
		t.Error("a copy of a CRS from CRSFromCF written")
	}
	runtime.KeepAlive(c)
}

// CRSFromCF's record of the grid mapping a CRS came from goes with the CRS.
func TestCFMadeForgotten(t *testing.T) {
	count := func() int {
		n := 0
		cfMade.Range(func(_, _ any) bool { n++; return true })
		return n
	}
	before := count()
	for range 100 {
		if _, err := CRSFromCF(map[string]any{"grid_mapping_name": "latitude_longitude"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(); n < before+100 {
		t.Fatalf("%d CRSs recorded, want %d", n-before, 100)
	}
	// Cleanups run after a collection, on a goroutine of their own.
	for range 200 {
		runtime.GC()
		if count() <= before {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("%d CRSs from CRSFromCF still recorded after they were collected", count()-before)
}
