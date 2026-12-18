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
