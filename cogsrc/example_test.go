package cogsrc_test

import (
	"context"
	"fmt"

	"github.com/solomonsealed/geozarr-go/cogsrc"
	zarr "github.com/solomonsealed/zarr-go"
	"github.com/solomonsealed/zarr-go/httpstore"
)

// A Copernicus DEM tile, read over HTTP: Open fetches the file's header,
// and a read only the tiles it touches. (It reads over the network, so go
// test only compiles it.)
func ExampleOpen() {
	ctx := context.Background()
	st, err := httpstore.New("https://copernicus-dem-30m.s3.amazonaws.com", nil)
	if err != nil {
		panic(err)
	}
	const tile = "Copernicus_DSM_COG_10_N70_00_E020_00_DEM"
	ds, err := cogsrc.Open(ctx, st, tile+"/"+tile+".tif", nil)
	if err != nil {
		panic(err)
	}
	grid, err := ds.Grid(ctx, cogsrc.DataName)
	if err != nil {
		panic(err)
	}
	w, err := grid.ClipBox(20.2, 70.4, 20.3, 70.5, nil)
	if err != nil {
		panic(err)
	}
	heights, err := ds.Variable(cogsrc.DataName).Read(ctx, grid.Selectors(w)...)
	if err != nil {
		panic(err)
	}
	fmt.Println(heights.Shape)
}

// A COG's pixels, georeferencing and overviews: a small copy of a
// Copernicus DEM tile, in float32 with cells three times taller than wide.
func ExampleOpen_overviews() {
	ctx := context.Background()
	st := zarr.NewLocalStoreReadOnly("testdata")
	ds, err := cogsrc.Open(ctx, st, "dem.tif", nil)
	if err != nil {
		panic(err)
	}
	dem := ds.Variable(cogsrc.DataName)
	fmt.Println(dem.Dims, dem.Shape, dem.DataType(), dem.Attributes["AREA_OR_POINT"])

	grid, err := ds.Grid(ctx, cogsrc.DataName)
	if err != nil {
		panic(err)
	}
	crs, err := grid.CRS()
	if err != nil {
		panic(err)
	}
	fmt.Println(crs.Code, grid.Stored)

	// The overviews, as a multiscales layout: the coarsest with cells of
	// 0.002° or less.
	ms, err := ds.Multiscales()
	if err != nil {
		panic(err)
	}
	level, err := ms.LevelFor(0.002)
	if err != nil {
		panic(err)
	}
	ov, err := ds.OpenLevel(ctx, *level)
	if err != nil {
		panic(err)
	}
	fmt.Println(len(ms.Layout), level.Asset, ov.Variable(cogsrc.DataName).Shape)
	// Output:
	// [y x] [180 60] float32 Point
	// EPSG:4326 &[0.0008333333333333334 0 19.999583333333334 0 -0.0002777777777777778 70.05013888888888]
	// 3 1 [90 30]
}
