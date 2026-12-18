package consistency

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	geozarr "github.com/solomonsealed/geozarr-go"
	"github.com/solomonsealed/geozarr-go/cogsrc"
	zarr "github.com/solomonsealed/zarr-go"
	"github.com/solomonsealed/zarr-go/httpstore"
)

// TestCOG compares the GeoTIFFs of ../cogsrc/testdata (written by GDAL;
// see gen_cogs.py), opened through cogsrc, with rioxarray's open_rasterio
// and rasterio: the stored values, whole and in a window across tiles,
// the attributes, the coordinates, the grid mapping, the grid's transform,
// bounds and resolution, the CRS at a few cell centres, the values
// xarray's CF decoding gives, and each overview's transform and values.

const cogDir = "../cogsrc/testdata"

type pyCOG struct {
	Dims            []string             `json:"dims"`
	Values          wireArray            `json:"values"`
	Attrs           map[string]any       `json:"attrs"`
	Coords          map[string]wireArray `json:"coords"`
	SpatialRef      map[string]any       `json:"spatial_ref"`
	Transform       []jfloat             `json:"transform"`
	TransformRecalc []jfloat             `json:"transform_recalc"`
	Bounds          []jfloat             `json:"bounds"`
	Resolution      []jfloat             `json:"resolution"`
	CRS             *struct {
		XY     [][2]float64 `json:"xy"`
		LonLat [][2]float64 `json:"lonlat"`
	} `json:"crs"`
	Decoded   wireArray `json:"decoded"`
	Overviews []struct {
		Transform []jfloat  `json:"transform"`
		Values    wireArray `json:"values"`
	} `json:"overviews"`
}

func TestCOG(t *testing.T) {
	o := pythonOracle(t)
	ctx := context.Background()
	files, err := filepath.Glob(filepath.Join(cogDir, "*.tif"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no GeoTIFFs in %s: %v", cogDir, err)
	}
	st := zarr.NewLocalStoreReadOnly(cogDir)
	for _, path := range files {
		name := filepath.Base(path)
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			ds, err := cogsrc.Open(ctx, st, name, nil)
			if err != nil {
				t.Fatal(err)
			}
			v := ds.Variable(cogsrc.DataName)
			if v == nil {
				t.Fatalf("no %s in %v", cogsrc.DataName, ds.DataVars)
			}
			// The CF attributes Go decodes with, for Python to decode with.
			cf := []string{}
			for _, k := range []string{"_FillValue", "scale_factor", "add_offset"} {
				if _, ok := v.Encoding[k]; ok {
					cf = append(cf, k)
				}
			}
			sum := sha256.Sum256(b)
			var py pyCOG
			req := map[string]any{"path": cogDir + "/" + name, "sha256": hex.EncodeToString(sum[:]), "cf": cf}
			if err := o.call("open_cog", req, &py); err != nil {
				t.Fatal(err)
			}
			compareCOG(ctx, t, ds, v, &py)
			count("GeoTIFFs read", 1)
			count("GeoTIFF overviews read", len(py.Overviews))
		})
	}
}

