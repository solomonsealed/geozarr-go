# Consistency with the Python geospatial stack

The tests in this directory check that geozarr-go and the Python libraries
it reimplements agree on everything they both support: xarray (CF decoding
and encoding, `open_zarr`, `to_zarr`, `sel`, `coarsen`), pandas, cftime,
NumPy and zarr-python, zarr-cm (the Zarr conventions), pyproj and PROJ
(coordinate reference systems), rioxarray, rasterio and GDAL (grid
georeferencing, read and written), and icechunk-python (Icechunk
repositories, read and committed to). The versions are pinned in
`requirements.txt`.

They drive Python through `oracle.py`, a small JSON-lines server. Each test
applies the same operation with both implementations, often to random cases,
and requires that:

- **both succeed or both fail**: a document, attribute or selection that
  Python refuses, Go refuses too, and the reverse;
- **results are identical**: validated documents, created attributes,
  decoded values (bit for bit, including NaN payloads and the rounding of
  scaled floats), dates, dimensions, attributes and encodings, index
  positions, and clip windows;
- **written stores are identical**: every metadata document byte for byte,
  the same chunk keys, the same chunk bytes (except where Go compresses
  differently, below), and the same stored values;
- **written datasets reopen**: Go and xarray both open the dataset Go
  wrote, through consolidated metadata where it has some, and read the
  same dimensions, coordinates, attributes, encodings and decoded values,
  with every stored array at its stored shape;
- **coordinates agree to 1e-6 m** (1e-9° for geographic coordinates) after
  transformation, forward and inverse. GDAL and PROJ are built with
  fused multiply-adds and Go projects with its own code, so they differ in
  the last bits.

## Running

```sh
python3.13 -m venv .venv
.venv/bin/pip install -r consistency/requirements.txt
GEOZARR_PYTHON=.venv/bin/python go test ./consistency/
```

A run takes about four minutes and ends with a summary line, e.g.

```
consistency (live): 3588 CF grid mapping points, 78768 CRS points transformed, 110 Icechunk commits written, 7 Icechunk datasets, 58500 attribute operations, 1600 clip boxes, 3 datasets refused, 673 datasets reopened, 153 datasets written, 14496 documents validated, 221 georeferenced datasets written, 4568 grid properties, 11 known xarray issues, 360 ordered inserts, 197 pyramids written, 1600 rowcol points, 1190 selections, 272 transformed bounds, 3785 variables compared, 3000 variables decoded, 300 write steps compared
```

The random tests take `-geozarr.cases=N` and `-geozarr.seed=S` for longer
or different runs. With `GEOZARR_ICECHUNK_LIVE=1`, `TestPublicIcechunk` also
compares three public Icechunk repositories (dynamical.org's GFS forecast,
ERA5 from WeatherBench 2, and GLAD land cover) over the network.

Set `GEOZARR_COG_LIVE=1` in a live run to compare the original 70°N Copernicus
GLO-30 COG (N70 E023) over HTTPS with rasterio. `TestPublicCOG` reads two small
windows across tile boundaries and at the image edge, comparing raw samples,
shape, EPSG code, transform, and nodata. The miniature Copernicus fixture in
`TestCOG` runs in the offline replay.

