# v0.3.0

**v0.2.0 stored some times and CRSs wrong, without an error.** Read the next
section if you write datasets. This version also fixes security problems with
crafted GeoTIFFs, and makes pyramids, writes and selections much faster. The Go
API is the same.

It requires Go 1.26 or later,
[zarr-go v0.5.0](https://github.com/solomonsealed/zarr-go/releases/tag/v0.5.0),
[icechunk-go v0.5.0](https://github.com/solomonsealed/icechunk-go/releases/tag/v0.5.0),
[geotiff-go v0.1.4](https://github.com/solomonsealed/geotiff-go/releases/tag/v0.1.4)
and
[geodesy-go v0.1.3](https://github.com/solomonsealed/geodesy-go/releases/tag/v0.1.3).

## Data to check and write again

Earlier versions stored these wrong. If you have such datasets, write these
parts again:

- **Times in the calendars `365_day`, `366_day` and `gregorian`**, which are
  other names for `noleap`, `all_leap` and `standard`. They can be decades off
  ([#124](https://github.com/solomonsealed/geozarr-go/issues/124)).
- **Times in units with a UTC offset of one digit**, such as
  `hours since 2000-01-01 00:00:00 -6:00`. They are off by that offset
  ([#131](https://github.com/solomonsealed/geozarr-go/issues/131)).
- **Times written into an existing variable** whose units or data type cannot
  hold them. An hour appended to whole `days since` a date was stored as a day.
  `Write` refuses such times now. A series that starts with a single step gets
  whole days, so give it finer units in its first write, such as
  `"units": "hours since 1970-01-01"`
  ([#123](https://github.com/solomonsealed/geozarr-go/issues/123)).
- **The CRS of EPSG:2163, 3073, 3454, 3973, 3974, 3975 and 9311.** Another one
  was stored, 6 to 169 km off
  ([#127](https://github.com/solomonsealed/geozarr-go/issues/127)).
- **Pyramids of datasets whose arrays have a transform of their own**, or one
  that is node-registered or a `[]float64`. The coarser levels have the cell
  size of the base, or are half a base cell off
  ([#128](https://github.com/solomonsealed/geozarr-go/issues/128)).
- **Fill values above the int64 range** in Zarr v3, such as netCDF's default
  for uint64. The dataset does not open. Removing the quotes around the number
  in the `zarr.json` of the variable repairs it
  ([#134](https://github.com/solomonsealed/geozarr-go/issues/134)).

## Before you upgrade

- **More georeferencing is found.** `Grid` finds the CRS that xarray and
  `Write` store in a grid mapping. It returned none before, without an error
  ([#120](https://github.com/solomonsealed/geozarr-go/issues/120)). If the grid
  mapping cannot be read, `Grid.CRS` and `ClipBox` return the reason
  ([#144](https://github.com/solomonsealed/geozarr-go/issues/144)).
- **GeoTIFFs** (`cogsrc`)
  - Metadata items named `scale_factor` and `add_offset` are no longer applied:
    such files were scaled twice
    ([#121](https://github.com/solomonsealed/geozarr-go/issues/121)). The scale
    that GDAL stores in the location tags of a DEM is applied
    ([#129](https://github.com/solomonsealed/geozarr-go/issues/129)).
  - An empty nodata tag is no longer taken for 0, so pixels of 0 no longer read
    as NaN ([#147](https://github.com/solomonsealed/geozarr-go/issues/147)).
  - A file that only ground control points locate has no CRS
    ([#141](https://github.com/solomonsealed/geozarr-go/issues/141)). Heights
    have the unit of their vertical CRS as `units`
    ([#149](https://github.com/solomonsealed/geozarr-go/issues/149)).
- **`Write` refuses more, before it changes the store**
  ([#119](https://github.com/solomonsealed/geozarr-go/issues/119)): attributes
  that JSON cannot hold, strings that are not UTF-8, names with a slash
  ([#79](https://github.com/solomonsealed/geozarr-go/issues/79)), dates that
  their calendar does not have
  ([#124](https://github.com/solomonsealed/geozarr-go/issues/124)). Before, a
  refused write could delete the dataset that it was to replace.
- **`OpenLevel`** takes a level from the consolidated metadata of its pyramid.
  Use a new source to see later changes
  ([#154](https://github.com/solomonsealed/geozarr-go/issues/154)).
- **Errors** of geozarr-go start with `geozarr:` again. `errors.Is` works as
  before ([#80](https://github.com/solomonsealed/geozarr-go/issues/80)).
- **PROJ strings and some arrays read differently** with the new modules. See
  the notes of geodesy-go
  [v0.1.2](https://github.com/solomonsealed/geodesy-go/releases/tag/v0.1.2) and
  [v0.1.3](https://github.com/solomonsealed/geodesy-go/releases/tag/v0.1.3),
  and of zarr-go
  [v0.4.0](https://github.com/solomonsealed/zarr-go/releases/tag/v0.4.0) and
  [v0.5.0](https://github.com/solomonsealed/zarr-go/releases/tag/v0.5.0).

## Files that you do not trust

- The new geotiff-go fixes three security problems, in which a small crafted
  file takes gigabytes of memory or minutes of time
  ([GHSA-79jr-cr6c-g865](https://github.com/solomonsealed/geotiff-go/security/advisories/GHSA-79jr-cr6c-g865),
  [GHSA-fmgm-vg47-4v2p](https://github.com/solomonsealed/geotiff-go/security/advisories/GHSA-fmgm-vg47-4v2p),
  [GHSA-fr4c-82rx-f6xr](https://github.com/solomonsealed/geotiff-go/security/advisories/GHSA-fr4c-82rx-f6xr)).
- `cogsrc.Open` could allocate 32 GiB for a file of 110 bytes
  ([#122](https://github.com/solomonsealed/geozarr-go/issues/122)).
- A long `missing_value` list kept `Open` busy for 14 seconds
  ([#140](https://github.com/solomonsealed/geozarr-go/issues/140)), and a
  crafted multiscales layout blocked `LevelFor` for minutes
  ([#132](https://github.com/solomonsealed/geozarr-go/issues/132)).

## Fixes

- `OpenLevel` locates the levels that a layout gives only relative to others,
  as GDAL 3.13 writes them
  ([#125](https://github.com/solomonsealed/geozarr-go/issues/125)).
- A slice with a negative step after `zarr.Ellipsis` returns the right
  positions ([#130](https://github.com/solomonsealed/geozarr-go/issues/130)).
- One variable with a fill value that cannot be decoded no longer keeps a
  dataset from opening, and complex variables can have a `_FillValue`
  ([#136](https://github.com/solomonsealed/geozarr-go/issues/136)).
- `CRSFromCF` finds the ellipsoid of a datum that is only named. It took WGS 84
  for most, up to 700 m off
  ([#142](https://github.com/solomonsealed/geozarr-go/issues/142)).
- An append stores its values before it lengthens the arrays, so the dataset
  stays readable if it fails, and the append can be repeated
  ([#145](https://github.com/solomonsealed/geozarr-go/issues/145)).
- `Write` returns an error for invalid dates, time arrays and unsigned fill
  values. It panicked before
  ([#133](https://github.com/solomonsealed/geozarr-go/issues/133), by wudi341).
- Metadata with the bare `NaN` and `Infinity` that Python writes can be read
  ([#76](https://github.com/solomonsealed/geozarr-go/issues/76)).

## Faster

| | Before | Now |
| --- | --- | --- |
| Averaging a pyramid of a 256 MiB band ([#135](https://github.com/solomonsealed/geozarr-go/issues/135)) | 2.7 to 3.5 GiB | 0.35 GiB, in a tenth of the time |
| Writing a pyramid of five levels to an object store ([#137](https://github.com/solomonsealed/geozarr-go/issues/137)) | | a quarter of the time |
| 1,000 selections from an index of a million ([#151](https://github.com/solomonsealed/geozarr-go/issues/151)) | 7 s | 1 ms |
| Writing 66 MB of `float32` ([#155](https://github.com/solomonsealed/geozarr-go/issues/155)) | 200 MB of extra memory | 12 MB |
| Requests for each new variable of one chunk ([#152](https://github.com/solomonsealed/geozarr-go/issues/152)) | 14 | 2 |
| Requests for 512 rows of a GeoTIFF in strips ([#138](https://github.com/solomonsealed/geozarr-go/issues/138)) | 512 | 5 |
| Opening a first file with an EPSG code ([#139](https://github.com/solomonsealed/geozarr-go/issues/139)) | 20 ms | 3 ms |

- Decoding values with a scale, an offset or a fill value takes a third to a
  quarter of the time
  ([#143](https://github.com/solomonsealed/geozarr-go/issues/143)).
- `Open` reads the metadata of each array once, not twice, without consolidated
  metadata ([#153](https://github.com/solomonsealed/geozarr-go/issues/153)).
  `Sel` and `Grid` read coordinates together
  ([#156](https://github.com/solomonsealed/geozarr-go/issues/156)).

# v0.2.0

## CRSs from geodesy-go

- The CRS, projection, datum shift and vertical grid code is
  [geodesy-go v0.1.0](https://github.com/solomonsealed/geodesy-go/releases/tag/v0.1.0)'s,
  imported instead of copied
  ([#66](https://github.com/solomonsealed/geozarr-go/issues/66)). `CRS`,
  `Transformer`, `Helmert`, `VerticalGrid`, `VerticalGridOptions` and
  `VerticalShift` are aliases of its types, and the functions call its
  functions, so code using them compiles as before. `ErrUnsupported`,
  `ErrOutsideDomain` and `ErrInvalidProjection` are geodesy-go's, so
  `errors.Is` holds with either package's, and their messages start with
  `geodesy:`, this package's own `ErrUnsupported` errors included. geodesy-go
  needs no other module.
- Fixed with it: `+es` and `+e` in PROJ strings give the ellipsoid's shape
  (they were ignored, 30 km off on Mercator at 45°N); a DMS value of minus
  zero degrees keeps its sign (`+lon_0=-0d30'` read as +0.5); invalid
  PROJJSON, and an invalid `zarr.json` given to `ValidateNode`, are
  rejected in linear time (200 kB of PROJJSON took 3.2 s); and `ReadGTX`
  makes room for values as they arrive, so a file shorter than its header
  claims fails with `io.ErrUnexpectedEOF` without allocating the claim (512
  MiB for 40 bytes).
- Refused now: CRSs whose prime meridian is not Greenwich, in PROJ strings,
  WKT, PROJJSON and CF grid mappings (WKT and PROJJSON ones were read with
  their longitudes taken as Greenwich's, 171.6 km off for Paris in
  EPSG:27572); PROJ strings' `+R_V`, `+R_a`, `+R_g`, `+R_h`, `+R_lat_a` and
  `+R_lat_g` spheres; and WKT and PROJJSON nested deeper than 64 levels,
  which could overflow the stack, a fatal error.
- Known issue, as before: PROJJSON text with a bare `NaN` or `Infinity` is
  refused ([geodesy-go#19](https://github.com/solomonsealed/geodesy-go/issues/19)).

# v0.1.0

## Highlights

- Open labeled Zarr v2 and v3 datasets, Icechunk sessions, and GeoTIFFs or COGs.
  Select coordinates and windows, decode CF values, reproject coordinates, and
  build GeoZarr pyramids.
- Shift supported horizontal reference frames with time-dependent Helmert
  transforms and shift heights using caller-supplied geoid grids. Regional
  geoid windows accept either longitude convention, including GEOID18's
  positive longitude nodes in the western hemisphere.
- Writes validate dimensions, encodings and other inputs before changing the
  store, and keep consolidated metadata current.
- Icechunk datasets use the provider's `icezarr` store. It lists chunk keys
  under a prefix, returns an error for a byte range beyond a chunk, and returns
  an error matching `zarr.ErrReadOnly` for writes to a read-only session.

## Python compatibility

The [consistency guide](consistency/README.md#where-go-and-python-differ-on-purpose)
describes the differences exercised or accounted for by the reference suite.

- Coordinate selection follows NumPy for negative steps and measures integer
  label distances and tolerances exactly.
- Georeferencing implements inherited GeoZarr properties, node registration,
  clip windows without an explicit CRS, correct EPSG:3410 ESRI WKT parameters,
  and domain-aware transformed bounds. `TransformCoords` passes through each
  CRS's geographic coordinates. `Transformer` applies explicit datum shifts.
- Invalid writes are refused before changing storage. Dimension lengths and
  integer chunk encodings are checked, and grid-mapping names cannot replace
  data or dimension variables. Decoding very early datetime reference dates
  with NaT can exceed the supported timestamp range.
- Pyramid aggregation follows the recipe and arithmetic documented in the
  consistency guide. Lossless codecs are compared on decoded values when
  compressed bytes differ, including zstd, gzip, zlib, LZMA and Blosc with zstd
  or zlib. Deterministic codecs also have byte comparisons.
- Float-to-integer encoding follows NumPy's arm64 saturation and NaN conversion
  rules on every platform. The live reference suite runs on arm64 macOS.
- The complete comparison includes reference CRS behavior for definitions
  with invalid projection parameters.

## Release verification

The release requires Go 1.26 and the published provider versions
[zarr-go v0.3.0](https://github.com/solomonsealed/zarr-go/releases/tag/v0.3.0),
[icechunk-go v0.3.0](https://github.com/solomonsealed/icechunk-go/releases/tag/v0.3.0),
and [geotiff-go v0.1.0](https://github.com/solomonsealed/geotiff-go/releases/tag/v0.1.0).

The CI workflow's optional manual release check runs the full live suite
on hosted arm64 macOS, including all three public-data comparisons and
checksummed PROJ grids. Dispatch it on the final commit's branch.

```sh
gh workflow run ci.yml --ref main -f release_check=true
```

The same offline checks and live reference suite can run locally on arm64 macOS
with a fresh virtual environment built from
`consistency/requirements.txt`. Download the two original PROJ grids into
`/tmp/proj-grids` using the instructions in the
[consistency guide](consistency/README.md#running).

```sh
./scripts/check
GOWORK=off GEOZARR_PYTHON=.venv/bin/python GEOZARR_ICECHUNK_LIVE=1 GEOZARR_COG_LIVE=1 \
  GEOZARR_GEOID_DIR=/tmp/proj-grids \
  go test ./consistency/ -count=1 -v -timeout 30m
```

Keep the live summary, `TestOracleVersions`, and exact tested commit with the
release. The COG test includes direct sample and metadata checks against the
public Copernicus tile at 70°N. The real-grid comparison checks both directions
of the height shifts against PROJ on the original GEOID18 and EGM2008 grids.
Confirm the final default-branch CI and run the
[downstream check](CONTRIBUTING.md#prepare-a-release-candidate) with icechunk-utm
against the final dependencies. Record the tested revisions and any remaining
limitations before publication.
