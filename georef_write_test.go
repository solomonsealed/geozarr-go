package geozarr_test

import (
	"fmt"
	"strings"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// floats is a variable of float64 values of a shape.
func floats(t *testing.T, name string, dims []string, shape ...uint64) *geo.VariableSpec {
	t.Helper()
	n := uint64(1)
	for _, s := range shape {
		n *= s
	}
	values := make([]float64, n)
	for i := range values {
		values[i] = float64(i)
	}
	a, err := zarr.FromSlice(shape, values)
	if err != nil {
		t.Fatal(err)
	}
	return &geo.VariableSpec{Name: name, Dims: dims, Data: &geo.Data{Values: a}}
}

// band4x4 is a 4×4 band with x and y coordinates, and the variables given.
func band4x4(t *testing.T, more ...*geo.VariableSpec) *geo.DatasetSpec {
	return &geo.DatasetSpec{Variables: append([]*geo.VariableSpec{
		floats(t, "x", []string{"x"}, 4),
		floats(t, "y", []string{"y"}, 4),
		floats(t, "band", []string{"y", "x"}, 4, 4),
	}, more...)}
}

// layout describes a dataset's variables: names, dimensions, values,
// coordinates and grid mappings.
func layout(ds *geo.DatasetSpec) string {
	var b strings.Builder
	for _, v := range ds.Variables {
		fmt.Fprintf(&b, "%s%v %p coord=%t gm=%v; ", v.Name, v.Dims, v.Data, v.Coord, v.Encoding["grid_mapping"])
	}
	fmt.Fprintf(&b, "gm=%v", ds.Encoding["grid_mapping"])
	return b.String()
}

// WriteCRS and WriteTransform refuse grid mapping names that would replace
// data, leaving the dataset as it was, and still refresh grid mappings.
func TestGridMappingNames(t *testing.T) {
	utm, err := geo.CRSFromCode("EPSG:32633")
	if err != nil {
		t.Fatal(err)
	}
	transform := geo.Affine{10, 0, 500000, 0, -10, 5000000}
	writes := map[string]func(*geo.DatasetSpec, string) error{
		"WriteCRS": func(ds *geo.DatasetSpec, gm string) error { return ds.WriteCRS(utm, &geo.GeoOptions{GridMapping: gm}) },
		"WriteTransform": func(ds *geo.DatasetSpec, gm string) error {
			return ds.WriteTransform(transform, &geo.GeoOptions{GridMapping: gm})
		},
	}
	scalar := func(name string, coord bool, attrs ...any) *geo.VariableSpec {
		v := floats(t, name, []string{})
		v.Coord, v.Attrs = coord, geo.NewAttrs(attrs...)
		return v
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			for _, c := range []struct {
				gm string
				ds *geo.DatasetSpec
			}{
				{"band", band4x4(t)},                                         // a data variable
				{"x", band4x4(t)},                                            // a dimension coordinate
				{"t", band4x4(t, scalar("t", false))},                        // a scalar data variable
				{"lat", band4x4(t, floats(t, "lat", []string{"y"}, 4))},      // a coordinate of other dimensions
				{"y", &geo.DatasetSpec{Variables: band4x4(t).Variables[2:]}}, // a dimension without a coordinate
			} {
				before := layout(c.ds)
				if err := write(c.ds, c.gm); err == nil {
					t.Errorf("grid mapping %q accepted", c.gm)
				}
				if after := layout(c.ds); after != before {
					t.Errorf("grid mapping %q changed the dataset:\n%s\n%s", c.gm, before, after)
				}
			}
			for _, c := range []struct {
				gm string
				ds *geo.DatasetSpec
			}{
				{"spatial_ref", band4x4(t)},                                               // a new one
				{"crs", band4x4(t, scalar("crs", true))},                                  // a scalar coordinate
				{"spatial_ref", band4x4(t, scalar("spatial_ref", false, "crs_wkt", "x"))}, // a grid mapping stored as data
			} {
				if err := write(c.ds, c.gm); err != nil {
					t.Errorf("grid mapping %q: %v", c.gm, err)
					continue
				}
				// Again, refreshing it.
				if err := write(c.ds, c.gm); err != nil {
					t.Errorf("refreshing grid mapping %q: %v", c.gm, err)
				}
				if v := c.ds.Variable(c.gm); v == nil || !v.Coord || len(v.Dims) != 0 {
					t.Errorf("grid mapping %q: %+v", c.gm, v)
				}
				if v := c.ds.Variable("band"); v == nil || v.Encoding["grid_mapping"] != c.gm || len(v.Dims) != 2 {
					t.Errorf("band after grid mapping %q: %+v", c.gm, v)
				}
			}
		})
	}
}

// Datasets xarray cannot hold are refused with the variable, dimensions
// and shape at fault, by every function that takes one.
func TestInconsistentDimensionsRefused(t *testing.T) {
	ctx := t.Context()
	utm, err := geo.CRSFromCode("EPSG:32633")
	if err != nil {
		t.Fatal(err)
	}
	transform := geo.Affine{10, 0, 500000, 0, -10, 5000000}
	calls := map[string]func(*geo.DatasetSpec) error{
		"Write":               func(ds *geo.DatasetSpec) error { return geo.Write(ctx, zarr.NewMemoryStore(), "", ds, nil) },
		"WriteCRS":            func(ds *geo.DatasetSpec) error { return ds.WriteCRS(utm, nil) },
		"WriteCRS Zarr":       func(ds *geo.DatasetSpec) error { return ds.WriteCRS(utm, &geo.GeoOptions{Zarr: true}) },
		"WriteTransform":      func(ds *geo.DatasetSpec) error { return ds.WriteTransform(transform, nil) },
		"WriteTransform Zarr": func(ds *geo.DatasetSpec) error { return ds.WriteTransform(transform, &geo.GeoOptions{Zarr: true}) },
		"BuildPyramid": func(ds *geo.DatasetSpec) error {
			_, err := geo.BuildPyramid(ds, &geo.PyramidOptions{Levels: 2})
			return err
		},
		"BuildPyramid (average)": func(ds *geo.DatasetSpec) error {
			_, err := geo.BuildPyramid(ds, &geo.PyramidOptions{Levels: 2, Resampling: "average"})
			return err
		},
	}
	threeNames := band4x4(t)
	threeNames.Variables[2].Dims = []string{"t", "y", "x"}
	oneName := band4x4(t)
	oneName.Variables[2].Dims = []string{"y"}
	short := band4x4(t, floats(t, "lat", []string{"y"}, 3))
	named := band4x4(t)
	named.Variables[0] = floats(t, "x", []string{"y"}, 4) // not x's coordinate
	for _, c := range []struct {
		name string
		ds   *geo.DatasetSpec
		want []string
	}{
		{"three names for two axes", threeNames, []string{`"band"`, "[t y x]", "[4 4]"}},
		{"one name for two axes", oneName, []string{`"band"`, "[y]", "[4 4]"}},
		{"two lengths", short, []string{`"y"`, "4", "3", `"lat"`}},
		{"a dimension's name", named, []string{`"x"`, "[y]"}},
	} {
		for call, f := range calls {
			err := func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("panic: %v", r)
					}
				}()
				return f(c.ds)
			}()
			if err == nil || strings.HasPrefix(err.Error(), "panic") {
				t.Errorf("%s: %s = %v, want an error", c.name, call, err)
				continue
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%s: %s: %q does not say %s", c.name, call, err, w)
				}
			}
		}
	}
}
