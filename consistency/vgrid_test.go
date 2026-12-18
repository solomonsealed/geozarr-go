package consistency

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	"github.com/solomonsealed/geozarr-go/cogsrc"
	zarr "github.com/solomonsealed/zarr-go"
)

// TestPublicVerticalGrids compares bounded windows of the original PROJ
// GeoTIFF grids with pyproj's vgridshift operation. The files are supplied
// locally so both readers use the same grids without downloading data in CI.
func TestPublicVerticalGrids(t *testing.T) {
	dir := os.Getenv("GEOZARR_GEOID_DIR")
	if dir == "" || os.Getenv("GEOZARR_PYTHON") == "" || *record {
		t.Skip("set GEOZARR_GEOID_DIR in a live run to compare the PROJ GeoTIFF grids")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	o := pythonOracle(t)
	// GEOID18 has the geographic GeoKey EPSG:6318, which is outside
	// geozarr's built-in CRS table. Read its definition from PROJ.
	var defs pyDefs
	if err := o.call("crs_definitions", map[string]any{"crs": "EPSG:6318"}, &defs); err != nil {
		t.Fatal(err)
	}
	if defs.WKT2_2019 == nil {
		t.Fatal("no NAD83(2011) definition")
	}
	geo.RegisterCRS("EPSG:6318", *defs.WKT2_2019)

	us := [][2]float64{{-122.3321, 47.6062}, {-104.9903, 39.7392}, {-77.0369, 38.9072}, {-78, 38.036}}
	for _, tc := range []struct {
		file  string
		datum string
		sites [][2]float64
	}{
		{"us_noaa_g2018u0.tif", "NAD83 (National Spatial Reference System 2011)", us},
		// WKT1 writes the horizontal EPSG:4326 datum without "ensemble".
		{"us_nga_egm08_25.tif", "World Geodetic System 1984", append(us, [2]float64{86.925, 27.9881}, [2]float64{179.99, -16.5})},
	} {
		t.Run(tc.file, func(t *testing.T) {
			ctx := t.Context()
			ds, err := cogsrc.Open(ctx, zarr.NewLocalStoreReadOnly(dir), tc.file, nil)
			if err != nil {
				t.Fatal(err)
			}
			g, err := ds.Grid(ctx, cogsrc.DataName)
			if err != nil {
				t.Fatal(err)
			}
			crs, err := g.CRS()
			if err != nil || crs == nil {
				t.Fatalf("grid CRS: %v (%v)", crs, err)
			}
			if crs.Datum != tc.datum {
				t.Fatalf("grid CRS %s datum %q, want %q", crs.Code, crs.Datum, tc.datum)
			}
			var maxError float64
			var projVersion string
			for _, site := range tc.sites {
				lon, lat := site[0], site[1]
				grid, err := geo.ReadVerticalGrid(ctx, ds, cogsrc.DataName, &geo.VerticalGridOptions{
					West: lon - 0.02, East: lon + 0.02, South: lat - 0.02, North: lat + 0.02,
				})
				if err != nil {
					t.Fatalf("grid near (%v, %v): %v", lon, lat, err)
				}
				west, south, east, north := grid.Bounds()
				// Across a global grid's seam all columns are needed,
				// but the latitude range must still be bounded.
				if north-south > 0.2 || math.Abs(lon) < 179.95 && east-west > 0.2 {
					t.Fatalf("unbounded read near (%v, %v): %v %v %v %v", lon, lat, west, south, east, north)
				}
				points := [][3]float64{{lon, lat, 100}, {lon + 0.0078, lat - 0.0062, 151.2}, {lon - 0.0023, lat + 0.0041, 0}}
				var py struct {
					Forward, Inverse []float64
					PROJ             string
				}
				req := map[string]any{"path": filepath.Join(dir, tc.file), "points": points}
				if err := o.call("vertical_grid_shift", req, &py); err != nil {
					t.Fatal(err)
				}
				if len(py.Forward) != len(points) || len(py.Inverse) != len(points) {
					t.Fatal("wrong number of results from PROJ")
				}
				projVersion = py.PROJ
				s := &geo.VerticalShift{Grids: []*geo.VerticalGrid{grid}, Multiplier: 1}
				for i, p := range points {
					forward, err := s.Forward(p[0], p[1], p[2])
					if err != nil {
						t.Fatal(err)
					}
					inverse, err := s.Inverse(p[0], p[1], p[2])
					if err != nil {
						t.Fatal(err)
					}
					delta := math.Max(math.Abs(forward-py.Forward[i]), math.Abs(inverse-py.Inverse[i]))
					if !(delta <= 1e-6) {
						t.Errorf("point %v: shift error %.10g m relative to PROJ %s", p, delta, py.PROJ)
					}
					maxError = max(maxError, delta)
				}
			}
			t.Logf("%d bounded windows, %d forward and inverse points, max error %.10g m against PROJ %s", len(tc.sites), len(tc.sites)*3, maxError, projVersion)
		})
	}
}
