package geozarr_test

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

func readGTX(t *testing.T, path string) *geo.VerticalGrid {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	g, err := geo.ReadGTX(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// A point, its height, and the height PROJ shifts it to (NaN where PROJ
// fails: outside the grid, or in a cell without data).
type vgridCase struct{ lon, lat, z, want float64 }

// Heights PROJ 9.7.1 shifts with the test grids:
//
//	echo "$lon $lat $z" | cct -d 9 +proj=vgridshift +grids=$PWD/testdata/vgrid_regional.gtx +multiplier=1
//
// vgrid_regional.gtx has 9 × 7 nodes from (125°W, 24°N), 0.5° by 0.25°,
// without data at its south-west node (2000 m), at one inner node and at
// the four of its north-east cell (-88.8888). vgrid_global.gtx has 12 × 7
// nodes from (180°E, 90°S), 30° apart, which PROJ moves to 180°W.
var (
	regionalCases = []vgridCase{
		{-124.9, 24.1, 0, -28.654423347},
		{-123.1, 24.8, 10, -19.066455205},
		{-122.75, 24.6, 0, -30.989374638},
		{-121.2, 25.2, 0, -32.009499359},
		{-124.6, 24.05, 0, -27.376904533},
		{-123.37, 25.13, 100, 72.238295657},
		{-121.0001, 25.4999, 0, math.NaN()}, // no data
		{-121.1, 25.4, 0, math.NaN()},
		{-125.1, 24.5, 0, math.NaN()}, // outside
		{-123, 26, 0, math.NaN()},
	}
	globalCases = []vgridCase{
		{-179.9, 0.5, 0, 19.045534331},
		{179.9, -0.5, 0, 18.945534331},
		{175, 45, 0, 23.276716550},
		{-175, -45, 0, 14.276716709},
		{0.1, 89.5, 0, 7.954465666},
		{10, -89.5, 0, -9.503433416},
		{-30.5, 10.2, 0, 1.420705003},
		{200, 10, 0, 19.106866201},
		{-200, 10, 0, 19.106866201},
		{150.3, 60.1, 0, 23.683696308},
	}
)

func checkShift(t *testing.T, label string, s *geo.VerticalShift, cases []vgridCase) {
	t.Helper()
	for _, c := range cases {
		z, err := s.Forward(c.lon, c.lat, c.z)
		switch {
		case math.IsNaN(c.want):
			if !errors.Is(err, geo.ErrOutsideDomain) {
				t.Errorf("%s (%v, %v): %v, %v, want ErrOutsideDomain", label, c.lon, c.lat, z, err)
			}
			continue
		case err != nil:
			t.Errorf("%s (%v, %v): %v", label, c.lon, c.lat, err)
			continue
		case math.Abs(z-c.want) > 1e-9:
			t.Errorf("%s (%v, %v): %.9f, PROJ %.9f", label, c.lon, c.lat, z, c.want)
		}
		// Back again, and the other way with the opposite multiplier, as
		// cct -I +multiplier=-1.
		if back, err := s.Inverse(c.lon, c.lat, z); err != nil || math.Abs(back-c.z) > 1e-9 {
			t.Errorf("%s (%v, %v): back to %v, %v", label, c.lon, c.lat, back, err)
		}
		neg := geo.VerticalShift{Grids: s.Grids, Multiplier: -s.Multiplier}
		if inv, err := neg.Inverse(c.lon, c.lat, c.z); err != nil || math.Abs(inv-c.want) > 1e-9 {
			t.Errorf("%s (%v, %v): inverse of the negative %v, %v", label, c.lon, c.lat, inv, err)
		}
	}
}

func TestVerticalShiftMatchesPROJ(t *testing.T) {
	regional := readGTX(t, "testdata/vgrid_regional.gtx")
	global := readGTX(t, "testdata/vgrid_global.gtx")
	checkShift(t, "regional", &geo.VerticalShift{Grids: []*geo.VerticalGrid{regional}, Multiplier: 1}, regionalCases)
	checkShift(t, "global", &geo.VerticalShift{Grids: []*geo.VerticalGrid{global}, Multiplier: 1}, globalCases)
	// The first grid covering a point applies.
	both := &geo.VerticalShift{Grids: []*geo.VerticalGrid{regional, global}, Multiplier: 1}
	checkShift(t, "both", both, regionalCases[:6])
	checkShift(t, "both", both, globalCases[:2])
	checkBounds(t, global, -180, -90, 150, 90)
}

// EGM96 heights by PROJ 9.7.1, with the grid PROJ's data package
// installs:
//
//	echo "$lon $lat $z" | cct -d 9 +proj=vgridshift +grids=egm96_15.gtx +multiplier=1
func TestEGM96MatchesPROJ(t *testing.T) {
	var path string
	for _, dir := range []string{os.Getenv("PROJ_DATA"), "/usr/share/proj", "/usr/local/share/proj", "/opt/homebrew/share/proj"} {
		if p := filepath.Join(dir, "egm96_15.gtx"); dir != "" {
			if _, err := os.Stat(p); err == nil {
				path = p
				break
			}
		}
	}
	if path == "" {
		t.Skip("egm96_15.gtx (PROJ's data) is not installed")
	}
	g := readGTX(t, path)
	checkShift(t, "egm96_15.gtx", &geo.VerticalShift{Grids: []*geo.VerticalGrid{g}, Multiplier: 1}, []vgridCase{
		{-122.3321, 47.6062, 0, -22.284891609},
		{-104.9903, 39.7392, 1600, 1583.018859574},
		{-77.0369, 38.9072, 0, -33.240646584},
		{-149.9003, 61.2181, 30, 38.332744640},
		{-66.1057, 18.4655, 10, -34.696148052},
		{179.9, -16.5, 0, 53.043659210},
		{-179.95, 51.2, 0, -3.667186146},
		{0, 89.99, 0, 13.618102188},
		{86.925, 27.9881, 8848, 8819.133571057},
		{2.3522, 48.8566, 0, 44.563863568},
	})
}

// gtxValues returns a GTX file's header fields and values.
func gtxValues(t *testing.T, path string) (lat0, lon0, dlat, dlon float64, rows, cols int, values []float32) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f := func(i int) float64 {
		var u uint64
		for _, c := range b[i : i+8] {
			u = u<<8 | uint64(c)
		}
		return math.Float64frombits(u)
	}
	n := func(i int) int { return int(b[i])<<24 | int(b[i+1])<<16 | int(b[i+2])<<8 | int(b[i+3]) }
	lat0, lon0, dlat, dlon, rows, cols = f(0), f(8), f(16), f(24), n(32), n(36)
	for i := 40; i+4 <= len(b); i += 4 {
		values = append(values, math.Float32frombits(uint32(n(i))))
	}
	return
}

// gtxDataset writes a GTX file's grid as a dataset, with rows from the
// north as GeoTIFF stores them and missing data as fill values, and opens
// it.
func gtxDataset(t *testing.T, path string, longitudeOffset float64) *geo.Dataset {
	t.Helper()
	ctx := context.Background()
	lat0, lon0, dlat, dlon, rows, cols, values := gtxValues(t, path)
	if lon0 >= 180 {
		lon0 -= 360
	}
	lon0 += longitudeOffset
	lons := make([]float64, cols)
	for i := range lons {
		lons[i] = lon0 + float64(i)*dlon
	}
	lats := make([]float64, rows)
	north := make([]float32, 0, len(values))
	for j := range lats {
		lats[j] = lat0 + float64(rows-1-j)*dlat
		north = append(north, values[(rows-1-j)*cols:(rows-j)*cols]...)
	}
	for i, v := range north {
		if v == -88.8888 || v > 1000 {
			north[i] = float32(math.NaN())
		}
	}
	x, _ := zarr.FromSlice([]uint64{uint64(cols)}, lons)
	y, _ := zarr.FromSlice([]uint64{uint64(rows)}, lats)
	v, _ := zarr.FromSlice([]uint64{uint64(rows), uint64(cols)}, north)
	spec := &geo.DatasetSpec{Variables: []*geo.VariableSpec{
		{Name: "longitude", Dims: []string{"longitude"}, Data: &geo.Data{Values: x}},
		{Name: "latitude", Dims: []string{"latitude"}, Data: &geo.Data{Values: y}},
		{Name: "geoid", Dims: []string{"latitude", "longitude"}, Data: &geo.Data{Values: v},
			Encoding: map[string]any{"_FillValue": float32(-88.8888)}},
	}}
	wgs84, _ := geo.CRSFromCode("EPSG:4326")
	if err := spec.WriteCRS(wgs84, nil); err != nil {
		t.Fatal(err)
	}
	store := zarr.NewMemoryStore()
	if err := geo.Write(ctx, store, "", spec, nil); err != nil {
		t.Fatal(err)
	}
	ds, err := geo.Open(ctx, geo.StoreSource(store), "")
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// readGrid reads a dataset's geoid variable, in a window if opts says.
func readGrid(t *testing.T, ds *geo.Dataset, opts *geo.VerticalGridOptions) *geo.VerticalShift {
	t.Helper()
	g, err := geo.ReadVerticalGrid(context.Background(), ds, "geoid", opts)
	if err != nil {
		t.Fatal(err)
	}
	return &geo.VerticalShift{Grids: []*geo.VerticalGrid{g}, Multiplier: 1}
}

// A grid read from a dataset interpolates as PROJ does with the same grid
// as a GTX file; windows of it too.
func TestReadVerticalGrid(t *testing.T) {
	regional := gtxDataset(t, "testdata/vgrid_regional.gtx", 0)
	checkShift(t, "dataset", readGrid(t, regional, nil), regionalCases)

	// The nodes around 124.7°W to 122.5°W, 24.4°N to 25.2°N.
	box := &geo.VerticalGridOptions{West: -124.7, South: 24.4, East: -122.5, North: 25.2}
	w := readGrid(t, regional, box)
	checkBounds(t, w.Grids[0], -125, 24.25, -122, 25.25)
	var inside []vgridCase
	for _, c := range regionalCases {
		if c.lon >= box.West && c.lon <= box.East && c.lat >= box.South && c.lat <= box.North {
			inside = append(inside, c)
		}
	}
	if len(inside) != 3 {
		t.Fatalf("%d cases in the window", len(inside))
	}
	checkShift(t, "window", w, inside)
	// Regional grids such as GEOID18 use positive longitudes west of
	// Greenwich. Window selection must recognize both representations,
	// just as interpolation of a loaded grid does.
	positive := gtxDataset(t, "testdata/vgrid_regional.gtx", 360)
	w = readGrid(t, positive, box)
	checkBounds(t, w.Grids[0], 235, 24.25, 238, 25.25)
	checkShift(t, "positive longitude grid", w, inside)
	w = readGrid(t, regional, &geo.VerticalGridOptions{West: 235.3, South: 24.4, East: 237.5, North: 25.2})
	checkBounds(t, w.Grids[0], -125, 24.25, -122, 25.25)
	checkShift(t, "positive longitude window", w, inside)

	// A regional grid spanning the antimeridian only needs the nodes
	// around that part of the grid.
	crossing := gtxDataset(t, "testdata/vgrid_regional.gtx", 302)
	w = readGrid(t, crossing, &geo.VerticalGridOptions{West: 179.1, South: 24.4, East: -179.1, North: 25.2})
	checkBounds(t, w.Grids[0], 179, 24.25, 181, 25.25)
	c := regionalCases[3]
	c.lon += 302 - 360
	checkShift(t, "regional seam", w, []vgridCase{c})
	if _, err := geo.ReadVerticalGrid(context.Background(), regional, "geoid", &geo.VerticalGridOptions{West: 10, South: 10, East: 11, North: 11}); !errors.Is(err, geo.ErrOutsideDomain) {
		t.Errorf("window outside the grid: %v", err)
	}

	// Windows of a global grid: within it, and across its seam, where
	// every column is read.
	global := gtxDataset(t, "testdata/vgrid_global.gtx", 0)
	checkShift(t, "global dataset", readGrid(t, global, nil), globalCases)
	w = readGrid(t, global, &geo.VerticalGridOptions{West: -40, South: 0, East: 5, North: 20})
	checkBounds(t, w.Grids[0], -60, -30, 30, 30)
	checkShift(t, "global window", w, globalCases[6:7])
	for _, tc := range []struct {
		box          geo.VerticalGridOptions
		south, north float64
		cases        []vgridCase
	}{
		{geo.VerticalGridOptions{West: 170, South: -50, East: -170, North: 50}, -60, 60, globalCases[:4]},
		{geo.VerticalGridOptions{West: 175, South: -50, East: 179.9, North: 50}, -60, 60, globalCases[:4]},
		{geo.VerticalGridOptions{West: 140, South: 40, East: 200, North: 70}, 30, 90, globalCases[2:3]},
	} {
		w = readGrid(t, global, &tc.box)
		checkBounds(t, w.Grids[0], -180, tc.south, 150, tc.north)
		checkShift(t, "global seam", w, tc.cases)
	}
}

func checkBounds(t *testing.T, g *geo.VerticalGrid, west, south, east, north float64) {
	t.Helper()
	w, s, e, n := g.Bounds()
	if math.Abs(w-west) > 1e-12 || math.Abs(s-south) > 1e-12 || math.Abs(e-east) > 1e-12 || math.Abs(n-north) > 1e-12 {
		t.Errorf("bounds %v %v %v %v, want %v %v %v %v", w, s, e, n, west, south, east, north)
	}
}

func TestNewVerticalGrid(t *testing.T) {
	// Rows from the north and columns from the east are the same grid.
	a, err := geo.NewVerticalGrid(10, 50, 1, 1, 2, 2, []float32{1, 2, 3, 4})
	if err != nil {
		t.Fatal(err)
	}
	b, err := geo.NewVerticalGrid(11, 51, -1, -1, 2, 2, []float32{4, 3, 2, 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]float64{{10.25, 50.75}, {10, 50}, {11, 51}, {10.5, 50.1}} {
		va, errA := a.Value(p[0], p[1])
		vb, errB := b.Value(p[0], p[1])
		if errA != nil || errB != nil || va != vb {
			t.Errorf("%v: %v %v, %v %v", p, va, errA, vb, errB)
		}
	}
	if v, err := a.Value(10.25, 50.75); err != nil || math.Abs(v-2.75) > 1e-12 {
		t.Errorf("bilinear: %v %v", v, err)
	}
	for _, bad := range []func() (*geo.VerticalGrid, error){
		func() (*geo.VerticalGrid, error) { return geo.NewVerticalGrid(0, 0, 1, 1, 2, 2, []float32{1, 2, 3}) },
		func() (*geo.VerticalGrid, error) { return geo.NewVerticalGrid(0, 0, 0, 1, 2, 2, []float32{1, 2, 3, 4}) },
		func() (*geo.VerticalGrid, error) {
			return geo.NewVerticalGrid(math.NaN(), 0, 1, 1, 2, 2, []float32{1, 2, 3, 4})
		},
	} {
		if _, err := bad(); err == nil {
			t.Error("invalid grid accepted")
		}
	}
	if _, err := geo.ReadGTX(bytes.NewReader(make([]byte, 39))); err == nil {
		t.Error("short GTX header accepted")
	}
}