With the original PROJ grid files, `TestPublicVerticalGrids` compares
GEOID18 and EGM2008 opened through `cogsrc` with pyproj's `vgridshift`.
It reads bounded windows at four sites in the contiguous US, as well as
Everest and the antimeridian for EGM2008, and checks forward and inverse
heights. The files come from the [PROJ CDN](https://cdn.proj.org/) and
are stored outside the checkout. The SHA-256 manifest records their
digests from the [PROJ file catalog](https://cdn.proj.org/files.geojson).

```sh
mkdir -p /tmp/proj-grids
curl -fLo /tmp/proj-grids/us_noaa_g2018u0.tif https://cdn.proj.org/us_noaa_g2018u0.tif
curl -fLo /tmp/proj-grids/us_nga_egm08_25.tif https://cdn.proj.org/us_nga_egm08_25.tif
grid_manifest="$PWD/consistency/proj-grids.sha256"
(cd /tmp/proj-grids && shasum -a 256 -c "$grid_manifest")
GEOZARR_GEOID_DIR=/tmp/proj-grids GEOZARR_PYTHON=.venv/bin/python \
  go test ./consistency -run '^TestPublicVerticalGrids$' -v
```

For release verification on hosted arm64 macOS, manually dispatch the CI
workflow with `release_check=true`. It runs the full live suite with all
three public-data comparisons enabled and verifies the original grids
against the manifest. Keep the summary and the `live-geozarr-comparison`
artifact, which records the actual revision and library versions.

Without `GEOZARR_PYTHON`, the tests replay recordings of Python's answers
(`testdata/recordings`, 7 MB, keyed by a hash of each request) and of the
stores Python wrote (`testdata/stores`), in a few seconds. Datasets Go writes
are written again, in memory. A test without a recording fails, and so does
`TestOracleVersions` if the recordings were made with versions other than
those `requirements.txt` pins (or, live, if Python has others). Re-record
after changing a test, or the pins:

```sh
GEOZARR_PYTHON=.venv/bin/python go test ./consistency/ -geozarr.record
```

Re-recording keeps the previous answer when the JSON differs only in object
key order or in chunk hashes that the write comparison skips. Live runs
use a fixed Python hash seed to stabilize which validation error is reported
for datasets with several invalid variables.
Icechunk fixtures reuse the previous archive if the repository format and
stored Zarr keys have the same contents. A fresh recording still opens and
compares the new repository.

The recordings replay on any platform: the tests generate the same cases
everywhere, avoiding what differs by architecture (multiply-adds Go fuses
on arm64 only, `math` functions' last bits, conversions of floats out of
range). `TestGrids` and `TestTransformBounds` also store the Go-projected
coordinates used to generate their test cases alongside the Python answers
(`grid_input` entries). Rounding these coordinates is insufficient near a
rounding boundary. Replay and default live runs reuse the recorded inputs,
keeping the datasets and boxes identical across platforms. Live runs with
custom seeds or case counts generate new inputs, and recording saves those
inputs as well as the independently computed Python answers. All grid and
projection comparisons still run against Go's actual implementation.
The Python answers were made on macOS on arm64, and live runs
belong there too: the reference libraries round differently on other
platforms. NumPy's float-to-integer casts saturate on arm64 (x86 gives the
minimum integer), and Go follows arm64. `numpy.linalg.solve` with
Accelerate multiplies by reciprocals. GDAL's densified bounds use fused
multiply-adds, which decide which side of the equator a point near it
falls on.

`TestCOG` and `TestWriteV2Compressors` were recorded on Linux x86-64.
The COG comparison uses coordinate tolerances. The compressor test uses
fixed integer and exactly representable floating-point samples. The answers
of `TestGrids` for grid mappings that are not coordinates were also recorded
there: transforms and bounds are Python's own arithmetic, the same on every
platform, and points are compared with a tolerance. So were those of
`TestWriteCalendarNames`, whose times are whole and quarter days, of
`TestReferenceDates`, whose times are whole seconds, and of
`TestWriteFillValues`, whose values need no rounding.

## What is covered

| Test | What it compares |
|---|---|
| `TestConventionDocuments`, `TestConventionAttributes` | The proj, spatial and multiscales conventions, every revision zarr-cm knows: validating random and mutated documents and attributes, detecting, extracting, inserting and creating declarations and properties, with zarr-cm's errors. |
| `TestCFDecode` | xarray's `decode_cf_variable` on random variables: every NumPy type, `_FillValue` and `missing_value` (as NumPy and Python scalars, and with `_Unsigned`), `scale_factor` and `add_offset` (with xarray's choice of float type), times in every unit and calendar (pandas and cftime, out-of-range and fractional values), timedeltas and booleans. |
| `TestDatasets` | `xarray.open_zarr` of stores zarr-python and xarray wrote: v2, v3 and consolidated, dimensions, coordinates (`coordinates` attributes, bounds, coordinates of two dimensions named after one), attributes, encodings and values, and stores both refuse. |
| `TestSel` | `Dataset.sel` on random labels of every index type (float, integer, datetime, timedelta, string; increasing, decreasing, unsorted, duplicated): scalars, lists, slices with steps, partial date strings, and the `nearest`, `pad` and `backfill` methods with tolerances. |
| `TestCRSCodes` | Every built-in EPSG code (UTM zones sampled), read from every form pyproj writes it in (the code, WKT1, ESRI WKT, WKT2 2015 and 2019, PROJJSON, PROJ string, CF): points of its area of use transformed forward and back. |
| `TestCRSCF` | pyproj's `CRS.from_cf` on random CF grid mappings of every kind Go reads, with random ellipsoids and parameters, and the points they transform. |
| `TestGrids` | rioxarray on random datasets Go writes: spatial dimensions (by name, CF attributes or `spatial:dimensions`), the CRS (grid mapping, `proj:*`, `crs`), stored transforms (`GeoTransform`, `spatial:transform` including node registration, `transform`), `transform`, `resolution` and `bounds` with and without `recalc`, and the windows `clip_box` selects (boxes in the grid's CRS or in longitude and latitude, `auto_expand`, one-dimensional windows), with rioxarray's errors. Also curvilinear grids, whose x or y coordinates have both spatial dimensions. |
| `TestTransformBounds`, `TestRowCol` | rasterio's `transform_bounds` (GDAL's, with densified edges, the antimeridian and poles) between random boxes of common CRSs, and `rowcol` of random transforms. |
| `TestIcechunkDatasets` | The v3 datasets of `TestDatasets`, written to Icechunk repositories by xarray and icechunk-python, read by Go through `icechunksrc`. |
| `TestConventionInsertOrdered` | zarr-cm's `insert` into attributes and data with keys in random orders: the same JSON text, keys in the same order. |
| `TestWriteDatasets` | `Dataset.to_zarr` of random datasets, Zarr v2 and v3, at the root and in subgroups: every NumPy type and cftime dates, random attributes, and random encodings (CF: units, calendars, `dtype`, `scale_factor`, `add_offset`, `_FillValue`, `missing_value`, `_Unsigned`, `coordinates`; Zarr: chunks, shards, codecs, fill values), and datasets both refuse. Also datasets whose coordinates are named after one of their dimensions but have two. |
| `TestWriteV2Compressors` | Zarr v2 writes through xarray and Go, including partial edge chunks. BZ2 at levels 1 and 9 must produce identical chunk bytes. LZMA in XZ and LZMA Alone format must decode to the same values. xarray also opens the Go-written dataset. |
| `TestWriteAppend` | Appending along a dimension and writing regions (modes `a`, `a-`, `r+`) to stores written before, step by step. |
| `TestWriteCalendarNames` | Writing and appending times with the names of calendars that the two tests above leave out: `gregorian`, `365_day`, `366_day`, and names in capitals, in the encoding and in the dates. |
| `TestReferenceDates` | Writing and appending times in units that spell the reference date in ways the generated units leave out: offsets such as `-6:00` and `-6`, `AM` and `PM`, a comma after the date, slashes, dates and times without separators or without a day, and text that cftime ignores. |
| `TestWriteFillValues` | Writing and appending to variables with fill values the generated encodings leave out: integers that `int64` or `float64` cannot hold, such as netCDF's defaults for `int64` and `uint64`, infinities, and complex numbers. |
| `TestWriteGeoreferencing` | rioxarray's `write_crs` and `write_transform` (the CF convention and `Convention.ZARR`, named grid mappings) on random datasets, with built-in codes and CF grid mappings of every kind, then `to_zarr`. |
| `TestWritePyramids` | Multiscales pyramids of random datasets (floats over many magnitudes with NaN and infinities, every integer type, regular, irregular and integer coordinates, extra dimensions), `nearest` and `average`, factors 2 to 12, with random georeferencing: levels as xarray's `coarsen` computes them, the group's attributes as zarr-cm inserts them, written with `to_zarr`. |
| `TestWriteIcechunk` | Datasets and pyramids written to new Icechunk repositories and committed, by `icechunksrc` and by `icechunk.xarray.to_icechunk`: the same nodes, chunks and values. icechunk-python also reads Go's repository, and finds what it finds in its own. |
| `TestPublicIcechunk` | (opt-in) Public Icechunk repositories: structure, grid and clip windows. |
| `TestCOG` | GeoTIFFs opened through `cogsrc`, against rioxarray's `open_rasterio` and rasterio: stored values (whole, and a window across tiles), attributes, coordinates, the grid mapping, the transform, bounds and resolution, the CRS at a few cell centres (from EPSG codes and user-defined GeoKeys), the values xarray's CF decoding gives, and each overview. The files, in `cogsrc/testdata`, are written by GDAL with `gen_cogs.py`; its docstring lists what each covers. |

