package cogsrc

import (
	"context"
	"reflect"
	"slices"
	"testing"

	geotiff "github.com/solomonsealed/geotiff-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// Heights in a vertical CRS have its unit, unless the band has another. What
// rasterio 1.5.2 (GDAL 3.12.2) gives as the units of these files is wanted.
func TestVerticalUnit(t *testing.T) {
	const items = `<GDALMetadata><Item name="UNITTYPE" sample="0" role="unittype">dm</Item></GDALMetadata>` + "\x00"
	utm := []uint16{1024, 0, 1, 1, 1025, 0, 1, 1, 3072, 0, 1, 32633}
	for _, c := range []struct {
		name  string
		bands int
		keys  []uint16 // with those of utm
		items string
		want  any
	}{
		{"metres", 1, []uint16{4096, 0, 1, 5709}, "", "metre"},
		{"US survey feet", 1, []uint16{4096, 0, 1, 6360}, "", "US survey foot"},
		{"feet", 1, []uint16{4096, 0, 1, 8228}, "", "foot"},
		{"a CRS in metres and another unit", 1, []uint16{4096, 0, 1, 5709, 4099, 0, 1, 9003}, "", "metre"},
		{"unit only", 1, []uint16{4099, 0, 1, 9002}, "", "foot"},
		{"datum and unit", 1, []uint16{4098, 0, 1, 5109, 4099, 0, 1, 9003}, "", "US survey foot"},
		{"datum only", 1, []uint16{4098, 0, 1, 5109}, "", "metre"},
		{"user-defined CRS", 1, []uint16{4096, 0, 1, 32767}, "", "metre"},
		{"unknown CRS", 1, []uint16{4096, 0, 1, 12345, 4099, 0, 1, 9003}, "", nil},
		{"no vertical CRS", 1, nil, "", nil},
		{"the band's own unit", 1, []uint16{4096, 0, 1, 5709}, items, "dm"},
		{"two bands", 2, []uint16{4096, 0, 1, 5709}, "", []any{"metre", "metre"}},
		{"two bands, one with a unit", 2, []uint16{4096, 0, 1, 6360}, items, []any{"dm", "US survey foot"}},
	} {
		keys := slices.Concat([]uint16{1, 1, 1, uint16(3 + len(c.keys)/4)}, utm, c.keys)
		tags := map[uint16]any{geotiff.TagGeoKeyDirectory: keys}
		if c.items != "" {
			tags[geotiff.TagGDALMetadata] = c.items
		}
		ctx, st := context.Background(), zarr.NewMemoryStore()
		if err := st.Set(ctx, "a.tif", scaledTIFF(c.bands, tags)); err != nil {
			t.Fatal(err)
		}
		ds, err := Open(ctx, st, "a.tif", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := ds.Variable(DataName).Attributes["units"]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: units %v, want %v", c.name, got, c.want)
		}
	}
}
