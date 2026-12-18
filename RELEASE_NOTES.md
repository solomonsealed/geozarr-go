# Unreleased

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

# v0.1.0 release notes (draft)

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
