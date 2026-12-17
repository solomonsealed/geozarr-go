package geozarr_test

import (
	"errors"
	"fmt"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// A variable named after one of its dimensions but with others too (the
// x and y of a curvilinear grid, say) is a coordinate without an index,
// as in xarray: such datasets write and open, Sel refuses the dimension,
// and a grid with such coordinates has no transform, as in rioxarray.
func TestCoordinatesOfSeveralDimensions(t *testing.T) {
	ctx := t.Context()
	dataset := func(height uint64) *geo.DatasetSpec {
		return &geo.DatasetSpec{Variables: []*geo.VariableSpec{
			floats(t, "b", []string{"y", "x"}, height, 4),
			floats(t, "x", []string{"y", "x"}, height, 4),
			floats(t, "y", []string{"x", "y"}, 4, height),
			floats(t, "time", []string{"time", "y"}, 2, height),
		}}
	}
	for _, format := range []int{2, 3} {
		t.Run(fmt.Sprintf("v%d", format), func(t *testing.T) {
			st := zarr.NewMemoryStore()
			if err := geo.Write(ctx, st, "", dataset(3), &geo.WriteOptions{ZarrFormat: format}); err != nil {
				t.Fatal(err)
			}
			ds, err := geo.Open(ctx, geo.StoreSource(st), "")
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(ds.Coords, ds.DataVars, ds.Dims) != "[time x y] [b] map[time:2 x:4 y:3]" {
				t.Errorf("coords %v, data variables %v, dimensions %v", ds.Coords, ds.DataVars, ds.Dims)
			}
			d, err := ds.Variables["x"].Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := d.Float64s(); fmt.Sprint(d.Shape, got) != "[3 4] [0 1 2 3 4 5 6 7 8 9 10 11]" {
				t.Errorf("x read back as %v %v", d.Shape, got)
			}
			for _, dim := range []string{"x", "y", "time"} {
				if _, err := ds.Sel(ctx, map[string]any{dim: 1.0}, nil); err == nil {
					t.Errorf("Sel on %s, which has no index, succeeded", dim)
				}
			}

			g, err := ds.Grid(ctx, "b")
			if err != nil {
				t.Fatal(err)
			}
			if g.XDim != "x" || g.YDim != "y" || g.Width != 4 || g.Height != 3 {
				t.Errorf("grid %s × %s, %d × %d", g.XDim, g.YDim, g.Width, g.Height)
			}
			for what, err := range gridErrors(g) {
				if !errors.Is(err, geo.ErrCoordinateDimensions) {
					t.Errorf("%s: %v, want ErrCoordinateDimensions", what, err)
				}
			}
		})
	}

	t.Run("stored transform", func(t *testing.T) {
		spec := dataset(3)
		if err := spec.WriteTransform(geo.Affine{10, 0, 100, 0, -10, 200}, &geo.GeoOptions{Zarr: true}); err != nil {
			t.Fatal(err)
		}
		g := writtenGrid(t, spec)
		// rioxarray takes the resolution from the stored transform before
		// it looks at the coordinates, and fails at them for the rest.
		if x, y, err := g.Resolution(false); x != 10 || y != -10 || err != nil {
			t.Errorf("Resolution(false) = %v, %v, %v", x, y, err)
		}
		for what, err := range gridErrors(g) {
			if what != "Resolution(false)" && !errors.Is(err, geo.ErrCoordinateDimensions) {
				t.Errorf("%s: %v, want ErrCoordinateDimensions", what, err)
			}
		}
		// Pyramids leave out the transforms rioxarray finds no bounds for.
		p, err := geo.BuildPyramid(spec, &geo.PyramidOptions{Levels: 2})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := p.Attrs.Get("spatial:bbox"); ok {
			t.Errorf("pyramid attributes %v", p.Attrs)
		}
	})

	t.Run("one row", func(t *testing.T) {
		g := writtenGrid(t, dataset(1))
		if _, err := g.ClipBox(0, 0, 2, 2, nil); !errors.Is(err, geo.ErrOneDimensional) {
			t.Errorf("ClipBox: %v, want ErrOneDimensional", err)
		}
		if _, err := g.ClipBox(0, 0, 2, 2, &geo.ClipOptions{AllowOneDimensional: true}); !errors.Is(err, geo.ErrCoordinateDimensions) {
			t.Errorf("ClipBox allowing one row: %v, want ErrCoordinateDimensions", err)
		}
	})

	t.Run("region", func(t *testing.T) {
		// Region writes leave out indexes, which such a coordinate is not.
		st := zarr.NewMemoryStore()
		if err := geo.Write(ctx, st, "", dataset(3), nil); err != nil {
			t.Fatal(err)
		}
		x, err := zarr.FromSlice([]uint64{1, 4}, []float64{-1, -2, -3, -4})
		if err != nil {
			t.Fatal(err)
		}
		sub := &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "x", Dims: []string{"y", "x"}, Data: &geo.Data{Values: x}}}}
		if err := geo.Write(ctx, st, "", sub, &geo.WriteOptions{Region: map[string][2]int{"y": {2, 3}}}); err != nil {
			t.Fatal(err)
		}
		ds, err := geo.Open(ctx, geo.StoreSource(st), "")
		if err != nil {
			t.Fatal(err)
		}
		d, err := ds.Variables["x"].Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := d.Float64s(); fmt.Sprint(got) != "[0 1 2 3 4 5 6 7 -1 -2 -3 -4]" {
			t.Errorf("x after the region write: %v", got)
		}
	})

	t.Run("refused", func(t *testing.T) {
		// xarray refuses a scalar named after a dimension, and Go also a
		// variable named after a dimension it does not have.
		for _, v := range []*geo.VariableSpec{floats(t, "x", []string{}), floats(t, "x", []string{"y"}, 3)} {
			spec := &geo.DatasetSpec{Variables: []*geo.VariableSpec{floats(t, "b", []string{"y", "x"}, 3, 4), v}}
			if err := geo.Write(ctx, zarr.NewMemoryStore(), "", spec, nil); err == nil {
				t.Errorf("x%v written", v.Dims)
			}
		}
	})
}

// writtenGrid writes a dataset and returns the grid of its variable b.
func writtenGrid(t *testing.T, spec *geo.DatasetSpec) *geo.Grid {
	t.Helper()
	st := zarr.NewMemoryStore()
	if err := geo.Write(t.Context(), st, "", spec, nil); err != nil {
		t.Fatal(err)
	}
	ds, err := geo.Open(t.Context(), geo.StoreSource(st), "")
	if err != nil {
		t.Fatal(err)
	}
	g, err := ds.Grid(t.Context(), "b")
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// gridErrors returns the errors of a grid's transform, resolution, bounds
// and a clip, by call.
func gridErrors(g *geo.Grid) map[string]error {
	out := map[string]error{}
	for _, recalc := range []bool{false, true} {
		_, err := g.Transform(recalc)
		out[fmt.Sprintf("Transform(%t)", recalc)] = err
		_, _, err = g.Resolution(recalc)
		out[fmt.Sprintf("Resolution(%t)", recalc)] = err
		_, _, _, _, err = g.Bounds(recalc)
		out[fmt.Sprintf("Bounds(%t)", recalc)] = err
	}
	_, err := g.ClipBox(0, 0, 2, 2, nil)
	out["ClipBox"] = err
	return out
}