## Where Go and Python differ on purpose

These cases are excluded from the comparisons, or the oracle adjusts for
them, and each place is commented in the tests:

- **xarray's lazy indexing gets slices with negative steps wrong** (xarray
  2026.9): it applies the normalized slice `slice(*key.indices(n))` as a
  slice again, so a start of -1 (before the first position) selects from
  the last position, and slices that select nothing fail. Go keeps NumPy's
  semantics. `TestSel` counts these cases as "known xarray issues".
- **rioxarray reads the conventions from an array's own attributes**, and
  only declarations named `proj:` and `spatial:`. GeoZarr also has arrays
  inherit their group's proj and spatial properties, declarations of every
  revision (named `proj` and `spatial` since v0.1), and node-registered
  transforms that locate cell centres. The oracle applies these rules to the
  attributes, as Go does, before asking rioxarray (`effective_attrs`).
- **Grid mappings that are not coordinates come last.** xarray stores a grid
  mapping without naming it in a `coordinates` attribute. rioxarray finds it
  only if xarray opened the store with `decode_coords="all"`, and then puts
  its CRS and `GeoTransform` before everything else. Go needs no option, but
  takes only what rioxarray does not find without it, and no `GeoTransform`
  that the coordinates contradict: xarray does not update it when it slices,
  coarsens or reverses a dataset, and rioxarray's `resolution()` is then the
  old one. The oracle adds the grid mapping to the coordinates by the same
  rule (`with_grid_mapping`).
