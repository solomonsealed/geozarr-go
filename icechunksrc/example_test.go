package icechunksrc_test

import (
	"context"
	"fmt"

	geozarr "github.com/solomonsealed/geozarr-go"
	"github.com/solomonsealed/geozarr-go/icechunksrc"
	icechunk "github.com/solomonsealed/icechunk-go"
	"github.com/solomonsealed/icechunk-go/storage"
	"github.com/solomonsealed/icechunk-go/storage/httpstore"
	zarr "github.com/solomonsealed/zarr-go"
)

// A public repository, dynamical.org's GFS forecast, read anonymously. (It
// reads over the network, so go test only compiles it.)
func ExampleOpen() {
	ctx := context.Background()
	st := httpstore.NewS3(storage.S3Config{
		Bucket: "dynamical-noaa-gfs", Prefix: "noaa-gfs-forecast/v0.2.7.icechunk/",
		Region: "us-west-2", Anonymous: true,
	}, &httpstore.Options{NotFoundStatus: []int{403}})
	repo, err := icechunk.Open(ctx, st, nil)
	if err != nil {
		panic(err)
	}
	session, err := repo.ReadonlySession(ctx, icechunk.AtBranch("main"))
	if err != nil {
		panic(err)
	}
	ds, err := icechunksrc.Open(ctx, session, "")
	if err != nil {
		panic(err)
	}
	fmt.Println(ds.Variable("temperature_2m").Dims)
}

// A dataset written to a new repository as icechunk.xarray.to_icechunk
// writes it, then committed.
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
			{Name: "b02", Dims: []string{"y", "x"}, Data: &geozarr.Data{Values: b02}},
		},
	}

	// Or any icechunk-go storage: storage.NewLocal("b02.icechunk"), ...
	repo, err := icechunk.Create(ctx, storage.NewMemory(nil), nil)
	if err != nil {
		panic(err)
	}
	w, err := repo.WritableSession(ctx, "main")
	if err != nil {
		panic(err)
	}
	if err := icechunksrc.Write(ctx, w, "", ds, nil); err != nil {
		panic(err)
	}
	if _, err := w.Commit(ctx, "Sentinel-2 B02", nil); err != nil {
		panic(err)
	}

	s, err := repo.ReadonlySession(ctx, icechunk.AtBranch("main"))
	if err != nil {
		panic(err)
	}
	written, err := icechunksrc.Open(ctx, s, "")
	if err != nil {
		panic(err)
	}
	fmt.Println(written.Attributes["title"], written.DataVars, written.Dims)
	// Output:
	// Sentinel-2 B02 [b02] map[x:4 y:2]
}