// TestPublicCOG compares the public 70°N Copernicus DEM directly with rasterio.
// The miniature dem.tif exercises the same layout during offline replay.
func TestPublicCOG(t *testing.T) {
	if os.Getenv("GEOZARR_PYTHON") == "" || os.Getenv("GEOZARR_COG_LIVE") == "" || *record {
		t.Skip("set GEOZARR_COG_LIVE=1 in a live run to compare a public COG")
	}
	o := pythonOracle(t)
	ctx := t.Context()
	const base = "https://copernicus-dem-30m.s3.amazonaws.com/"
	const tile = "Copernicus_DSM_COG_10_N70_00_E023_00_DEM"
	const key = tile + "/" + tile + ".tif"
	st, err := httpstore.New(base, nil)
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cogsrc.Open(ctx, st, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	v := ds.Variable(cogsrc.DataName)
	if v == nil {
		t.Fatal("missing band_data")
	}
	grid, err := ds.Grid(ctx, cogsrc.DataName)
	if err != nil {
		t.Fatal(err)
	}
	transform, err := grid.Transform(false)
	if err != nil {
		t.Fatal(err)
	}
	crs, err := grid.CRS()
	if err != nil || crs == nil {
		t.Fatalf("CRS: %v (%v)", crs, err)
	}
	// Read across the 1024-pixel tile boundaries, and at the partial edge tile.
	for _, w := range []struct{ start, count []uint64 }{
		{[]uint64{1019, 1019}, []uint64{10, 10}},
		{[]uint64{3591, 1191}, []uint64{9, 9}},
	} {
		req := map[string]any{"path": base + key, "start": w.start, "count": w.count}
		var py struct {
			Shape     []uint64  `json:"shape"`
			CRS       string    `json:"crs"`
			Transform []jfloat  `json:"transform"`
			Nodata    *float64  `json:"nodata"`
			Values    wireArray `json:"values"`
		}
		if err := o.call("cog_window", req, &py); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(v.Shape, []uint64{3600, 1200}) || !slices.Equal(v.Shape, py.Shape) {
			t.Fatalf("shape %v, rasterio %v", v.Shape, py.Shape)
		}
		if crs.Code != "EPSG:4326" || crs.Code != py.CRS {
			t.Errorf("CRS %s, rasterio %s", crs.Code, py.CRS)
		}
		if !sameFloats(transform[:], py.Transform) {
			t.Errorf("transform %v, rasterio %v", transform, py.Transform)
		}
		fill, hasFill := v.Encoding["_FillValue"]
		if py.Nodata == nil {
			if hasFill {
				t.Errorf("nodata %v, rasterio none", fill)
			}
		} else if !hasFill || !jsonEqual(fill, *py.Nodata) {
			t.Errorf("nodata %v, rasterio %v", fill, *py.Nodata)
		}
		region, err := v.Array.Read(ctx, w.start, w.count)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(region.Shape, py.Values.Shape) {
			t.Errorf("window shape %v, rasterio %v", region.Shape, py.Values.Shape)
		}
		if err := sameData(&geozarr.Data{Values: region}, py.Values); err != nil {
			t.Errorf("window %v: %v", w.start, err)
		}
		t.Logf("window %v shape %v, CRS %s, transform %v, nodata %v", w.start, w.count, crs.Code, transform, fill)
	}
}

func compareCOG(ctx context.Context, t *testing.T, ds *geozarr.Dataset, v *geozarr.Variable, py *pyCOG) {
	t.Helper()
	// Dimensions: rioxarray's (band, y, x), without band for one band.
	shape := py.Values.Shape
	wantDims, wantShape := py.Dims, shape
	if shape[0] == 1 {
		wantDims, wantShape = py.Dims[1:], shape[1:]
	}
	if !slices.Equal(v.Dims, wantDims) || !slices.Equal(v.Shape, wantShape) {
		t.Fatalf("dims %v %v, Python %v %v", v.Dims, v.Shape, py.Dims, shape)
	}

	// Stored values, whole and in a window across tiles.
	nd, err := v.Array.ReadAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := sameData(&geozarr.Data{Values: nd}, py.Values); err != nil {
		t.Errorf("values: %v", err)
	}
	h, w := shape[1], shape[2]
	start, count := []uint64{h / 3, w / 3}, []uint64{(h + 1) / 2, (w + 1) / 2}
	if len(v.Dims) == 3 {
		start, count = append([]uint64{0}, start...), append([]uint64{shape[0]}, count...)
	}
	region, err := v.Array.Read(ctx, start, count)
	if err != nil {
		t.Fatal(err)
	}
	if err := sameData(&geozarr.Data{Values: region}, windowOf(py.Values, start[len(start)-2:], count[len(count)-2:])); err != nil {
		t.Errorf("values from %v, %v: %v", start, count, err)
	}

	// Decoded values.
	d, err := v.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := sameData(d, py.Decoded); err != nil {
		t.Errorf("decoded values: %v", err)
	}

	// Attributes, with the CF ones Open decodes. rioxarray adds
	// scale_factor 1 and add_offset 0 to every raster; cogsrc only when
	// the file has them.
	attrs := map[string]any{}
	for k, x := range v.Attributes {
		attrs[k] = x
	}
	for _, k := range []string{"_FillValue", "scale_factor", "add_offset"} {
		if x, ok := v.Encoding[k]; ok {
			attrs[k] = x
		}
	}
	if attrs["grid_mapping"] != "spatial_ref" {
		t.Errorf("grid_mapping %v", attrs["grid_mapping"])
	}
	delete(attrs, "grid_mapping")
	want := pyTokens(py.Attrs).(map[string]any)
	for k, def := range map[string]float64{"scale_factor": 1, "add_offset": 0} {
		if _, ok := attrs[k]; !ok && jsonEqual(want[k], def) {
			delete(want, k)
		}
	}
	if !jsonEqual(attrs, want) {
		t.Errorf("attributes\n  Go     %v\n  Python %v", attrs, want)
	}

	// Coordinates.
	for _, name := range []string{"x", "y", "band"} {
		c, ok := py.Coords[name]
		if name == "band" && len(v.Dims) == 2 {
			if ds.Variable("band") != nil {
				t.Error("a band coordinate for one band")
			}
			continue
		}
		gv := ds.Variable(name)
		if !ok || gv == nil {
			t.Errorf("coordinate %s: Go %v, Python %v", name, gv != nil, ok)
			continue
		}
		nd, err := gv.Array.ReadAll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := sameData(&geozarr.Data{Values: nd}, c); err != nil {
			t.Errorf("coordinate %s: %v", name, err)
		}
	}

	// The grid mapping: as rioxarray writes it for a CRS geozarr-go
	// writes; otherwise the same GeoTransform, with the CRS compared below.
	sr := ds.Variable("spatial_ref")
	if sr == nil || !sr.Coord {
		t.Fatal("no spatial_ref coordinate")
	}
	wantSR := pyTokens(py.SpatialRef).(map[string]any)
	if _, ok := sr.Attributes["crs_wkt"]; ok || py.CRS == nil {
		if !jsonEqual(sr.Attributes, wantSR) {
			t.Errorf("spatial_ref\n  Go     %v\n  Python %v", sr.Attributes, wantSR)
		}
	} else if sr.Attributes["GeoTransform"] != wantSR["GeoTransform"] {
		t.Errorf("GeoTransform %v, Python %v", sr.Attributes["GeoTransform"], wantSR["GeoTransform"])
	}

	// The grid.
	g, err := ds.Grid(ctx, cogsrc.DataName)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what   string
		get    func() ([]float64, error)
		python []jfloat
	}{
		{"transform", func() ([]float64, error) { a, err := g.Transform(false); return a[:], err }, py.Transform},
		{"transform with recalc", func() ([]float64, error) { a, err := g.Transform(true); return a[:], err }, py.TransformRecalc},
		{"bounds", func() ([]float64, error) { a, b, c, d, err := g.Bounds(false); return []float64{a, b, c, d}, err }, py.Bounds},
		{"resolution", func() ([]float64, error) { a, b, err := g.Resolution(false); return []float64{a, b}, err }, py.Resolution},
	} {
		got, err := c.get()
		if err != nil || !sameFloats(got, c.python) {
			t.Errorf("%s %v (%v), Python %v", c.what, got, err, c.python)
		}
	}
	crs, err := g.CRS()
	switch {
	case err != nil:
		t.Errorf("CRS: %v", err)
	case py.CRS == nil:
		if crs != nil {
			t.Errorf("CRS %v, Python none", crs)
		}
	case crs == nil:
		t.Error("no CRS")
	default:
		// The CRS's own geographic coordinates of a few cell centres.
		for i, p := range py.CRS.XY {
			lon, lat, err := crs.Inverse(p[0], p[1])
			ll := py.CRS.LonLat[i]
			if err := samePoint(lon, lat, err, [2]*float64{&ll[0], &ll[1]}, 1e-9); err != nil {
				t.Errorf("CRS %s at (%v, %v): %v", crs, p[0], p[1], err)
			}
		}
	}

	// Overviews.
	ms, err := ds.Multiscales()
	if err != nil {
		t.Fatal(err)
	}
	if len(py.Overviews) == 0 {
		if ms != nil {
			t.Errorf("multiscales %v, Python no overviews", ms.Layout)
		}
		return
	}
	if ms == nil || len(ms.Layout) != len(py.Overviews)+1 || ms.Layout[0].Asset != "." {
		t.Fatalf("multiscales %v, Python %d overviews", ms, len(py.Overviews))
	}
	for i, ov := range py.Overviews {
		l := ms.Layout[i+1]
		lds, err := ds.OpenLevel(ctx, l)
		if err != nil {
			t.Fatal(err)
		}
		nd, err := lds.Variable(cogsrc.DataName).Array.ReadAll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := sameData(&geozarr.Data{Values: nd}, ov.Values); err != nil {
			t.Errorf("overview %d: %v", i, err)
		}
		lg, err := lds.Grid(ctx, cogsrc.DataName)
		if err != nil {
			t.Fatal(err)
		}
		if lg.Stored == nil || !sameFloats(lg.Stored[:], ov.Transform) || !sameFloats(l.Spatial.Transform, ov.Transform) {
			t.Errorf("overview %d transform %v, layout %v, Python %v", i, lg.Stored, l.Spatial.Transform, ov.Transform)
		}
	}
}