- **Go says why it cannot read a grid mapping.** If pyproj cannot read one,
  because a parameter is missing for example, rioxarray finds no CRS. Go
  returns the reason from `Grid.CRS`, and from `ClipBox` for a box in another
  CRS, unless something else gives the CRS. It also cannot read some that
  pyproj reads, such as `azimuthal_equidistant`, and "no CRS" would be wrong
  for them. The generated grid mappings can all be read;
  `TestUnreadableGridMapping` in `grid_mapping_test.go` covers the others.
- **rioxarray's `clip_box` ends by writing the CRS and CF metadata to the
  clipped array**. This fails for arrays without a CRS (`MissingCRS`) or
  without coordinates (`KeyError`), whatever the window. The oracle skips
  that step and compares the window.
- **PROJ writes an EPSG parameter name into its own ESRI WKT of EPSG:3410
  and ignores it reading it back**, so pyproj projects that form with a
  standard parallel of 0 instead of 30. Go reads what the WKT says.
- **Go reads more from the names in a CF grid mapping.** Where only
  `horizontal_datum_name` or `geographic_crs_name` tells the ellipsoid, both
  look it up in PROJ's database. pyproj finds a datum only if it is spelled
  as there, and takes WGS 84 for others, such as `NAD_1927`. It also takes
  WGS 84, whatever the `geographic_crs_name` is, if the prime meridian is
  given. Go ignores case and punctuation, and uses the name in both cases. It
  also keeps reading longitudes and latitudes with a `geographic_crs_name`
  that neither finds, which pyproj refuses. The generated grid mappings have
  no names; `TestCFNames` in `crs_names_test.go` covers them.
