package geozarr_test

import (
	"context"
	"encoding/json"
	"fmt"

	geozarr "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// The examples below are the README's quick start, with stores in memory
// where the README uses local ones.

// Two months of daily 2 m temperatures on a 4×3 latitude-longitude grid,
// with CF-encoded times, as an ERA5 extract.
func weatherStore(ctx context.Context) zarr.Store {
	store := zarr.NewMemoryStore()
	zarr.CreateGroup(ctx, store, "", zarr.GroupSpec{}, nil)
	coord := func(name string, attrs map[string]any, nd *zarr.NDArray) {
		a, _ := zarr.CreateArray(ctx, store, name, zarr.ArraySpec{Shape: nd.Shape, DataType: nd.DataType.Name, DimensionNames: []string{name}, Attributes: attrs}, nil)
		a.Write(ctx, []uint64{0}, nd)
	}
	days := make([]int64, 61) // May 15 to July 14
	for i := range days {
		days[i] = int64(i)
	}
	times, _ := zarr.FromSlice([]uint64{61}, days)
	lat, _ := zarr.FromSlice([]uint64{4}, []float64{45.75, 45.5, 45.25, 45})
	lon, _ := zarr.FromSlice([]uint64{3}, []float64{12, 12.25, 12.5})
	coord("time", map[string]any{"units": "days since 2024-05-15", "calendar": "proleptic_gregorian"}, times)
	coord("latitude", nil, lat)
	coord("longitude", nil, lon)
	zarr.CreateArray(ctx, store, "t2m", zarr.ArraySpec{Shape: []uint64{61, 4, 3}, DataType: "float32", DimensionNames: []string{"time", "latitude", "longitude"}, Attributes: map[string]any{
		"units": "K", "long_name": "2 metre temperature",
	}}, nil)
	return store
}

// A Sentinel-2 band on a 1000×1000 grid of 10 m cells in UTM zone 33N,
// with x and y coordinates and its CRS in a CF grid mapping, as rioxarray
// writes them.
func sentinel2Store(ctx context.Context) zarr.Store {
	store := zarr.NewMemoryStore()
	zarr.CreateGroup(ctx, store, "", zarr.GroupSpec{}, nil)
	coord := func(name string, start, step float64) {
		values := make([]float64, 1000)
		for i := range values {
			values[i] = start + step*float64(i)
		}
		a, _ := zarr.CreateArray(ctx, store, name, zarr.ArraySpec{Shape: []uint64{1000}, DataType: "float64", DimensionNames: []string{name}}, nil)
		nd, _ := zarr.FromSlice([]uint64{1000}, values)
		a.Write(ctx, []uint64{0}, nd)
	}
	coord("x", 500005, 10)
	coord("y", 4999995, -10)
	zarr.CreateArray(ctx, store, "spatial_ref", zarr.ArraySpec{Shape: []uint64{}, DataType: "int64", Attributes: map[string]any{
		"spatial_ref": "EPSG:32633",
	}}, nil)
	zarr.CreateArray(ctx, store, "b02", zarr.ArraySpec{Shape: []uint64{1000, 1000}, ChunkShape: []uint64{500, 500}, DataType: "uint16", DimensionNames: []string{"y", "x"}, Attributes: map[string]any{
		"coordinates": "spatial_ref", "grid_mapping": "spatial_ref",
	}}, nil)
	return store
}

// The b02 band of a 4×4 grid of 10 m cells, as a multiscales pyramid of
// three levels: 10, 20 and 40 m.
func pyramidStore(ctx context.Context) zarr.Store {
	x, _ := zarr.FromSlice([]uint64{4}, []float64{500005, 500015, 500025, 500035})
	y, _ := zarr.FromSlice([]uint64{4}, []float64{4999995, 4999985, 4999975, 4999965})
	b02, _ := zarr.FromSlice([]uint64{4, 4}, make([]float64, 16))
	ds := &geozarr.DatasetSpec{Variables: []*geozarr.VariableSpec{
		{Name: "x", Dims: []string{"x"}, Data: &geozarr.Data{Values: x}},
		{Name: "y", Dims: []string{"y"}, Data: &geozarr.Data{Values: y}},
		{Name: "b02", Dims: []string{"y", "x"}, Data: &geozarr.Data{Values: b02}},
	}}
	utm, _ := geozarr.CRSFromCode("EPSG:32633")
	ds.WriteCRS(utm, nil)
	p, _ := geozarr.BuildPyramid(ds, &geozarr.PyramidOptions{Levels: 3, Resampling: "average"})
	store := zarr.NewMemoryStore()
	p.Write(ctx, store, "", nil)
	return store
}

// A variable decoded as xarray decodes it, and selected by label as
// Dataset.sel selects.
func ExampleDataset_Sel() {
	ctx := context.Background()
	store := weatherStore(ctx) // or any zarr-go store: zarr.NewLocalStore("era5.zarr"), httpstore.NewS3(...), ...
	ds, err := geozarr.Open(ctx, geozarr.StoreSource(store), "")
	if err != nil {
		panic(err)
	}

	// Variables, decoded as xarray decodes them.
	t2m := ds.Variable("t2m")
	fmt.Println(t2m.Dims, t2m.Shape, t2m.DataType(), t2m.Attributes["units"])

	// Label-based selection, as Dataset.sel: June 2024...
	sel, err := ds.Sel(ctx, map[string]any{
		"time": geozarr.LabelSlice{Start: "2024-06-01", Stop: "2024-06-30"},
	}, nil)
	if err != nil {
		panic(err)
	}
	// ...at the latitude nearest to 45.2.
	near, err := ds.Sel(ctx, map[string]any{"latitude": 45.2}, &geozarr.SelOptions{Method: "nearest"})
	if err != nil {
		panic(err)
	}
	sel["latitude"] = near["latitude"]
	data, err := t2m.Read(ctx, t2m.Selectors(sel)...) // data.Values is a *zarr.NDArray
	if err != nil {
		panic(err)
	}
	fmt.Println(sel["time"], sel["latitude"], data.Shape)
	// Output:
	// [time latitude longitude] [61 4 3] float32 K
	// {17 47 1} 2 [30 3]
}

// A variable's georeferencing as rioxarray finds it, and the cells of a
// longitude/latitude box as rioxarray's clip_box selects them.
func ExampleDataset_Grid() {
	ctx := context.Background()
	store := sentinel2Store(ctx) // or zarr.NewLocalStore("sentinel2.zarr"), ...
	ds, err := geozarr.Open(ctx, geozarr.StoreSource(store), "")
	if err != nil {
		panic(err)
	}

	// Georeferencing, as rioxarray finds it.
	grid, err := ds.Grid(ctx, "b02")
	if err != nil {
		panic(err)
	}
	crs, err := grid.CRS()
	if err != nil {
		panic(err)
	}
	transform, err := grid.Transform(true)
	if err != nil {
		panic(err)
	}
	minx, miny, maxx, maxy, err := grid.Bounds(false)
	if err != nil {
		panic(err)
	}
	fmt.Println(crs.Code, transform, minx, miny, maxx, maxy)

	// The cells of a longitude/latitude box, as rioxarray's clip_box selects them.
	wgs84, err := geozarr.CRSFromCode("EPSG:4326")
	if err != nil {
		panic(err)
	}
	w, err := grid.ClipBox(15.02, 45.11, 15.06, 45.14, &geozarr.ClipOptions{CRS: wgs84})
	if err != nil {
		panic(err)
	}
	block, err := ds.Variable("b02").Read(ctx, grid.Selectors(w)...)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%+v %v\n", w, block.Shape)
	// Output:
	// EPSG:32633 [10 0 500000 0 -10 5e+06] 500000 4.99e+06 510000 5e+06
	// {RowStart:149 RowStop:483 ColStart:157 ColStop:472} [334 315]
}

// The level of a multiscales pyramid to read for a resolution.
func ExampleDataset_Multiscales() {
	ctx := context.Background()
	store := pyramidStore(ctx) // or zarr.NewLocalStore("b02-pyramid.zarr"), ...
	ds, err := geozarr.Open(ctx, geozarr.StoreSource(store), "")
	if err != nil {
		panic(err)
	}

	// Multiscales: the coarsest level with cells of 30 m or less.
	ms, err := ds.Multiscales()
	if err != nil {
		panic(err)
	}
	if ms == nil {
		panic("no multiscales layout")
	}
	level, err := ms.LevelFor(30)
	if err != nil {
		panic(err)
	}
	r20m, err := ds.OpenLevel(ctx, *level)
	if err != nil {
		panic(err)
	}
	fmt.Println(level.Asset, r20m.Dims)
	// Output:
	// 1 map[x:2 y:2]
}

// A dataset written as xarray's to_zarr writes it, with its CRS recorded as
// rioxarray's write_crs records it, then a multiscales pyramid of it.
func ExampleWrite() {
	ctx := context.Background()
	x, _ := zarr.FromSlice([]uint64{4}, []float64{500005, 500015, 500025, 500035})
	y, _ := zarr.FromSlice([]uint64{2}, []float64{4999995, 4999985})
	b02, _ := zarr.FromSlice([]uint64{2, 4}, []float64{0.1, 0.12, 0.09, 0.11, 0.1, 0.13, 0.12, 0.08})
	ds := &geozarr.DatasetSpec{
		Attrs: geozarr.NewAttrs("title", "Sentinel-2 B02"),
		Variables: []*geozarr.VariableSpec{
			{Name: "x", Dims: []string{"x"}, Data: &geozarr.Data{Values: x}},
			{Name: "y", Dims: []string{"y"}, Data: &geozarr.Data{Values: y}},
			{Name: "b02", Dims: []string{"y", "x"}, Data: &geozarr.Data{Values: b02},
				Encoding: map[string]any{"dtype": "uint16", "scale_factor": 0.0001, "_FillValue": 0}},
		},
	}
	utm, err := geozarr.CRSFromCode("EPSG:32633")
	if err != nil {
		panic(err)
	}
	// A spatial_ref grid mapping, as rioxarray's write_crs.
	if err := ds.WriteCRS(utm, nil); err != nil {
		panic(err)
	}
	store := zarr.NewMemoryStore() // or zarr.NewLocalStore("b02.zarr"), ...
	// As ds.to_zarr("b02.zarr").
	if err := geozarr.Write(ctx, store, "", ds, nil); err != nil {
		panic(err)
	}

	// A multiscales pyramid: levels "0" and "1", the second averaging 2×2
	// cells of the first.
	p, err := geozarr.BuildPyramid(ds, &geozarr.PyramidOptions{Levels: 2, Resampling: "average"})
	if err != nil {
		panic(err)
	}
	pyramid := zarr.NewMemoryStore() // or zarr.NewLocalStore("b02-pyramid.zarr"), ...
	if err := p.Write(ctx, pyramid, "", nil); err != nil {
		panic(err)
	}

	b, _, _ := store.Get(ctx, "b02/zarr.json", zarr.ByteRange{})
	var doc struct {
		DataType   string         `json:"data_type"`
		Attributes map[string]any `json:"attributes"`
	}
	json.Unmarshal(b, &doc)
	fmt.Println(doc.DataType, doc.Attributes["scale_factor"], doc.Attributes["grid_mapping"])
	m, err := geozarr.ReadMultiscales(p.Attrs.Map()) // the levels laid out
	if err != nil {
		panic(err)
	}
	for _, l := range m.Layout {
		fmt.Println(l.Asset, l.Spatial.Shape, l.Spatial.Transform)
	}
	// Output:
	// uint16 0.0001 spatial_ref
	// 0 [2 4] [10 0 500000 0 -10 5e+06]
	// 1 [1 2] [20 0 500000 0 -20 5e+06]
}