func sameFloats(got []float64, want []jfloat) bool {
	if len(got) != len(want) {
		return false
	}
	for i, x := range got {
		if !sameFloat(x, float64(want[i])) {
			return false
		}
	}
	return true
}

// windowOf cuts a window of rows and columns out of a (band, y, x) array
// on the wire.
func windowOf(a wireArray, start, count []uint64) wireArray {
	raw, _ := base64.StdEncoding.DecodeString(a.Data)
	nb, h, w := a.Shape[0], a.Shape[1], a.Shape[2]
	size := uint64(len(raw)) / (nb * h * w)
	var out []byte
	for b := range nb {
		for y := start[0]; y < start[0]+count[0]; y++ {
			i := ((b*h+y)*w + start[1]) * size
			out = append(out, raw[i:i+count[1]*size]...)
		}
	}
	return wireArray{DType: a.DType, Shape: []uint64{nb, count[0], count[1]}, Data: base64.StdEncoding.EncodeToString(out)}
}

// jsonEqual compares attribute values as Python's JSON holds them: ints
// and floats apart, numbers by value, NaN equal to NaN.
func jsonEqual(a, b any) bool {
	return reflect.DeepEqual(jsonCanon(a), jsonCanon(b))
}

func jsonCanon(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = jsonCanon(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = jsonCanon(e)
		}
		return out
	case json.Number:
		if !strings.ContainsAny(string(x), ".eE") {
			return "int:" + string(x)
		}
		f, _ := x.Float64()
		return jsonCanon(f)
	case int64:
		return fmt.Sprintf("int:%d", x)
	case uint64:
		return fmt.Sprintf("int:%d", x)
	case float64:
		if math.IsNaN(x) {
			return "float:NaN"
		}
		return fmt.Sprintf("float:%v", x)
	}
	return v
}