- **Outside their domain, PROJ inverts some projections to NaN rather than
  failing**, and GDAL lets the NaN into transformed bounds. Go leaves those
  points out. `TestTransformBounds` skips boxes GDAL bounds with NaN.
- **Datum shifts are not applied**: Go transforms between CRSs through their
  geographic coordinates. The tests transform between CRSs whose datums PROJ
  also relates without a shift: the same datum, WGS 84 and its ensemble
  relatives, or datums CF leaves undefined.
- **A CRS that PROJ reads but cannot project with** (exact UTM parameters on a
  sphere, say) also reads in Go, and its transformations fail
  (`CRS.Err`).
- **zstd, gzip, zlib and lzma compress differently.** The comparison checks
  decoded values for those codecs and for blosc with zstd or zlib. It also
  checks chunk bytes for deterministic codecs, including bz2 and blosc
  with lz4.
- **The pyramid recipe is geozarr-go's.** No Python library builds GeoZarr
  pyramids from datasets in a standard way (zarr-cm and geozarr-toolkit
  write only the metadata), so the oracle builds them with the same recipe
  from xarray's `coarsen`, rioxarray's `write_transform` and zarr-cm's
  `insert` (`pyramid_of`), and the tests hold Go to it. Its averages are
  NumPy's `nanmean`, whose last bits depend on the order NumPy's iterator
  adds in (pairwise within the innermost run of a window, axes of length 1
  dropped and contiguous ones merged), which Go follows.
- **Go checks a whole write before it changes the store.** xarray's
  `to_zarr` creates or replaces the group, and writes variables one by one,
  before it reaches some of its checks, so a write it refuses can leave the
  group replaced or half written. Go refuses the same writes with the store
  unchanged, and `Pyramid.Write` checks every level before it replaces the
  group. The tests stop a case at its first refused step, so they compare
  only whether both refuse.
- **Go refuses times for an array of type `datetime64` or `timedelta64`.**
  xarray appends the numbers it would store in a new variable, such as days
  since the first appended date, and the array's own type reads them as
  other times: a date in 2026 becomes 1970-01-01. The generated writes have
  no such arrays, so none reaches this; `TestRejectedWritesToOtherArrays`
  in `write_safety_test.go` covers it.
- **Go refuses a variable with the name of a metadata document**:
  `zarr.json`, or in Zarr v2 `.zgroup`, `.zarray`, `.zattrs` and
  `.zmetadata`. On a disk xarray fails after it has replaced the group.
  Elsewhere it writes the variable, which no reader then lists. The
  generated names are ordinary, so none reaches this;
  `TestRejectedWritesPreserveStore` in `write_safety_test.go` covers it.
- **Go refuses a write that would leave a dimension with two lengths**:
  an append that leaves out a variable with the appended dimension, or a
  new variable longer or shorter than its dimension. xarray writes these,
  and then neither xarray nor Go opens the dataset. The generated writes
  keep every dimension's length, so none reaches this.
- **Go stores the values of an append before it lengthens the arrays.**
  xarray lengthens each array before it writes its values. Until the last
  variable, and after a failure, the arrays can have different lengths, and
  neither xarray nor Go opens the dataset then without its consolidated
  metadata, which xarray drops from a Zarr v3 group before it writes the
  first variable. Go stores the values of all variables beyond the old
  length, and then the metadata. In the end the stores are the same, which
  is what `TestWriteAppend` compares; `append_test.go` covers what readers
  find before, and after a failure.
