"""Generates ../crs_meta.json.gz: for every CRS code geodesy-go knows, the
WKT GDAL writes for it (rasterio's CRS.to_wkt()) and the grid mapping
attributes rioxarray's write_crs gives it (pyproj's CF grid mapping, and
that WKT as crs_wkt and spatial_ref), so that Go writes them byte for
byte.

Where GDAL's WKT places things elsewhere than the code does, it has pyproj's
WKT2 of the code instead, with the attributes pyproj gives that. GDAL writes
the replacement of a deprecated code, such as EPSG:4457 for EPSG:3454, and
its WKT1 has no name for the spherical method of EPSG:9311. That suits
rasterio, which computes with the same CRS, but Go computes with the code's
own, as PROJ does.

    .venv/bin/python -I consistency/gen_crs_meta.py
"""

import gzip
import json
import os
import re
import subprocess
import warnings

warnings.simplefilter("ignore")

import numpy as np  # noqa: E402
import pyproj  # noqa: E402
import rasterio.crs  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))

# The UTM families of geodesy-go's crs_epsg.go: (base, first zone, last
# zone).
UTM = [(32600, 1, 60), (32700, 1, 60), (32200, 1, 60), (32300, 1, 60), (26900, 1, 23), (26700, 3, 22), (25800, 28, 38), (28300, 48, 58), (7800, 46, 59)]


def codes():
    # The table of the geodesy-go version go.mod requires.
    geodesy = subprocess.run(
        ["go", "list", "-m", "-f", "{{.Dir}}", "github.com/solomonsealed/geodesy-go"],
        cwd=os.path.join(HERE, ".."), check=True, capture_output=True, text=True,
    ).stdout.strip()
    table = open(os.path.join(geodesy, "crs_epsg_table.go")).read()
    out = [f"EPSG:{c}" for c in re.findall(r"^\t(\d+): ", table, re.M)]
    for base, first, last in UTM:
        out += [f"EPSG:{base + z}" for z in range(first, last + 1)]
    return ["OGC:CRS84", "OGC:CRS83", "OGC:CRS27"] + sorted(set(out), key=lambda c: int(c.split(":")[1]))


def same_place(code, wkt):
    """Whether a WKT gives the coordinates that PROJ gives for a code, to 1 mm."""
    a, b = pyproj.CRS.from_user_input(code), pyproj.CRS.from_wkt(wkt)
    if a.is_geographic:
        return b.is_geographic
    lon, lat = np.meshgrid(np.arange(-180, 180, 5), np.arange(-88, 89, 4))
    x, y = (pyproj.Transformer.from_crs(c.geodetic_crs, c, always_xy=True).transform(lon, lat) for c in (a, b))
    near = np.hypot(*x) < 1e7  # not where a projection runs off to infinity
    return bool(near.any()) and np.allclose(np.array(x)[:, near], np.array(y)[:, near], rtol=0, atol=1e-3)


def main():
    import rioxarray  # noqa: F401
    import xarray as xr

    meta = {}
    for code in codes():
        # What rioxarray writes, through rasterio (GDAL replaces deprecated
        # codes) and pyproj.
        da = xr.DataArray(np.zeros((1, 1)), dims=("y", "x")).rio.write_crs(code)
        attrs = da.spatial_ref.attrs
        wkt = rasterio.crs.CRS.from_user_input(code).to_wkt()
        if not same_place(code, wkt):
            attrs = pyproj.CRS.from_user_input(code).to_cf()
            wkt = attrs["spatial_ref"] = attrs["crs_wkt"]
            print(f"{code}: GDAL writes another CRS")
        meta[code] = {
            "wkt": wkt,
            "attrs": [[k, list(v) if isinstance(v, tuple) else v] for k, v in attrs.items()],
        }
    out = os.path.join(HERE, "..", "crs_meta.json.gz")
    with gzip.GzipFile(out, "wb", mtime=0) as f:
        f.write(json.dumps(meta, sort_keys=True).encode())
    print(f"{len(meta)} codes, {os.path.getsize(out)} bytes")


if __name__ == "__main__":
    main()
