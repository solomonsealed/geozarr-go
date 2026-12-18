# Contributing to geozarr-go

Use the Go version in [go.mod](go.mod). The [quick start](README.md#quick-start)
shows how to open, select, georeference and write a dataset, with each snippet
taken from a tested example. For concrete changes, start with
[`ExampleDataset_Sel`](example_test.go#L87) for decoding and label selection,
and [`ExampleWrite`](example_test.go#L202) for writes, CRSs and pyramids.

## Run the checks

From a clean checkout, run the shared offline check.

```sh
./scripts/check
```

It checks formatting, module tidiness and vet, builds for js/wasm and
wasip1/wasm, and runs the tests under the race detector with `GOWORK=off`.
The [consistency tests](consistency/README.md) replay recorded Python answers,
so it needs no Python. See [Testing](README.md#testing).

CI's `verify` job also runs Staticcheck. Use the same pinned version locally
with `GOWORK=off go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...`.

The live comparison runs the same tests against the Python stack pinned in
[requirements.txt](consistency/requirements.txt). Run it on arm64 macOS, where
the recordings were made and where CI's `consistency` job runs it for every
PR. The reference libraries round differently on other platforms.

```sh
python3.13 -m venv .venv
.venv/bin/pip install -r consistency/requirements.txt
GEOZARR_PYTHON=.venv/bin/python go test ./consistency/
```

After changing a consistency test or a pin, re-record there by adding
`-geozarr.record` to the last command, and explain each recording the PR
changes. Dependabot doesn't update requirements.txt, because each bump needs a
re-record.

## Review a change

- Reads and writes match xarray, rioxarray and zarr-python at the pinned
  versions. A disagreement is a bug unless
  [Where Go and Python differ on purpose](consistency/README.md#where-go-and-python-differ-on-purpose)
  lists it. Add a new difference there with a test.
- Make changes to CRS parsing, projections, datum shifts and vertical grids
  in [geodesy-go](https://github.com/solomonsealed/geodesy-go), whose types
  this package aliases, and require its release here. Check CRS changes
  here against PROJ: `TestCRSCodes` and `TestCRSCF` compare with pyproj, and
  [crs_test.go](crs_test.go) and [vgrid_test.go](vgrid_test.go) record the
  `proj` and `cct` commands their values come from. Record the PROJ version
  with new values.
- For `Write`, `WriteCRS`, `WriteTransform` and pyramids, describe the
  encoding choices (dtype, scale and offset, fill values, time units, chunks
  and codecs) and the CRS and its units. Show what remains readable after a
  rejected write, as [write_safety_test.go](write_safety_test.go) does, and
  reopen what was written with a fresh `geozarr.Open`.
- CI actions are pinned to release commits with the release in a comment, and
  Dependabot proposes Go module and action updates weekly. Pin a new action
  the same way, and review a pin update as [ci.yml](.github/workflows/ci.yml)
  describes.
- Target `main` for independent PRs. Target the parent branch for a dependent
  PR and say which PR merges first. After the parent lands, recheck the base,
  incremental diff, and tests. For changes spanning repos, link the provider
  PR and test the consumer with a fetchable module version and `GOWORK=off`.

## Prepare a release candidate

Record the candidate commit, Go version, tested platforms, dependency and
migration notes, and compatibility results: a live run on arm64 macOS with
`GEOZARR_ICECHUNK_LIVE=1`, its summary line and `TestOracleVersions`, as in
the [release checklist](https://github.com/solomonsealed/geozarr-go/issues/22).
Include a downstream check or explain why one does not apply. For example, pin
the candidate in [icechunk-utm](https://github.com/solomonsealed/icechunk-utm)
with `GOWORK=off`, open a dataset the candidate wrote through it, and record
the exact icechunk-utm commit used.