- **Go opens a dataset whose fill values it cannot decode.** xarray refuses
  the whole dataset for one Zarr v3 `_FillValue` that it does not expect,
  such as the number `-9999.0` for floats, which it stores as base64, or any
  value for strings and dates. Go returns the error when that variable is
  read, and refuses writes to it. The comparisons read every variable, so
  they find both refusing (`numeric_fill_attribute` in `TestDatasets`);
  `undecodable_test.go` covers the rest.
- **Go reads the whole reference date of time units, or refuses it.** cftime
  reads the beginning and ignores the rest, and xarray leaves it the dates
  that pandas refuses and those of the calendars `datetime64` does not
  have. So xarray reads `2000-01-01 00:00 -6:00` without the offset in
  `noleap` (although it counts from it when it writes or appends), and in
  every calendar `+530` as 53 hours, `2000-01-01 6` as midnight and
  `2000-01-01+05:30` as 5:30. pandas takes the `5:30` of
  `2000-01-01 00:00 5:30` for the time of day. Go reads offsets of one to
  four digits, with a sign or without, as the CF conventions (section
  4.4.1) define them, in every calendar. It refuses a date with a number
  that has no clear meaning, as in `UTC+6`, which pandas reads as six hours
  west of UTC, and in `01-02-2000`. `TestReferenceDates` compares what is
  written in `noleap`, but not what is read back from units in such a form;
  `reference_dates_test.go` covers the rest.
- **xarray writes datetime64 values with NaT in units since a date before
  1678, and cannot read them back**: decoding fills NaT with the
  reference date, which `datetime64[ns]` cannot hold. Go writes the same
  store, and cannot read it back either. The write tests count such
  datasets as "known xarray issues" when they reopen them.
- **Go refuses times that an existing variable cannot hold.** Appends,
  regions and mode `a` encode times for the units and data type the
  variable has. Where whole numbers of these units cannot give the times,
  xarray counts in finer units, with a warning, but the variable keeps its
  `units`, so an hour appended to days reads back as a day. Numbers out of
  the data type's range wrap around, and NaT in an integer type other than
  int64 becomes the reference date unless there is a `_FillValue`. Times
  for a variable without units lose theirs. Go refuses all of these. In
  `TestWriteAppend` it refuses 15 appends and regions, which count as
  "known xarray issues" once the numbers xarray stored are seen to read
  back as other times. `TestTimesIntoExistingVariable` in
  `write_times_test.go` covers the rest.
- **Go counts times for an existing variable without a `calendar` in the
  standard one**, as readers do. xarray counts in the calendar of the
  values. After a reference date before 1582-10-15 these differ for
  `datetime64` too: in `hours since 0001-01-01`, an appended 2000-01-05
  reads back as 2000-01-03. The generated variables have a calendar, so
  none reaches this; `TestTimesIntoExistingVariable` covers it.
