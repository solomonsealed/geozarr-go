package geozarr

import (
	"context"
	"fmt"
	"testing"

	zarr "github.com/solomonsealed/zarr-go"
)

// float64Data returns values for a variable.
func float64Data(t *testing.T, v []float64, shape ...uint64) *Data {
	t.Helper()
	a, err := zarr.FromSlice(shape, v)
	if err != nil {
		t.Fatal(err)
	}
	return &Data{Values: a}
}

// bandSpec returns a height × width band, with coordinates if x and y give
// them.
func bandSpec(t *testing.T, height, width int, y, x []float64) *DatasetSpec {
	t.Helper()
	ds := &DatasetSpec{Variables: []*VariableSpec{
		{Name: "band", Dims: []string{"y", "x"}, Data: float64Data(t, make([]float64, height*width), uint64(height), uint64(width))},
	}}
	if x != nil {
		ds.Variables = append(ds.Variables,
			&VariableSpec{Name: "x", Dims: []string{"x"}, Data: float64Data(t, x, uint64(width))},
			&VariableSpec{Name: "y", Dims: []string{"y"}, Data: float64Data(t, y, uint64(height))})
	}
	return ds
}

// addGridMapping gives a dataset a grid mapping as xarray stores one: the
// band names it, and it is not a coordinate.
func addGridMapping(t *testing.T, ds *DatasetSpec, attrs Attrs) *DatasetSpec {
	t.Helper()
	ds.Variables = append(ds.Variables, &VariableSpec{Name: "spatial_ref", Dims: []string{}, Data: float64Data(t, []float64{0}), Attrs: attrs})
	v := ds.Variable("band")
	v.Attrs = v.Attrs.Clone()
	v.Attrs.Set("grid_mapping", "spatial_ref")
	return ds
}

// reopen writes a dataset and opens it.
func reopen(t *testing.T, ds *DatasetSpec, format int) *Dataset {
	t.Helper()
	ctx := context.Background()
	store := zarr.NewMemoryStore()
	if err := Write(ctx, store, "", ds, &WriteOptions{ZarrFormat: format}); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(ctx, StoreSource(store), "")
	if err != nil {
		t.Fatal(err)
	}
	return opened
}

