package geozarr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	zarr "github.com/solomonsealed/zarr-go"
)

// exampleStore writes a group with the attributes of a convention example
// (consistency/testdata/examples), and a 4×4 float32 array named name with
// dimensions dims in each of groups.
func exampleStore(t *testing.T, example string, groups []string, name string, dims []string) Source {
	t.Helper()
	ctx := context.Background()
	b, err := os.ReadFile("consistency/testdata/examples/" + example)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Attributes map[string]any `json:"attributes"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	store := zarr.NewMemoryStore()
	if _, err := zarr.CreateGroup(ctx, store, "", zarr.GroupSpec{Attributes: doc.Attributes}, nil); err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if _, err := zarr.CreateGroup(ctx, store, g, zarr.GroupSpec{}, nil); err != nil {
			t.Fatal(err)
		}
		spec := zarr.ArraySpec{Shape: []uint64{4, 4}, DataType: "float32", DimensionNames: dims}
		if _, err := zarr.CreateArray(ctx, store, g+"/"+name, spec, nil); err != nil {
			t.Fatal(err)
		}
	}
	return StoreSource(store)
}

func TestMultiscalesLevels(t *testing.T) {
	ctx := context.Background()
	levels := []string{"r10m", "r20m", "r60m", "r120m", "r360m", "r720m"}
	src := exampleStore(t, "multiscales-sentinel-2-multiresolution.json", levels, "b02", []string{"Y", "X"})
	ds, err := Open(ctx, src, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := ds.Multiscales()
	if err != nil || m == nil {
		t.Fatalf("Multiscales: %v, %v", m, err)
	}
	for _, c := range []struct {
		res  float64
		want string
	}{{5, "r10m"}, {10, "r10m"}, {19.99, "r10m"}, {20, "r20m"}, {25, "r20m"}, {60, "r60m"}, {100, "r60m"}, {500, "r360m"}, {1e6, "r720m"}} {
		l, err := m.LevelFor(c.res)
		if err != nil || l.Asset != c.want {
			t.Errorf("LevelFor(%v) = %v, %v; want %s", c.res, l, err, c.want)
		}
	}

	l, _ := m.LevelFor(60)
	level, err := ds.OpenLevel(ctx, *l)
	if err != nil {
		t.Fatal(err)
	}
	g, err := level.Grid(ctx, "b02")
	if err != nil {
		t.Fatal(err)
	}
	if g.XDim != "X" || g.YDim != "Y" || g.Width != 4 || g.Height != 4 {
		t.Errorf("grid dims %s %s %dx%d", g.YDim, g.XDim, g.Height, g.Width)
	}
	crs, err := g.CRS()
	if err != nil || crs == nil || crs.Code != "EPSG:32633" {
		t.Errorf("grid CRS %v, %v", crs, err)
	}
	if g.Stored == nil || *g.Stored != (Affine{60, 0, 500000, 0, -60, 5000000}) {
		t.Errorf("grid transform %v", g.Stored)
	}
	tr, err := g.Transform(true)
	if err != nil || tr != *g.Stored {
		t.Errorf("Transform = %v, %v", tr, err)
	}
	w, err := g.ClipBox(500000, 4999800, 500120, 5000000, nil)
	if err != nil || w != (Window{0, 4, 0, 2}) {
		t.Errorf("ClipBox = %v, %v", w, err)
	}
	lon, lat, _ := crs.Inverse(500090, 4999910)
	wgs84 := mustCode(t, "EPSG:4326")
	w, err = g.ClipBox(lon-1e-4, lat-1e-4, lon+1e-4, lat+1e-4, &ClipOptions{CRS: wgs84, AllowOneDimensional: true})
	if err != nil || w != (Window{1, 2, 1, 2}) {
		t.Errorf("ClipBox in lon/lat = %v, %v", w, err)
	}
	// Auto expansion grows a box selecting one cell by half a cell (in the
	// grid's units) on each side.
	w, err = g.ClipBox(lon-1e-4, lat-1e-4, lon+1e-4, lat+1e-4, &ClipOptions{CRS: wgs84, AutoExpand: 1})
	if err != nil || w != (Window{0, 3, 0, 3}) {
		t.Errorf("ClipBox in lon/lat, expanded = %v, %v", w, err)
	}
	if _, err := g.ClipBox(lon-1e-4, lat-1e-4, lon+1e-4, lat+1e-4, &ClipOptions{CRS: wgs84}); !errors.Is(err, ErrOneDimensional) {
		t.Errorf("ClipBox of one cell: %v", err)
	}
}

func mustCode(t *testing.T, code string) *CRS {
	t.Helper()
	c, err := CRSFromCode(code)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMultiscalesArrayAssets(t *testing.T) {
	ctx := context.Background()
	src := exampleStore(t, "multiscales-array-based-pyramid.json", []string{"0", "1", "2"}, "data", []string{"y", "x"})
	ds, err := Open(ctx, src, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := ds.Multiscales()
	if err != nil {
		t.Fatal(err)
	}
	level, err := ds.OpenLevel(ctx, m.Layout[1])
	if err != nil {
		t.Fatal(err)
	}
	if level.Path != "1" || level.Variable("data") == nil {
		t.Errorf("level %q, variables %v", level.Path, level.DataVars)
	}
	// No level has a transform: no cell sizes.
	if _, err := m.LevelFor(10); err == nil {
		t.Error("LevelFor without transforms succeeded")
	}
}

func TestMultiscalesComposedScales(t *testing.T) {
	m := &Multiscales{Layout: []Level{
		{Asset: "a", Spatial: &Spatial{Transform: []float64{10, 0, 0, 0, -10, 0}}},
		{Asset: "b", DerivedFrom: "a", Scale: []float64{2, 2}},
		{Asset: "c", DerivedFrom: "b", Scale: []float64{3, 3}},
		{Asset: "d", DerivedFrom: "x", Scale: []float64{3, 3}},
	}}
	if got := m.cellSizes(); got[0] != 10 || got[1] != 20 || got[2] != 60 || got[3] != 0 {
		t.Errorf("cellSizes = %v", got)
	}
	if l, _ := m.LevelFor(59); l.Asset != "b" {
		t.Errorf("LevelFor(59) = %s", l.Asset)
	}
}

// Scales and transforms that give no usable cell size leave the level
// unknown, and resolving the others ends.
func TestMultiscalesUnusableScales(t *testing.T) {
	cells := func(size float64) *Spatial {
		return &Spatial{Transform: []float64{size, 0, 0, 0, -size, 0}}
	}
	for _, c := range []struct {
		name   string
		layout []Level
		want   []float64
		res    float64
		level  string // "" for an error
	}{
		{"zero scale", []Level{
			{Asset: "0", Spatial: cells(10)},
			{Asset: "1", DerivedFrom: "0", Scale: []float64{2, 0}},
		}, []float64{10, 0}, 20, "0"},
		{"underflow", []Level{
			{Asset: "0", Spatial: cells(1e-300)},
			{Asset: "1", DerivedFrom: "0", Scale: []float64{1e-300, 1e-300}},
		}, []float64{1e-300, 0}, 1, "0"},
		{"overflow", []Level{
			{Asset: "0", Spatial: cells(1e300)},
			{Asset: "1", DerivedFrom: "0", Scale: []float64{1e300, 1e300}},
		}, []float64{1e300, 0}, 1, "0"},
		{"not a number", []Level{
			{Asset: "0", Spatial: cells(math.NaN())},
			{Asset: "1", DerivedFrom: "0", Scale: []float64{2, 2}},
			{Asset: "2", Spatial: cells(10)},
			{Asset: "3", DerivedFrom: "2", Scale: []float64{math.NaN(), math.NaN()}},
		}, []float64{0, 0, 10, 0}, 20, "2"},
		{"zero transform", []Level{
			{Asset: "0", Spatial: cells(0)},
			{Asset: "1", DerivedFrom: "0", Scale: []float64{2, 2}},
		}, []float64{0, 0}, 20, ""},
		{"cycle", []Level{
			{Asset: "a", DerivedFrom: "b", Scale: []float64{2, 2}},
			{Asset: "b", DerivedFrom: "a", Scale: []float64{2, 2}},
			{Asset: "c", Spatial: cells(10)},
		}, []float64{0, 0, 10}, 5, "c"},
		{"only a cycle", []Level{
			{Asset: "a", DerivedFrom: "b", Scale: []float64{2, 2}},
			{Asset: "b", DerivedFrom: "a", Scale: []float64{2, 2}},
		}, []float64{0, 0}, 5, ""},
		{"missing parent", []Level{
			{Asset: "0", Spatial: cells(10)},
			{Asset: "1", DerivedFrom: "zz", Scale: []float64{2, 2}},
		}, []float64{10, 0}, 30, "0"},
		{"asset listed twice", []Level{ // the first counts
			{Asset: "2", DerivedFrom: "1", Scale: []float64{2, 2}},
			{Asset: "1", DerivedFrom: "0", Scale: []float64{3, 3}},
			{Asset: "1", Spatial: cells(50)},
			{Asset: "0", Spatial: cells(10)},
		}, []float64{60, 30, 50, 10}, 45, "1"},
		{"chain in reverse order", []Level{
			{Asset: "3", DerivedFrom: "2", Scale: []float64{2, 2}},
			{Asset: "2", DerivedFrom: "1", Scale: []float64{2, 2}},
			{Asset: "1", DerivedFrom: "0", Scale: []float64{2, 2}},
			{Asset: "0", Spatial: cells(10)},
		}, []float64{80, 40, 20, 10}, 45, "2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := &Multiscales{Layout: c.layout}
			level, err := levelFor(t, m, c.res)
			if got := m.cellSizes(); !slices.Equal(got, c.want) {
				t.Errorf("cellSizes = %v, want %v", got, c.want)
			}
			switch {
			case c.level == "" && err == nil:
				t.Errorf("LevelFor(%g) = %s, want an error", c.res, level.Asset)
			case c.level != "" && (err != nil || level.Asset != c.level):
				t.Errorf("LevelFor(%g) = %v, %v; want %s", c.res, level, err, c.level)
			}
		})
	}
	// ReadMultiscales accepts the layout of the first case.
	m, err := ReadMultiscales(map[string]any{"multiscales": map[string]any{"layout": []any{
		map[string]any{"asset": "0", "spatial:transform": []any{10.0, 0.0, 0.0, 0.0, -10.0, 0.0}},
		map[string]any{"asset": "1", "derived_from": "0", "transform": map[string]any{"scale": []any{2.0, 0.0}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if l, err := levelFor(t, m, 20); err != nil || l.Asset != "0" {
		t.Errorf("LevelFor(20) = %v, %v", l, err)
	}
}

// Each level derives from the next in the list, so that going through the list
// again until there is no new size takes the cube of its length.
func TestLevelForManyLevels(t *testing.T) {
	const n = 5000
	m := &Multiscales{Layout: make([]Level, n)}
	for i := range n - 1 {
		m.Layout[i] = Level{Asset: strconv.Itoa(i), DerivedFrom: strconv.Itoa(i + 1), Scale: []float64{1, 1}}
	}
	m.Layout[0].Scale = []float64{2, 2}
	m.Layout[n-1] = Level{Asset: strconv.Itoa(n - 1), Spatial: &Spatial{Transform: []float64{10, 0, 0, 0, -10, 0}}}
	for res, want := range map[float64]string{15: "1", 25: "0"} {
		if l, err := levelFor(t, m, res); err != nil || l.Asset != want {
			t.Errorf("LevelFor(%g) = %v, %v; want %s", res, l, err, want)
		}
	}
}

// levelFor is m.LevelFor(res), failing the test if it does not return.
func levelFor(t *testing.T, m *Multiscales, res float64) (*Level, error) {
	t.Helper()
	type result struct {
		level *Level
		err   error
	}
	done := make(chan result, 1)
	go func() {
		l, err := m.LevelFor(res)
		done <- result{l, err}
	}()
	select {
	case r := <-done:
		return r.level, r.err
	case <-time.After(2 * time.Second):
		t.Fatalf("LevelFor(%g) does not return", res)
	}
	return nil, nil
}

// relative is a layout entry that gives a level relative to another one.
func relative(asset, from string, scale ...any) Attrs {
	zeros := make([]any, len(scale))
	for i := range zeros {
		zeros[i] = 0.0
	}
	return NewAttrs("asset", asset, "derived_from", from, "transform", NewAttrs("scale", scale, "translation", zeros))
}

// levelGrids writes a dataset with a layout, and the levels, each to the
// group its asset names. It returns the layout as Multiscales reads it, and
// the grid of the array called name in each level.
func levelGrids(t *testing.T, base *DatasetSpec, layout []any, levels map[string]*DatasetSpec, name string) (*Multiscales, []*Grid) {
	t.Helper()
	ctx := context.Background()
	attrs, err := MultiscalesConvention.InsertAttrs(base.Attrs, NewAttrs("multiscales", NewAttrs("layout", layout)), "", false)
	if err != nil {
		t.Fatal(err)
	}
	store := zarr.NewMemoryStore()
	if err := Write(ctx, store, "", &DatasetSpec{Attrs: attrs, Variables: base.Variables}, nil); err != nil {
		t.Fatal(err)
	}
	for asset, level := range levels {
		if err := Write(ctx, store, asset, level, nil); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := Open(ctx, StoreSource(store), "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := ds.Multiscales()
	if err != nil {
		t.Fatal(err)
	}
	grids := make([]*Grid, len(m.Layout))
	for i, l := range m.Layout {
		level, err := ds.OpenLevel(ctx, l)
		if err != nil {
			t.Fatal(err)
		}
		grids[i] = gridOf(t, level, name)
	}
	return m, grids
}

// checkTransform requires a grid's transform, but for rounding.
func checkTransform(t *testing.T, name string, g *Grid, want Affine) {
	t.Helper()
	for _, recalc := range []bool{false, true} {
		got, err := g.Transform(recalc)
		if err != nil {
			t.Errorf("%s: Transform(%v): %v", name, recalc, err)
			continue
		}
		for i := range got {
			if math.Abs(got[i]-want[i]) > 1e-12*math.Abs(want[i]) {
				t.Errorf("%s: Transform(%v) = %v, want %v", name, recalc, got, want)
				break
			}
		}
	}
}

// GDAL 3.13.4 adds the overviews of an array as groups without attributes. The
// layout has the ratios of their sizes, and only the array at the end of
// derived_from has a place. The stores are as BuildOverviews("NEAREST", [2, 4])
// leaves them for a band of 9 × 7 cells. The transforms are those that GDAL
// reports with the open option OVERVIEW_LEVEL, or for overviews with
// coordinates, for their own arrays, but where a case says otherwise.
func TestGDALOverviews(t *testing.T) {
	utm := mustCode(t, "EPSG:32633")
	north, rotated := Affine{10, 0, 500000, 0, -10, 5000000}, Affine{8, 6, 500000, 6, -8, 5000000}
	axis := func(dim string, first, step float64, n int) *VariableSpec {
		v := make([]float64, n)
		for i := range v {
			v[i] = first + float64(i)*step
		}
		return &VariableSpec{Name: dim, Dims: []string{dim}, Data: float64Data(t, v, uint64(n))}
	}
	band := func(dims []string, attrs Attrs, height, width uint64) *DatasetSpec {
		shape := append([]uint64{3, 3, 3}[:len(dims)-2], height, width)
		n := uint64(1)
		for _, s := range shape {
			n *= s
		}
		return &DatasetSpec{Variables: []*VariableSpec{{Name: "b02", Dims: dims, Attrs: attrs, Data: float64Data(t, make([]float64, n), shape...)}}}
	}
	// The attributes of gdal_translate -of Zarr -co FORMAT=ZARR_V3
	// -co GEOREFERENCING_CONVENTION=SPATIAL_PROJ.
	spatialProj := func(tr Affine, registration string) Attrs {
		return NewAttrs("proj:code", "EPSG:32633", "spatial:registration", registration, "spatial:transform_type", "affine",
			"spatial:transform", tr[:], "spatial:dimensions", []any{"Y", "X"}, "zarr_conventions", []any{
				NewAttrs("uuid", ProjConvention.UUID, "name", "proj"), NewAttrs("uuid", SpatialConvention.UUID, "name", "spatial")})
	}
	yx := []string{"Y", "X"}
	gdal := func(tr Affine, registration string) *DatasetSpec {
		return band(yx, spatialProj(tr, registration), 7, 9)
	}
	coordinates := gdal(north, "pixel")
	coordinates.Variables = append(coordinates.Variables, axis("X", 500005, 10, 9), axis("Y", 4999995, -10, 7))
	// Datasets that xarray and rioxarray wrote, before GDAL added overviews.
	cf := func(more ...*VariableSpec) *DatasetSpec {
		ds := band([]string{"y", "x"}, NewAttrs("grid_mapping", "spatial_ref"), 7, 9)
		ds.Variables = append(append(ds.Variables, more...), &VariableSpec{Name: "spatial_ref", Dims: []string{}, Data: float64Data(t, []float64{0}),
			Attrs: NewAttrs("spatial_ref", "EPSG:32633", "GeoTransform", gdalTransformString(north))})
		return ds
	}
	conventions := band([]string{"y", "x"}, nil, 7, 9)
	for _, err := range []error{conventions.WriteCRS(utm, &GeoOptions{Zarr: true}), conventions.WriteTransform(north, &GeoOptions{Zarr: true})} {
		if err != nil {
			t.Fatal(err)
		}
	}
	covering := []Affine{north, {18, 0, 500000, 0, -17.5, 5000000}, {30, 0, 500000, 0, -35, 5000000}}
	for _, c := range []struct {
		name string
		base *DatasetSpec
		want []Affine
		own  bool // overviews with coordinates, as GDALMDArray.BuildOverviews writes them
	}{
		{"spatial and proj", gdal(north, "pixel"), covering, false},
		{"three bands", band([]string{"Band", "Y", "X"}, spatialProj(north, "pixel"), 7, 9), covering, false},
		{"rotated", gdal(rotated, "pixel"), []Affine{rotated, {14.4, 10.5, 500000, 10.8, -14, 5000000}, {24, 21, 500000, 18, -28, 5000000}}, false},
		// GDAL wrote this from a raster at 500000, and reads it at 500005.
		{"point", gdal(Affine{10, 0, 500005, 0, -10, 4999995}, "node"), covering, false},
		{"coordinates of the base", coordinates, covering, false},
		{"coordinates of each level", coordinates, []Affine{north, {20, 0, 500000, 0, -20, 5000000}, {40, 0, 500000, 0, -40, 5000000}}, true},
		{"CF", cf(axis("x", 500005, 10, 9), axis("y", 4999995, -10, 7)), covering, false},
		// GDAL finds no transform in this store.
		{"CF without coordinates", cf(), covering, false},
		{"conventions of the group", conventions, covering, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dims := c.base.Variable("b02").Dims
			levels := map[string]*DatasetSpec{"ovr_2x": band(dims, nil, 4, 5), "ovr_4x": band(dims, nil, 2, 3)}
			if c.own {
				levels["ovr_2x"].Variables = append(levels["ovr_2x"].Variables, axis("X", 500010, 20, 5), axis("Y", 4999990, -20, 4))
				levels["ovr_4x"].Variables = append(levels["ovr_4x"].Variables, axis("X", 500020, 40, 3), axis("Y", 4999980, -40, 2))
			}
			scale2, scale4 := []any{1.75, 1.8}, []any{2.0, 5.0 / 3}
			if len(dims) == 3 {
				scale2, scale4 = append([]any{1.0}, scale2...), append([]any{1.0}, scale4...)
			}
			m, grids := levelGrids(t, c.base, []any{NewAttrs("asset", "b02"), relative("ovr_2x", "b02", scale2...), relative("ovr_4x", "ovr_2x", scale4...)}, levels, "b02")
			for i, g := range grids {
				name := m.Layout[i].Asset
				checkTransform(t, name, g, c.want[i])
				if g.YDim != dims[len(dims)-2] || g.XDim != dims[len(dims)-1] {
					t.Errorf("%s: dimensions %q, %q", name, g.YDim, g.XDim)
				}
				if crs, err := g.CRS(); err != nil || !sameCRS(crs, utm) {
					t.Errorf("%s: CRS() = %v, %v", name, crs, err)
				}
			}
			// Cell sizes in the attributes are known without reading more.
			if c.base.Attrs.Has("spatial:transform") || c.base.Variables[0].Attrs.Has("spatial:transform") {
				if l, err := m.LevelFor(20); err != nil || l.Asset != "ovr_2x" {
					t.Errorf("LevelFor(20) = %v, %v; want ovr_2x", l, err)
				}
			}
		})
	}
}

// Levels that a layout gives relative to others, in the ways it can.
func TestRelativeLevels(t *testing.T) {
	first := func(asset string, tr ...any) Attrs {
		return NewAttrs("asset", asset, "spatial:transform", tr)
	}
	base := first("0", 10.0, 0.0, 500000.0, 0.0, -10.0, 5000000.0)
	north, half, quarter := Affine{10, 0, 500000, 0, -10, 5000000}, Affine{20, 0, 500000, 0, -30, 5000000}, Affine{40, 0, 500000, 0, -60, 5000000}
	one, two := relative("1", "0", 3.0, 2.0), relative("2", "1", 2.0, 2.0)
	shifted := relative("1", "0", 2.0, 2.0)
	shifted.Set("transform", NewAttrs("scale", []any{2.0, 2.0}, "translation", []any{0.5, 0.5}))
	cropped := relative("1", "0", 2.0, 2.0)
	cropped.Set("spatial:transform", []any{20.0, 0.0, 600000.0, 0.0, -20.0, 5000000.0})
	unscaled := relative("1", "0")
	unscaled.Set("transform", NewAttrs())
	placed := bandSpec(t, 4, 4, nil, nil)
	placed.Variables[0].Attrs = NewAttrs("spatial:dimensions", []any{"y", "x"}, "spatial:transform", []any{25.0, 0.0, 500000.0, 0.0, -25.0, 5000000.0},
		"zarr_conventions", []any{NewAttrs("uuid", SpatialConvention.UUID, "name", "spatial")})
	for _, c := range []struct {
		name   string
		layout []any
		want   []Affine // Identity for a level that nothing locates
		node   bool
	}{
		{"chain", []any{base, one, two}, []Affine{north, half, quarter}, false},
		{"chain in reverse order", []any{two, one, base}, []Affine{quarter, half, north}, false},
		// GDAL keeps the outer corner of the grid, whatever the registration.
		{"node-registered", []any{first("0", 10.0, 0.0, 500005.0, 0.0, -10.0, 4999995.0), one, two}, []Affine{north, half, quarter}, true},
		{"nearest transform", []any{base, cropped, two}, []Affine{north, {20, 0, 600000, 0, -20, 5000000}, {40, 0, 600000, 0, -40, 5000000}}, false},
		{"scales of three numbers", []any{base, relative("1", "0", 1.0, 2.0, 2.0)}, []Affine{north, Identity}, false},
		{"translated", []any{base, shifted, two}, []Affine{north, Identity, Identity}, false},
		{"no scale", []any{base, unscaled, two}, []Affine{north, Identity, Identity}, false},
		{"scale of 0", []any{base, relative("1", "0", 2.0, 0.0), two}, []Affine{north, Identity, Identity}, false},
		{"cycle", []any{relative("0", "2", 2.0, 2.0), one, two}, []Affine{Identity, Identity, Identity}, false},
		{"unknown level", []any{base, relative("1", "zz", 2.0, 2.0), two}, []Affine{north, Identity, Identity}, false},
		{"no transform", []any{NewAttrs("asset", "0"), one, two}, []Affine{Identity, Identity, Identity}, false},
		// The array itself, then the layout.
		{"own transform", []any{base, relative("own", "0", 2.0, 2.0), relative("2", "own", 2.0, 2.0)}, []Affine{north, {25, 0, 500000, 0, -25, 5000000}, {40, 0, 500000, 0, -40, 5000000}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			group := NewAttrs("spatial:dimensions", []any{"y", "x"}, "zarr_conventions", []any{NewAttrs("uuid", SpatialConvention.UUID, "name", "spatial")})
			if c.node {
				group.Set("spatial:registration", "node")
			}
			levels := map[string]*DatasetSpec{"own": placed}
			for _, asset := range []string{"0", "1", "2"} {
				levels[asset] = bandSpec(t, 4, 4, nil, nil)
			}
			m, grids := levelGrids(t, &DatasetSpec{Attrs: group}, c.layout, levels, "band")
			for i, g := range grids {
				checkTransform(t, m.Layout[i].Asset, g, c.want[i])
			}
		})
	}

	// The base level can be the multiscales group itself.
	root := bandSpec(t, 8, 8, nil, nil)
	if err := root.WriteTransform(north, nil); err != nil {
		t.Fatal(err)
	}
	_, grids := levelGrids(t, root, []any{NewAttrs("asset", "."), relative("1", ".", 3.0, 2.0)}, map[string]*DatasetSpec{"1": bandSpec(t, 2, 4, nil, nil)}, "band")
	checkTransform(t, ".", grids[0], north)
	checkTransform(t, "1", grids[1], half)

	// The coordinate of a single row does not tell its height. The layout does,
	// if it has the row in the same place.
	for y, want := range map[float64]Affine{4999985: half, 4999990: Identity} {
		row := bandSpec(t, 1, 2, []float64{y}, []float64{500010, 500030})
		_, grids := levelGrids(t, root, []any{NewAttrs("asset", "."), relative("1", ".", 3.0, 2.0)}, map[string]*DatasetSpec{"1": row}, "band")
		if got, err := grids[1].Transform(false); err != nil || got != want {
			t.Errorf("one row at %v: transform %v, %v; want %v", y, got, err, want)
		}
	}

	// What cannot be read of the base level is an error for the others too.
	unreadable := addGridMapping(t, bandSpec(t, 8, 8, nil, nil), NewAttrs("crs_wkt", "PROJCRS[", "GeoTransform", "500000 10 0 5000000"))
	_, grids = levelGrids(t, unreadable, []any{NewAttrs("asset", "band"), relative("1", "band", 3.0, 2.0)}, map[string]*DatasetSpec{"1": bandSpec(t, 2, 4, nil, nil)}, "band")
	if tr, err := grids[1].Transform(false); err == nil {
		t.Errorf("transform %v from an unreadable GeoTransform", tr)
	}
	if crs, err := grids[1].CRS(); err == nil {
		t.Errorf("CRS %v from an unreadable crs_wkt", crs)
	}
}

func TestAffine(t *testing.T) {
	a := Affine{10, 0, 500000, 0, -10, 5000000}
	if x, y := a.Apply(1.5, 2.5); x != 500015 || y != 4999975 {
		t.Errorf("Apply = %v, %v", x, y)
	}
	if r, c, err := a.RowCol(500015, 4999975); err != nil || r != 2.5 || c != 1.5 {
		t.Errorf("RowCol = %v, %v, %v", r, c, err)
	}
	if AffineFromGDAL(a.GDAL()) != a {
		t.Errorf("GDAL round trip %v", AffineFromGDAL(a.GDAL()))
	}
	if got := a.Mul(translation(-0.5, -0.5)); got != (Affine{10, 0, 499995, 0, -10, 5000005}) {
		t.Errorf("Mul = %v", got)
	}
	if _, _, err := (Affine{1, 2, 0, 2, 4, 0}).RowCol(1, 1); err == nil {
		t.Error("singular RowCol succeeded")
	}
}

// A pyramid written with BuildPyramid reads back with the multiscales
// reader: each level's grid, from the layout and from its own
// georeferencing, is the base grid coarsened.
func TestPyramidRoundTrip(t *testing.T) {
	ctx := context.Background()
	x := make([]float64, 8)
	y := make([]float64, 6)
	for i := range x {
		x[i] = 500005 + 10*float64(i)
	}
	for i := range y {
		y[i] = 4999995 - 10*float64(i)
	}
	v := make([]float32, 48)
	for i := range v {
		v[i] = float32(i)
	}
	xs, _ := zarr.FromSlice([]uint64{8}, x)
	ys, _ := zarr.FromSlice([]uint64{6}, y)
	vs, _ := zarr.FromSlice([]uint64{6, 8}, v)
	ds := &DatasetSpec{Variables: []*VariableSpec{
		{Name: "x", Dims: []string{"x"}, Data: &Data{Values: xs}},
		{Name: "y", Dims: []string{"y"}, Data: &Data{Values: ys}},
		{Name: "b02", Dims: []string{"y", "x"}, Data: &Data{Values: vs}},
	}}
	if err := ds.WriteCRS(mustCode(t, "EPSG:32633"), nil); err != nil {
		t.Fatal(err)
	}
	p, err := BuildPyramid(ds, &PyramidOptions{Levels: 3, Resampling: "average"})
	if err != nil {
		t.Fatal(err)
	}
	store := zarr.NewMemoryStore()
	if err := p.Write(ctx, store, "pyramid", nil); err != nil {
		t.Fatal(err)
	}
	root, err := Open(ctx, StoreSource(store), "pyramid")
	if err != nil {
		t.Fatal(err)
	}
	m, err := root.Multiscales()
	if err != nil || m == nil || len(m.Layout) != 3 {
		t.Fatalf("Multiscales: %+v, %v", m, err)
	}
	for i, want := range []struct {
		res           float64
		width, height int
	}{{10, 8, 6}, {20, 4, 3}, {40, 2, 1}} {
		l, err := m.LevelFor(want.res)
		if err != nil || l.Asset != fmt.Sprint(i) {
			t.Fatalf("LevelFor(%g) = %+v, %v", want.res, l, err)
		}
		level, err := root.OpenLevel(ctx, *l)
		if err != nil {
			t.Fatal(err)
		}
		g, err := level.Grid(ctx, "b02")
		if err != nil {
			t.Fatal(err)
		}
		tr, err := g.Transform(false)
		if err != nil {
			t.Fatal(err)
		}
		if g.Width != want.width || g.Height != want.height || tr != (Affine{want.res, 0, 500000, 0, -want.res, 5000000}) {
			t.Errorf("level %d: %dx%d, transform %v", i, g.Width, g.Height, tr)
		}
		if crs, err := g.CRS(); err != nil || crs == nil || !sameCRS(crs, mustCode(t, "EPSG:32633")) {
			t.Errorf("level %d: CRS %v, %v", i, crs, err)
		}
	}
	// The second level's first cell is the mean of the base's first 2×2.
	level, _ := root.OpenLevel(ctx, m.Layout[1])
	d, err := level.Variables["b02"].Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := d.Float64s()
	if f[0] != (0+1+8+9)/4.0 {
		t.Errorf("level 1 b02[0, 0] = %g", f[0])
	}
}