- **Go keeps consolidated metadata current.** When xarray writes a group
  of a store that already has consolidated metadata, it drops the summary
  in that Zarr v3 group's own zarr.json, as Go does. The other summaries
  that describe the group (those of the groups above it, and a Zarr v2
  group's own `.zmetadata`) it leaves as they were, unless it consolidates
  them, so readers that trust them miss what was written. Go rewrites
  their entries for the written group. The generated writes start from
  empty stores, so none reaches this.
- **Go measures the distances of `nearest` and tolerances exactly.** pandas
  computes them in the index's integer type, which wraps around: on an
  unsigned index `[0, 10]` it finds 10 nearest to 1, and on a signed one
  spanning more than half the `int64` range it can pick the farther label.
  It also compares a list of float labels with an integer index after
  casting the index to float64, so above 2⁵³ a float can match its
  neighbour, or make the index look non-unique. Go compares integers and
  floats exactly. `TestSel`'s only integer coordinate is small and signed,
  so none reaches this; `index_test.go` covers it.
- **Go refuses to index timedeltas in years or months.** pandas, which
  xarray indexes with, reads `timedelta64[Y]` and `timedelta64[M]` values
  as the dates that many years or months after 1970 (one month is 31 days,
  two are 59), and NumPy casts them with an average year of 365.2425 days.
  Neither is a fixed length, so `NewIndex` refuses them with
  `ErrUnsupported`. `TestSel`'s stores have no timedelta coordinates, so
  none reaches this; `TestTimedeltaIndexOtherUnits` in
  `index_internal_test.go` covers it.
- **Go refuses grid mapping names that would replace data.** rioxarray's
  `write_crs` and `write_transform` replace whatever variable the name
  names, a data variable included, with the scalar grid mapping, and
  `write_transform` writes `GeoTransform` to a dimension coordinate of
  that name. Go refuses names of dimensions and of variables other than
  scalar coordinates and grid mappings. The generated datasets have no
  variables of the generated names but scalar coordinates, so none
  reaches this.
- **Go stores the CRS of seven codes that GDAL replaces.** For EPSG:2163,
  3073, 3454, 3973, 3974 and 3975, which are deprecated, GDAL writes the
  code that came after them, and for EPSG:9311 a WKT1 without its spherical
  method. rasterio computes with the same CRS, so rioxarray's data and text
  fit each other. Go computes with the code's own CRS, as PROJ does, and
  stores pyproj's WKT2 of it. `TestWriteGeoreferencing` leaves these codes
  out; `TestStoredCRSPlace` in `crs_meta_test.go` covers them.
- **Go gives the pixels of a GeoTIFF no CRS if only ground control points
  locate them.** rioxarray gives them the CRS of the points, with the
  identity transform, and the points in an attribute that Go does not read.
  `rio.clip_box` then takes longitudes for pixel numbers. rasterio and GDAL
  keep that CRS apart from the image's, which has none. Go also has `x` and
  `y` of such a file, the positions of the pixels, which rioxarray leaves
  out. No file of `TestCOG` has such points; `TestControlPoints` in
  `cogsrc_test.go` covers them.
- **Go refuses a chunks encoding other than ints.** xarray turns
  `encoding["chunks"]` into a tuple and ignores it if its length is not the
  variable's number of dimensions, as Go does for a list of ints. It
  ignores anything else of the wrong length too: a string (`"bad"`, `""`,
  or `"auto"`, except on a 4-dimensional variable), a list of floats or
  strings, a dict. It also takes `True` for 1. Go refuses all of these
  with the message xarray gives a value of the right length. The
  generated encodings are ints or lists of ints, so none reaches this;
  `TestChunkEncodings` in `write_safety_test.go` covers it.
- **Go does not cast numbers to strings.** Values written into an
  existing string variable (in mode "a", an append or a region) take the
  encoding it was read with, `StringDType()`, and xarray casts numbers to
  strings with it. Go refuses the cast. The generated appends and region
  writes have no string variables, so none reaches this;
  `TestRejectedWritesPreserveStore` in `write_safety_test.go` covers it.

## Wire format

Requests and answers are JSON objects, one per line. Arrays travel as
`{"dtype": NumPy name, "shape": [...], "data": base64}` (little-endian), as
`{"strings": [...]}`, or, for cftime dates, as
`{"dates": [[y, m, d, H, M, S, µs], ...], "calendar", "has_year_zero"}`.
Floats JSON cannot hold travel as `{"__float__": "nan"}`, NumPy scalars as
`{"__np__": [dtype, value]}` (`[real, imaginary]` for complex ones), and
labels as `{"__datetime__": ...}`, `{"__timedelta__": ns}` or
`{"__slice__": [start, stop, step]}`. Python's `NaN` and `Infinity` tokens
in answers are read as strings.
