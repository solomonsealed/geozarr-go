# geozarr-go

Read and write geospatial Zarr datasets (GeoZarr) in Go, the way the Python
stack does. It builds on [zarr-go](https://github.com/solomonsealed/zarr-go),
which handles the Zarr format, and covers the geospatial layers above it:

- **datasets** opened as `xarray.open_zarr` opens them, with CF decoding
  (masks, scale and offset, times in every CF calendar) and label-based
  selection (`sel`), and written as `Dataset.to_zarr` writes them, byte for
  byte;
- **the Zarr conventions** GeoZarr builds on (`proj`, `spatial`,
  `multiscales`), read, validated and written as zarr-cm does;
- **coordinate reference systems** from EPSG codes, WKT, PROJJSON, PROJ
  strings and CF grid mappings, with PROJ's projections, through
  [geodesy-go](https://github.com/solomonsealed/geodesy-go);
- **grid georeferencing** as rioxarray does it: spatial dimensions, CRS,
  affine transform, bounds, and `clip_box`, read, and written as
  `write_crs` and `write_transform` write them;
- **multiscales** pyramids: opening levels and choosing one for a
  resolution, and building and writing pyramids;
- **Icechunk** repositories, read and committed to, through
  [icechunk-go](https://github.com/solomonsealed/icechunk-go);
- **GeoTIFFs and Cloud Optimized GeoTIFFs**, read as datasets as rioxarray
  opens them, through [geotiff-go](https://github.com/solomonsealed/geotiff-go).

It is pure Go, with no PROJ or GDAL.

Every one of these is checked against the Python libraries it reimplements
(xarray, pandas, cftime, NumPy, zarr-python, zarr-cm, pyproj, rioxarray,
rasterio and icechunk-python), on random cases and on public datasets. See
[consistency](consistency/README.md).

```sh
go get github.com/solomonsealed/geozarr-go
```

```go
import geozarr "github.com/solomonsealed/geozarr-go"
```

## Quick start

Each snippet below comes from an example in [example_test.go](example_test.go),
[icechunksrc/example_test.go](icechunksrc/example_test.go) or
[cogsrc/example_test.go](cogsrc/example_test.go), with a local store where
the example uses one in memory. `go test` runs the examples, except the
ones that read over the network, which it only compiles.

A dataset, decoded and selected as xarray does
([`ExampleDataset_Sel`](example_test.go)):

```go
ctx := context.Background()
store := zarr.NewLocalStore("era5.zarr") // any zarr-go store: httpstore.NewS3(...), ...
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
```

Its georeferencing, as rioxarray finds it
([`ExampleDataset_Grid`](example_test.go)):

```go
ctx := context.Background()
store := zarr.NewLocalStore("sentinel2.zarr")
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
```

A level of a multiscales pyramid
([`ExampleDataset_Multiscales`](example_test.go)):

```go
ctx := context.Background()
store := zarr.NewLocalStore("b02-pyramid.zarr")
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
```

An Icechunk repository ([`ExampleOpen`](icechunksrc/example_test.go)):

```go
import (
	icechunk "github.com/solomonsealed/icechunk-go"
	"github.com/solomonsealed/icechunk-go/storage"
	"github.com/solomonsealed/icechunk-go/storage/httpstore"
	"github.com/solomonsealed/geozarr-go/icechunksrc"
)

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
```

Writing a dataset and a pyramid of it ([`ExampleWrite`](example_test.go)):

```go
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
store := zarr.NewLocalStore("b02.zarr")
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
pyramid := zarr.NewLocalStore("b02-pyramid.zarr")
if err := p.Write(ctx, pyramid, "", nil); err != nil {
	panic(err)
}
```

The same dataset to a new Icechunk repository, as
`icechunk.xarray.to_icechunk` writes it, then committed
([`ExampleWrite`](icechunksrc/example_test.go)):

```go
repo, err := icechunk.Create(ctx, storage.NewLocal("b02.icechunk"), nil)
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
```

A Cloud Optimized GeoTIFF, read over HTTP as a dataset by the `cogsrc`
package ([`ExampleOpen`](cogsrc/example_test.go)):

```go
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
```

## Features

### Datasets

`Open` reads a group as `xarray.open_zarr` (xarray 2026.9) does:

- Zarr v3 dimensions come from `dimension_names`, and Zarr v2 dimensions from
  `_ARRAY_DIMENSIONS`.
- Consolidated metadata is used when present.
- Coordinates are the variables named after one of their dimensions, and
  the variables `coordinates` attributes name. Only 1-D ones are indexes:
  a curvilinear grid's `x(y, x)` is a coordinate, and `Sel` refuses `x`.
- NCZarr's hidden attributes are dropped.
- Dimension sizes that conflict, or arrays without dimension names, are
  refused as xarray refuses them.
- A fill value that cannot be decoded is an error of reading its variable,
  where xarray can refuse the whole dataset.

Each variable's `Read` and `ReadRegion` decode values as
`decode_cf_variable` does:

- `_FillValue` and `missing_value` masks, `_Unsigned`, `scale_factor` and
  `add_offset`, with xarray's choice of float type;
- times with pandas' nanosecond rules, or cftime's in the `standard`,
  `proleptic_gregorian`, `julian`, `noleap`, `all_leap`, `360_day` and
  `tai` calendars (returned as `Date` values when they do not fit
  `datetime64[ns]`), counted from a reference date with any offset the CF
  conventions allow (`hours since 2000-01-01 00:00 -6:00`);
- timedeltas and booleans.

`Sel` looks labels up as `Dataset.sel` does through pandas indexes:

- scalars, lists and `LabelSlice` slices (with steps, on increasing,
  decreasing and unsorted indexes);
- partial date strings;
- duplicate labels;
- the `nearest`, `pad` and `backfill` methods, with tolerances.

Integer labels compare exactly over the whole `int64` and `uint64` range,
and `nearest` and tolerances measure distances exactly, where pandas
computes them in the index's integer type and they wrap around (on an
unsigned index `[0, 10]`, pandas finds 10 nearest to 1). A `Dataset` can
select from several goroutines; each index is read once.

### Conventions

`ProjConvention`, `SpatialConvention` and `MultiscalesConvention` handle
every revision zarr-cm (0.5) knows, from the `refs/tags/v1` schemas to v0.1:

- detect and validate declarations and properties, of a node's attributes or
  its whole metadata document;
- create, insert and extract them, with zarr-cm's errors.

`ReadProj`, `ReadSpatial` and `ReadMultiscales` return typed properties.
`Proj.CRS` returns their CRS.

### Coordinate reference systems

The CRS, projection, datum shift and vertical grid code is
[geodesy-go](https://github.com/solomonsealed/geodesy-go)'s, which was
extracted from this package. `CRS`, `Transformer`, `Helmert`,
`VerticalGrid`, `VerticalGridOptions` and `VerticalShift` are aliases of its
types, so values pass between the two packages, and `ErrUnsupported`,
`ErrOutsideDomain` and `ErrInvalidProjection` are its errors, for
`errors.Is`. Its error messages start with `geodesy:`. The CF grid
mappings, the proj and spatial conventions, rioxarray's attributes,
`TransformBounds` and `ReadVerticalGrid` are this package's.

`ParseCRS` reads any of these forms:

- an authority code;
- WKT1 (GDAL and ESRI) or WKT2 (2015 and 2019), including bound and
  compound CRSs;
- PROJJSON;
- a PROJ string.

`CRSFromCF` reads a CF grid mapping as pyproj's `CRS.from_cf` does. If it only
names its datum or its geographic CRS, the ellipsoid is that of the name in
PROJ's database.

Built-in codes:

- the UTM zones of WGS 84, WGS 72, NAD83, NAD27, ETRS89, GDA94 and GDA2020;
- `OGC:CRS84`;
- 249 common EPSG CRSs, generated from pyproj (geodesy-go's
  `crs_epsg_table.go`).

`RegisterCRS` adds others, to geodesy-go's registry, which its functions
share.

`CRS.Datum` is the name PROJ gives the CRS's datum: "NAD83 (National
Spatial Reference System 2011)" whether the definition is a code, WKT2,
PROJJSON, or WKT1 spelling it "NAD83_National_Spatial_Reference_System_2011"
(GDAL) or "D_NAD_1983_2011" (ESRI). `CRS.VerticalDatum` is a compound CRS's
vertical datum ("North American Vertical Datum 1988").

`VerticalShift` shifts heights with geoid grids, as PROJ's `vgridshift`
does: from NAVD88 to NAD83(2011) ellipsoidal heights with GEOID18, or from
WGS 84 ellipsoidal heights to EGM2008 with its inverse, say. Grids are not
bundled: `ReadGTX` reads PROJ's and VDatum's GTX files, and
`ReadVerticalGrid` a dataset's variable (all of it, or the nodes around an
area), such as a grid in a Zarr store or a GeoTIFF opened with `cogsrc.Open`
using `cogsrc.DataName` as the variable name. The window's longitudes can
use either -180–180 or 0–360, even for regional grids. To read PROJ's
GEOID18 GeoTIFF, register its geographic CRS EPSG:6318 (NAD83(2011),
GRS80) with `RegisterCRS` using its WKT definition. The opt-in
[real-grid comparison](consistency/README.md#running) reads the original
GEOID18 and EGM2008 GeoTIFFs in small windows and compares both directions
of the shifts with pyproj.

Projections, ported from PROJ 9.8 in geodesy-go:

- transverse Mercator (Poder/Engsager) and UTM;
- Lambert conformal conic;
- Mercator and Web Mercator;
- polar, oblique and other stereographic projections, including UPS;
- Albers equal area;
- Lambert azimuthal and cylindrical equal area;
- geostationary;
- sinusoidal;
- equidistant cylindrical;
- rotated poles (`ob_tran`).

`CRS.Forward` and `CRS.Inverse` transform between a CRS and its geographic
coordinates. `TransformCoords` and `TransformBounds` transform between
CRSs; `TransformBounds` works as GDAL's `OCTTransformBounds`, with densified
edges, the antimeridian and poles.

`NewTransformer` also shifts datums, as PROJ's `proj_create_crs_to_crs`
does, between NAD83(2011), ITRF2008, ITRF2014, ITRF2020 and WGS 84's G1762,
G2139 and G2296 realizations: through the EPSG dataset's time-dependent
(15-parameter) Helmert transformations, at the coordinates' epoch, and the
same steps PROJ chooses. `Helmert`, `CRS.Geocentric` and `CRS.Geodetic`
are its parts.

### Georeferencing

`Dataset.Grid` finds a variable's georeferencing as rioxarray (0.24) does:

- spatial dimensions by name, by CF attributes or by `spatial:dimensions`;
- the CRS from a CF grid mapping, from `proj:wkt2`, `proj:code` or
  `proj:projjson`, or from a `crs` attribute, and an error if there is only
  a grid mapping that Go cannot read;
- the transform from `GeoTransform`, `spatial:transform` or coordinates.

GeoZarr's rules apply on top: arrays inherit their group's proj and spatial
properties, every revision's declarations count, and node-registered
transforms locate cell centres.

xarray does not store a grid mapping as a coordinate, and rioxarray finds it
only if xarray opens the store with `decode_coords="all"`. `Grid` needs no
option. It takes the CRS and the transform from such a grid mapping if it
finds them nowhere else, and leaves out a `GeoTransform` that the coordinates
contradict: xarray does not update it when it slices, coarsens or reverses a
dataset.

`Resolution`, `Bounds` and `Transform` follow rioxarray, and like it fail
with `ErrCoordinateDimensions` when the X or Y coordinate has two
dimensions. `ClipBox` selects the window `clip_box` selects, including
`auto_expand` and boxes in another CRS. `RowCol` finds the cell containing a
point, as rasterio does.

### Multiscales

`Dataset.OpenLevel` opens a level's group, or the group of an array asset.
The level's arrays inherit the georeferencing the layout gives it: the
multiscales group's CRS and dimensions, and the level's `spatial:transform`.
If the layout has no `spatial:transform` for the level, but only a `scale`
and the level it is `derived_from`, as GDAL writes overviews, the arrays take
the dimensions, CRS and scaled transform they lack from that level. A level
that the group's consolidated metadata lists opens without a request, as it
was when its source opened the group.

`Multiscales.LevelFor` picks the coarsest level whose cells are no larger
than a resolution. Cell sizes come from each level's transform, or from
scales composed along `derived_from`.

### GeoTIFFs

`cogsrc.Open` opens a GeoTIFF from any zarr-go store as
`xarray.open_dataset(path, engine="rasterio")` (rioxarray 0.24) does, with
[geotiff-go](https://github.com/solomonsealed/geotiff-go) reading the file:

- the pixels as `band_data`, `(band, y, x)` or `(y, x)` for one band, in
  chunks that are the file's tiles or strips, so a read fetches only those
  it touches, and small strips together;
- nodata, scale and offset as `_FillValue`, `scale_factor` and
  `add_offset`, which `Read` applies as xarray does; GDAL's metadata items,
  band descriptions and units as rioxarray's attributes;
- the coordinates of the cell centres, and the grid mapping rioxarray
  writes: the transform (PixelIsPoint files shifted as GDAL shifts them),
  and the CRS of the GeoKeys, an EPSG code or user-defined keys;
- overviews as the levels of a multiscales layout, for `LevelFor` and
  `OpenLevel`.

See the [package documentation](cogsrc/cogsrc.go) for where it departs
from rioxarray.

### Writing

`Write` writes a `DatasetSpec` (variables with their decoded values,
attributes in order, and encodings) as `Dataset.to_zarr` (xarray 2026.9,
zarr-python 3.4) writes it:

- every metadata document byte for byte, Zarr v3 and v2: attributes,
  `coordinates` attributes, dimension names, fill values;
- CF encoding as xarray's coders do it: datetimes and timedeltas to numbers
  (pandas' choice of units, or cftime's in other calendars), `scale_factor`
  and `add_offset`, `_FillValue` and `missing_value` masks, `_Unsigned`, and
  casts to an encoding's `dtype` with NumPy's promotion, rounding and
  casting rules;
- chunks: zarr-python's default chunk shapes, or the encoding's chunks and
  shards, and its default codecs, or the encoding's, writing the same
  chunks;
- the modes `w-`, `w`, `a`, `a-` and `r+`, appending along a dimension and
  writing regions, and consolidated metadata.

Where `to_zarr` can leave a store that no longer reads back as it should,
`Write` does not:

- it checks and encodes the whole dataset before it changes the store, so
  a write it refuses leaves the store as it was (`to_zarr` can leave the
  group replaced or half written);
- it refuses a write that would leave a dimension with two lengths, such
  as an append that leaves out a variable with the appended dimension;
- it stores the values of an append before the metadata with the new
  length, so readers find the old length meanwhile, and an append that
  fails can be repeated (`to_zarr` lengthens one array after another, each
  before its values, and a dataset with arrays of different lengths does
  not open);
- it refuses times that an existing variable cannot hold in its units and
  data type, such as an hour in whole `days since` a date (`to_zarr` stores
  the number of hours there, which reads as days);
- it keeps consolidated metadata already in the store current, where
  `to_zarr` leaves what it does not consolidate (the summaries of the
  groups above the written one, and Zarr v2 `.zmetadata`) describing the
  group as it was.

`DatasetSpec.WriteCRS` and `WriteTransform` record georeferencing as
rioxarray's `write_crs` and `write_transform` do: in a CF grid mapping
variable (`crs_wkt`, `spatial_ref`, the CF parameters and `GeoTransform`),
or with `GeoOptions{Zarr: true}` as the proj and spatial conventions'
attributes. CRSs from built-in codes are written with the WKT GDAL writes
for them; CRSs from CF grid mappings as pyproj exports them. Seven codes get
pyproj's WKT2 instead (EPSG:2163, 3073, 3454, 3973, 3974, 3975 and 9311),
because GDAL writes another CRS for them, up to 169 km away. Unlike
rioxarray, they refuse a grid mapping name that would replace a dimension
or a variable other than a scalar coordinate or grid mapping (rioxarray
replaces a data variable of that name).

`Write`, `WriteCRS`, `WriteTransform` and `BuildPyramid` refuse a dataset
xarray could not hold, naming the variable at fault: dimensions that do not
match its values' shape, or two lengths for one dimension.

`Convention.InsertAttrs` inserts a convention's properties into ordered
attributes as zarr-cm's `insert` does, keeping its key order.

For rioxarray, write georeferencing with `WriteCRS` and `WriteTransform`
and `GeoOptions{Zarr: true}`, not with `InsertAttrs`. The two name the
proj and spatial conventions' declarations differently: `WriteCRS` and
`WriteTransform` as rioxarray does, `proj:` and `spatial:`, and
`InsertAttrs` as zarr-cm (0.5) does in every revision, `proj` and
`spatial`. rioxarray finds a convention by its name alone
(`has_convention_declared` in
[`rioxarray/_convention/zarr.py`](https://github.com/vylor/rioxarray/blob/0.24.0/rioxarray/_convention/zarr.py#L36-L59),
rioxarray 0.24.0), so it passes over the second without an error:
`rio.crs` is `None`, and `rio.transform()` comes from the coordinates, or
is the identity without them. It also reads only the attributes of the
object it is called on, so it finds what `WriteCRS` writes on the dataset
(`ds.rio.crs`), not on its variables. geozarr-go finds a convention by its
UUID or schema URL, and reads both, as GDAL (3.13) does.

`BuildPyramid` builds a multiscales pyramid of a dataset:

- each level coarsens the one before by a factor along the spatial
  dimensions, as `Dataset.coarsen(..., boundary="trim")` reduces them:
  `"average"` takes NumPy's mean (to the bit, NaN left out), `"nearest"`
  the cell at the centre of each window;
- stored transforms (`GeoTransform`, `spatial:transform`), the dataset's and
  its arrays', are rescaled, and have pixel registration in the coarser
  levels;
- the group's attributes lay the levels out (`"0"`, `"1"`, ...) with the
  multiscales convention, each level's `spatial:transform` and
  `spatial:shape`, and the dataset's spatial and proj properties.

`Pyramid.Write` checks every level, then writes them at the same time. The
group's attributes come after the levels, so a group that has a layout has
all of its levels, complete.

`icechunksrc.Write` and `icechunksrc.WritePyramid` write to an Icechunk
session as `icechunk.xarray.to_icechunk` does (Zarr v3, no consolidated
metadata). Commit the session with icechunk-go: icechunk-python reads the
commits. They write through icechunk-go's `icezarr` store, as xarray writes
through icechunk-python's `session.store`, so mode `"w"` clears a path as
upstream's store does. `icezarr.NewStore` also gives other zarr-go code a
session as its store.

## Limitations

- **Not all of xarray.** There is no arithmetic, alignment or grouping; the
  only resampling is a pyramid's. The goal is reading data the way xarray
  would hand it to you, and writing what `to_zarr` would write.
- **Values are written from memory.** There is no lazy (Dask-style)
  writing: write large datasets a region or an append at a time.
- **zstd, gzip, zlib and lzma compress differently** from zarr-python's
  (Go's compressors are not libzstd, zlib and liblzma), as does blosc with
  its zstd and zlib compressors: the chunks decode to the same values. The
  other codecs, blosc with lz4 (Zarr v2's default), LZ4 and bz2 among
  them, write the same bytes.
- **CRSs are written from built-in codes and CF grid mappings.** Others
  (from WKT or PROJJSON, say) are refused with `ErrUnsupported`, as is a
  copy of a CRS `CRSFromCF` made: it remembers the grid mapping of the CRS
  it returned, which a `geodesy.CRS` has no field for.
- **A pyramid is one recipe.** GeoZarr does not say how levels are
  computed: `BuildPyramid` coarsens by an integer factor, dropping the cells
  left over at the edges, with nearest or average resampling.
- **Datum shifts are applied only by `Transformer`, between the datums
  above.** Other transformations between CRSs go through their geographic
  coordinates, as PROJ's ballpark transformations do. The error is a few
  metres at most between WGS 84, NAD83 and ETRS89, but can reach some
  hundred metres for older datums.
- **Projections beyond the list above are refused** with `ErrUnsupported`,
  as are geocentric and vertical CRSs (a compound CRS's horizontal part is
  read, and the name of its vertical datum).
- **CRSs whose prime meridian is not Greenwich are refused** with
  `ErrUnsupported`, as `TransformCoords` and `Transformer` count every
  CRS's longitudes from Greenwich: `+pm` in PROJ strings, `PRIMEM` in WKT,
  `prime_meridian` in PROJJSON, and `longitude_of_prime_meridian` or
  `prime_meridian_name` in CF grid mappings, or a name such as `NTF (Paris)`
  if nothing else gives the ellipsoid. So are the spheres PROJ strings
  take from an ellipsoid other than `+R_A` (`+R_V`, `+R_a`, `+R_g`, `+R_h`,
  `+R_lat_a` and `+R_lat_g`).
- **WKT and PROJJSON nested deeper than 64 levels are refused**, so a
  hostile definition cannot overflow the stack. PROJ writes 9 levels at
  most.
- **PROJJSON text with a bare `NaN` or `Infinity` is refused**
  ([geodesy-go#19](https://github.com/solomonsealed/geodesy-go/issues/19)).

## Testing

See [Contributing](CONTRIBUTING.md) for the checks and PR workflow.

`./scripts/check` runs CI's offline checks from any directory: formatting,
module tidiness, vet, the js/wasm and wasip1/wasm builds, and the tests
under the race detector, which replay the recorded Python answers. It needs
no Python and changes no files. The live comparison with Python, which CI
runs on arm64 macOS, is described in [consistency](consistency/README.md).
geodesy-go's own tests compare its CRSs, datum shifts and vertical grids
with PROJ; this package's compare them, through its API, with pyproj.

## License

MIT. Parts are ported from xarray, rioxarray, pandas, NumPy, cftime, PROJ,
pyproj, GDAL, rasterio, affine and zarr-cm, whose licenses are in
[LICENSE](LICENSE).