func gridOf(t *testing.T, ds *Dataset, name string) *Grid {
	t.Helper()
	g, err := ds.Grid(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// Grid finds the CRS and the transform that WriteCRS and WriteTransform
// recorded, in each of the forms they write, once the dataset is written
// and opened.
func TestGeoreferencingReadBack(t *testing.T) {
	utm := mustCode(t, "EPSG:32633")
	north, rotated := Affine{10, 0, 500000, 0, -10, 5000000}, Affine{8, 6, 500000, 6, -8, 5000000}
	x, y := []float64{500005, 500015, 500025, 500035}, []float64{4999995, 4999985}
	for _, c := range []struct {
		name      string
		transform Affine
		y, x      []float64
	}{
		{"no coordinates", north, nil, nil},
		{"coordinates", north, y, x},
		{"one column", north, y, x[:1]},
		{"rotated", rotated, nil, nil},
		{"rotated, coordinates", rotated, y, x},
	} {
		for i := range 16 {
			format, crsOpts, transformOpts := 3-i&1, &GeoOptions{Zarr: i&2 != 0}, &GeoOptions{Zarr: i&4 != 0}
			if i&8 != 0 {
				crsOpts.GridMapping, transformOpts.GridMapping = "crs", "crs"
			}
			t.Run(fmt.Sprintf("%s/v%d,CRS=%+v,transform=%+v", c.name, format, *crsOpts, *transformOpts), func(t *testing.T) {
				width := 4
				if c.x != nil {
					width = len(c.x)
				}
				ds := bandSpec(t, 2, width, c.y, c.x)
				if err := ds.WriteCRS(utm, crsOpts); err != nil {
					t.Fatal(err)
				}
				if err := ds.WriteTransform(c.transform, transformOpts); err != nil {
					t.Fatal(err)
				}
				g := gridOf(t, reopen(t, ds, format), "band")
				if crs, err := g.CRS(); err != nil || !sameCRS(crs, utm) {
					t.Errorf("CRS() = %v, %v", crs, err)
				}
				if g.Stored == nil || *g.Stored != c.transform {
					t.Errorf("Stored = %v, want %v", g.Stored, c.transform)
				}
				for _, recalc := range []bool{false, true} {
					if tr, err := g.Transform(recalc); err != nil || tr != c.transform {
						t.Errorf("Transform(%v) = %v, %v; want %v", recalc, tr, err, c.transform)
					}
				}
				px, py := c.transform.Apply(0.5, 1.5)
				if row, col, err := g.RowCol(px, py); err != nil || row != 1 || col != 0 {
					t.Errorf("RowCol(%v, %v) = %d, %d, %v; want 1, 0", px, py, row, col, err)
				}
			})
		}
	}
}

// xarray keeps GeoTransform as it was when it slices, coarsens or reverses a
// dataset. The coordinates locate the grid then, as they do for GDAL
// 3.13.3, from which the transforms are.
func TestStaleGeoTransform(t *testing.T) {
	// n coordinates from first, step apart.
	axis := func(first, step float64, n int) []float64 {
		v := make([]float64, n)
		for i := range v {
			v[i] = first + float64(i)*step
		}
		return v
	}
	gm := NewAttrs("spatial_ref", "EPSG:32633", "GeoTransform", "500000.0 30.0 0.0 5000000.0 0.0 -30.0")
	for _, c := range []struct {
		name string
		y, x []float64
		want Affine
	}{
		{"coarsened", axis(4999970, -60, 20), axis(500030, 60, 20), Affine{60, 0, 500000, 0, -60, 5000000}},
		{"every tenth cell", axis(4999985, -300, 4), axis(500015, 300, 4), Affine{300, 0, 499865, 0, -300, 5000135}},
		{"reversed", axis(4998815, 30, 40), axis(500015, 30, 40), Affine{30, 0, 500000, 0, 30, 4998800}},
		{"sliced", axis(4999865, -30, 20), axis(500315, 30, 20), Affine{30, 0, 500300, 0, -30, 4999880}},
	} {
		t.Run(c.name, func(t *testing.T) {
			spec := func() *DatasetSpec {
				return addGridMapping(t, bandSpec(t, len(c.y), len(c.x), c.y, c.x), gm.Clone())
			}
			g := gridOf(t, reopen(t, spec(), 3), "band")
			if crs, err := g.CRS(); err != nil || crs == nil || crs.Code != "EPSG:32633" {
				t.Errorf("CRS() = %v, %v", crs, err)
			}
			for _, recalc := range []bool{false, true} {
				if tr, err := g.Transform(recalc); err != nil || tr != c.want {
					t.Errorf("Transform(%v) = %v, %v; want %v", recalc, tr, err, c.want)
				}
			}
			// The cells of the grid but its outermost ones.
			h, w := len(c.y), len(c.x)
			x0, y0 := c.want.Apply(1.5, 1.5)
			x1, y1 := c.want.Apply(float64(w)-1.5, float64(h)-1.5)
			want := Window{1, h - 1, 1, w - 1}
			if win, err := g.ClipBox(min(x0, x1), min(y0, y1), max(x0, x1), max(y0, y1), nil); err != nil || win != want {
				t.Errorf("ClipBox = %+v, %v; want %+v", win, err, want)
			}
			// Nor does a pyramid take its levels' transforms from it.
			ds := spec()
			if err := ds.WriteCRS(mustCode(t, "EPSG:32633"), nil); err != nil {
				t.Fatal(err)
			}
			for name, ds := range map[string]*DatasetSpec{"as opened": spec(), "after WriteCRS": ds} {
				p, err := BuildPyramid(ds, &PyramidOptions{Levels: 2})
				if err != nil {
					t.Fatal(err)
				}
				want := c.want.Mul(scale(2, 2))
				if tr, err := p.Levels[1].grid().Transform(false); err != nil || tr != want {
					t.Errorf("%s: transform %v, %v in level 1; want %v", name, tr, err, want)
				}
			}
		})
	}
}

// A grid mapping that is not a coordinate changes nothing that is said
// elsewhere.
func TestGridMappingComesLast(t *testing.T) {
	ctx := context.Background()
	x, y := []float64{500015, 500045, 500075, 500105}, []float64{4999985, 4999955}
	fromCoordinates := Affine{30, 0, 500000, 0, -30, 5000000}
	unreadable := NewAttrs("crs_wkt", "PROJCRS[", "GeoTransform", "500000 30 0 5000000")

	// What cannot be read of it is an error for the CRS only.
	g := gridOf(t, reopen(t, addGridMapping(t, bandSpec(t, 2, 4, y, x), unreadable), 3), "band")
	if crs, err := g.CRS(); err == nil {
		t.Errorf("CRS() = %v of an unreadable grid mapping", crs)
	}
	if tr, err := g.Transform(false); err != nil || tr != fromCoordinates {
		t.Errorf("Transform() = %v, %v; want %v", tr, err, fromCoordinates)
	}
	if w, err := g.ClipBox(500035, 4999945, 500085, 4999995, nil); err != nil || w != (Window{0, 2, 1, 3}) {
		t.Errorf("ClipBox of a box in the grid's coordinates: %+v, %v", w, err)
	}
	if _, err := g.ClipBox(15, 45, 16, 46, &ClipOptions{CRS: mustCode(t, "EPSG:4326")}); err == nil {
		t.Error("ClipBox of a box in another CRS without the grid's")
	}
	// Without coordinates, the transform cannot be told.
	g = gridOf(t, reopen(t, addGridMapping(t, bandSpec(t, 2, 4, nil, nil), unreadable), 3), "band")
	if tr, err := g.Transform(false); err == nil {
		t.Errorf("Transform() = %v of an unreadable GeoTransform", tr)
	}

	// The proj and spatial conventions, which the array inherits here.
	ds := addGridMapping(t, bandSpec(t, 2, 4, nil, nil), unreadable)
	if err := ds.WriteCRS(mustCode(t, "EPSG:32633"), &GeoOptions{Zarr: true}); err != nil {
		t.Fatal(err)
	}
	if err := ds.WriteTransform(Affine{60, 0, 500000, 0, -60, 5000000}, &GeoOptions{Zarr: true}); err != nil {
		t.Fatal(err)
	}
	g = gridOf(t, reopen(t, ds, 3), "band")
	if crs, err := g.CRS(); err != nil || crs == nil || crs.Code != "EPSG:32633" {
		t.Errorf("CRS() = %v, %v beside proj:wkt2", crs, err)
	}
	if tr, err := g.Transform(false); err != nil || tr != (Affine{60, 0, 500000, 0, -60, 5000000}) {
		t.Errorf("Transform() = %v, %v beside spatial:transform", tr, err)
	}

	// A level's transform in a multiscales layout: BuildPyramid used to leave
	// the base's GeoTransform in every level of such a dataset.
	gm := NewAttrs("spatial_ref", "EPSG:32633", "GeoTransform", "500000.0 30.0 0.0 5000000.0 0.0 -30.0")
	p, err := BuildPyramid(addGridMapping(t, bandSpec(t, 4, 4, nil, nil), gm), &PyramidOptions{Levels: 2})
	if err != nil {
		t.Fatal(err)
	}
	p.Levels[1].Variable("spatial_ref").Attrs.Set("GeoTransform", "500000.0 30.0 0.0 5000000.0 0.0 -30.0")
	store := zarr.NewMemoryStore()
	if err := p.Write(ctx, store, "", nil); err != nil {
		t.Fatal(err)
	}
	root, err := Open(ctx, StoreSource(store), "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := root.Multiscales()
	if err != nil {
		t.Fatal(err)
	}
	level, err := root.OpenLevel(ctx, m.Layout[1])
	if err != nil {
		t.Fatal(err)
	}
	if tr, err := gridOf(t, level, "band").Transform(false); err != nil || tr != (Affine{60, 0, 500000, 0, -60, 5000000}) {
		t.Errorf("level 1: transform %v, %v", tr, err)
	}
}

// If only a grid mapping gives the CRS, and Go cannot read its parameters,
// Grid.CRS returns the reason. That is not the same as no CRS, and nothing
// that does not need the CRS fails.
func TestUnreadableGridMapping(t *testing.T) {
	x, y := []float64{500015, 500045, 500075, 500105}, []float64{4999985, 4999955}
	geoTransform := "500000.0 30.0 0.0 5000000.0 0.0 -30.0"
	utm := mustCode(t, "EPSG:32633")
	spec := func(attrs Attrs) *DatasetSpec { return addGridMapping(t, bandSpec(t, 2, 4, y, x), attrs) }
	for name, attrs := range map[string]Attrs{
		"projection": NewAttrs("grid_mapping_name", "azimuthal_equidistant", "latitude_of_projection_origin", 53.0, "longitude_of_projection_origin", 24.0),
		"ellipsoid":  NewAttrs("grid_mapping_name", "transverse_mercator", "longitude_of_central_meridian", 147.0, "reference_ellipsoid_name", "Australian National Spheroid"),
		"parameter":  NewAttrs("grid_mapping_name", "polar_stereographic", "standard_parallel", 70.0),
	} {
		_, want := CRSFromCF(attrs.Map())
		if want == nil {
			t.Fatalf("%s: read", name)
		}
		for _, coordinate := range []bool{false, true} {
			ds := spec(attrs)
			ds.Variable("spatial_ref").Coord = coordinate
			g := gridOf(t, reopen(t, ds, 3), "band")
			if crs, err := g.CRS(); err == nil || err.Error() != want.Error() {
				t.Errorf("%s: CRS() = %v, %v; want the error %q", name, crs, err, want)
			}
			if tr, err := g.Transform(false); err != nil || tr != (Affine{30, 0, 500000, 0, -30, 5000000}) {
				t.Errorf("%s: Transform() = %v, %v", name, tr, err)
			}
			if w, err := g.ClipBox(500035, 4999945, 500085, 4999995, nil); err != nil || w != (Window{0, 2, 1, 3}) {
				t.Errorf("%s: ClipBox of a box in the grid's coordinates: %+v, %v", name, w, err)
			}
			if _, err := g.ClipBox(15, 45, 16, 46, &ClipOptions{CRS: utm}); err == nil || err.Error() != want.Error() {
				t.Errorf("%s: ClipBox of a box in another CRS: %v, want the error %q", name, err, want)
			}
			// A CRS from elsewhere counts, as in rioxarray.
			ds = spec(attrs)
			ds.Variable("spatial_ref").Coord = coordinate
			if err := ds.WriteCRS(utm, &GeoOptions{Zarr: true}); err != nil {
				t.Fatal(err)
			}
			if crs, err := gridOf(t, reopen(t, ds, 3), "band").CRS(); err != nil || crs == nil || crs.Code != "EPSG:32633" {
				t.Errorf("%s: CRS() = %v, %v beside proj:wkt2", name, crs, err)
			}
		}
		// So does that of the level which a level is derived from.
		base := bandSpec(t, 8, 8, nil, nil)
		base.Variable("band").Attrs = NewAttrs("crs", "EPSG:32633", "transform", []any{10.0, 0.0, 500000.0, 0.0, -10.0, 5000000.0})
		_, grids := levelGrids(t, base, []any{NewAttrs("asset", "band"), relative("1", "band", 2.0, 2.0)}, map[string]*DatasetSpec{"1": addGridMapping(t, bandSpec(t, 4, 4, nil, nil), attrs)}, "band")
		if crs, err := grids[1].CRS(); err != nil || crs == nil || crs.Code != "EPSG:32633" {
			t.Errorf("%s: CRS() = %v, %v of a level", name, crs, err)
		}
	}
	// These name no CRS.
	for _, attrs := range []Attrs{NewAttrs("GeoTransform", geoTransform), NewAttrs("GeoTransform", geoTransform, "grid_mapping_name", "")} {
		if crs, err := gridOf(t, reopen(t, spec(attrs), 3), "band").CRS(); crs != nil || err != nil {
			t.Errorf("CRS() = %v, %v of %v", crs, err, attrs)
		}
	}
}

// The grid mapping of a dataset that Open read is not flagged Coord in a
// DatasetSpec made from it. WriteTransform adds GeoTransform to what it
// holds, WriteCRS keeps its GeoTransform, and BuildPyramid rescales it and
// gives the pyramid its CRS.
func TestGridMappingKept(t *testing.T) {
	lambert := NewAttrs("grid_mapping_name", "lambert_conformal_conic", "standard_parallel", 38.5, "longitude_of_central_meridian", -97.5, "latitude_of_projection_origin", 38.5, "earth_radius", 6371229.0)
	ds := addGridMapping(t, bandSpec(t, 4, 4, nil, nil), lambert)
	if err := ds.WriteTransform(Affine{3000, 0, -2699020, 0, -3000, 1588194}, nil); err != nil {
		t.Fatal(err)
	}
	if v := ds.Variable("spatial_ref"); !v.Attrs.Has("GeoTransform") || !v.Attrs.Has("grid_mapping_name") {
		t.Errorf("WriteTransform leaves the grid mapping with %v", v.Attrs)
	}

	utm := mustCode(t, "EPSG:32633")
	wkt, _, err := rioxarrayAttrs(utm)
	if err != nil {
		t.Fatal(err)
	}
	ds = addGridMapping(t, bandSpec(t, 4, 4, nil, nil), NewAttrs("crs_wkt", wkt, "GeoTransform", "500000.0 10.0 0.0 5000000.0 0.0 -10.0"))
	p, err := BuildPyramid(ds, &PyramidOptions{Levels: 2})
	if err != nil {
		t.Fatal(err)
	}
	const want = "500000.0 20.0 0.0 5000000.0 0.0 -20.0"
	if gt, _ := p.Levels[1].Variable("spatial_ref").Attrs.Get("GeoTransform"); gt != want {
		t.Errorf("BuildPyramid: GeoTransform %q in level 1, want %q", gt, want)
	}
	if got, _ := p.Attrs.Get("proj:wkt2"); got != wkt {
		t.Errorf("BuildPyramid: proj:wkt2 %v, want %v", got, wkt)
	}
	if err := ds.WriteCRS(utm, nil); err != nil {
		t.Fatal(err)
	}
	if gt, _ := ds.Variable("spatial_ref").Attrs.Get("GeoTransform"); gt != "500000.0 10.0 0.0 5000000.0 0.0 -10.0" {
		t.Errorf("WriteCRS leaves GeoTransform %v", gt)
	}
}
