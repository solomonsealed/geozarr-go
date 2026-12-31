"""Writes the GeoTIFFs in ../cogsrc/testdata with GDAL, through rasterio
(whose wheels bundle GDAL 3.12.2), for cogsrc's tests and TestCOG:

    .venv/bin/python -I consistency/gen_cogs.py

Each is small and covers a layout or a part of the mapping to a dataset:

- dem.tif: a Copernicus DEM tile in miniature: a COG of float32, Deflate
  with the floating-point predictor, EPSG:4326 with PixelIsPoint, cells
  three times taller than wide in degrees (as at 70°N), no nodata, and two
  overviews.
- rgb.tif: a COG of three uint8 bands, pixel-interleaved, in 32 × 32 tiles
  that the image's 70 × 50 cuts at its edges, EPSG:32633, nodata 0, band
  descriptions, and metadata items rioxarray parses as numbers and lists.
- planar.tif: a BigTIFF of two int16 bands, band-interleaved in 16 × 16
  tiles, Deflate with the horizontal predictor, nodata, scale and offset,
  units, and a user-defined Lambert azimuthal equal-area CRS.
- strips.tif: a big-endian, stripped (5 rows per strip) file of two uint16
  bands with different scales, PackBits, and a user-defined transverse
  Mercator CRS in US survey feet on NAD83.
- sinu.tif: a COG of float64, ZSTD, NaN nodata, and MODIS's sinusoidal
  CRS on a sphere.
- polar.tif: float32 on a user-defined polar stereographic CRS (variant B),
  with a nodata value float32 rounds.
- lcc.tif: int64 with nodata on a user-defined Lambert conformal conic CRS
  on the GRS 1980 ellipsoid.
- plain.tif: uint8 with neither a CRS nor a transform.
- packed.tif and unpacked.tif: a packed netCDF variable as gdal_translate
  converts it without and with -unscale: int16 with a scale and an offset,
  and their float32 values with neither. Both bands have the variable's
  attributes scale_factor and add_offset as metadata items.
"""

import os
import warnings

warnings.simplefilter("ignore")

import numpy as np  # noqa: E402
import rasterio  # noqa: E402
from rasterio.crs import CRS  # noqa: E402
from rasterio.transform import Affine  # noqa: E402

OUT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "cogsrc", "testdata")


def write(name, data, *, crs=None, transform=None, nodata=None, tags=None, band_tags=None,
          descriptions=None, units=None, scales=None, offsets=None, **opts):
    data = np.asarray(data)
    count, height, width = data.shape
    profile = dict(width=width, height=height, count=count, dtype=data.dtype, nodata=nodata, **opts)
    if crs is not None:
        profile["crs"] = crs
    if transform is not None:
        profile["transform"] = transform
    path = os.path.join(OUT, name)
    with rasterio.open(path, "w", **profile) as dst:
        if tags:
            dst.update_tags(**tags)
        if band_tags:
            dst.update_tags(1, **band_tags)
        if descriptions:
            dst.descriptions = descriptions
        if units:
            dst.units = units
        if scales:
            dst.scales = scales
        if offsets:
            dst.offsets = offsets
        dst.write(data)
    print(name, os.path.getsize(path), "bytes")


def main():
    os.makedirs(OUT, exist_ok=True)
    rng = np.random.default_rng(11)

    # dem.tif
    rows, cols = np.mgrid[0:180, 0:60]
    dem = np.round(4 * (400 + 120 * np.sin(rows / 23.0) * np.cos(cols / 11.0) + rows * 0.75)) / 4
    dx, dy = 1 / 1200, 1 / 3600
    write("dem.tif", dem[None].astype("float32"), crs=CRS.from_epsg(4326),
          transform=Affine(dx, 0, 20 - dx / 2, 0, -dy, 70.05 + dy / 2),
          tags={"AREA_OR_POINT": "Point"}, driver="COG", compress="DEFLATE",
          predictor="FLOATING_POINT", blocksize=64, overview_resampling="NEAREST")

    # rgb.tif
    rgb = (np.mgrid[0:3, 0:50, 0:70].sum(axis=0) * 3 + rng.integers(0, 4, size=(3, 50, 70))).astype("uint8")
    rgb[:, :4, :6] = 0
    write("rgb.tif", rgb, crs=CRS.from_epsg(32633), transform=Affine(10, 0, 500000, 0, -10, 5000000),
          nodata=0, descriptions=("red", "green", "blue"),
          tags={"ANSWER": "42", "RATIO": " 3.5 ", "LIST": "{1, 2.5,3}", "BAD_LIST": "{1,a}",
                "NAME": "fixture", "BIG": "123456789012345678901234567890", "UNDERSCORE": "1_000"},
          band_tags={"STATISTICS_MEAN": "12.5", "RATIO": "7"},
          driver="COG", blocksize=32, overviews="NONE")

    # planar.tif
    planar = rng.integers(-3000, 3000, size=(2, 24, 40), dtype="int16")
    planar[0, 0, :5] = -9999
    planar[1, 10:12, 20:30] = -9999
    write("planar.tif", planar,
          crs=CRS.from_proj4("+proj=laea +lat_0=45 +lon_0=-100 +x_0=0 +y_0=0 +datum=WGS84 +units=m +no_defs"),
          transform=Affine(1000, 0, -20000, 0, -1000, 12000), nodata=-9999,
          scales=(0.01, 0.01), offsets=(-5, -5), units=("m", "m"),
          driver="GTiff", tiled=True, blockxsize=16, blockysize=16, interleave="band",
          compress="DEFLATE", predictor=2, bigtiff="YES")

    # strips.tif
    strips = rng.integers(0, 60000, size=(2, 20, 30), dtype="uint16")
    write("strips.tif", strips,
          crs=CRS.from_proj4("+proj=tmerc +lat_0=31 +lon_0=-110.166666666667 +k=0.9999 +x_0=213360 +y_0=0 "
                             "+datum=NAD83 +units=us-ft +no_defs"),
          transform=Affine(30, 0, 700000, 0, -30, 900000), scales=(0.5, 2.0), offsets=(0, 0),
          driver="GTiff", tiled=False, blockysize=5, interleave="pixel", compress="PACKBITS",
          endianness="BIG")

    # sinu.tif
    sinu = rng.normal(size=(1, 24, 24))
    sinu[0, 3:6, 7:9] = np.nan
    size = 463.31271652791656
    write("sinu.tif", sinu,
          crs=CRS.from_proj4("+proj=sinu +lon_0=0 +x_0=0 +y_0=0 +R=6371007.181 +units=m +no_defs"),
          transform=Affine(size, 0, -10007554.677, 0, -size, 5559752.598333), nodata=np.nan,
          driver="COG", compress="ZSTD", predictor="YES", blocksize=32, overviews="NONE")

    # polar.tif
    polar = rng.normal(size=(1, 20, 20)).astype("float32")
    polar[0, 5, 5:9] = -9999.123
    write("polar.tif", polar, nodata=-9999.123,
          crs=CRS.from_proj4("+proj=stere +lat_0=90 +lat_ts=60 +lon_0=10 +k=1 +x_0=0 +y_0=0 +datum=WGS84 +units=m +no_defs"),
          transform=Affine(25000, 0, -250000, 0, -25000, 250000),
          driver="GTiff", tiled=True, blockxsize=16, blockysize=16, compress="LZW")

    # lcc.tif
    lcc = rng.integers(-(2**40), 2**40, size=(1, 8, 8), dtype="int64")
    lcc[0, 0, 0] = -9999
    write("lcc.tif", lcc,
          crs=CRS.from_proj4("+proj=lcc +lat_0=40 +lon_0=-97 +lat_1=33 +lat_2=45 +x_0=0 +y_0=0 +ellps=GRS80 +units=m +no_defs"),
          transform=Affine(5000, 0, -20000, 0, -5000, 20000), nodata=-9999, driver="GTiff")

    # plain.tif
    write("plain.tif", np.arange(48, dtype="uint8").reshape(1, 6, 8), driver="GTiff")

    # packed.tif, unpacked.tif
    packed = np.arange(-1000, -976, dtype="int16").reshape(1, 4, 6)
    t2m = dict(crs=CRS.from_epsg(4326), transform=Affine(0.25, 0, 10, 0, -0.25, 50),
               band_tags={"scale_factor": "0.01", "add_offset": "285"}, driver="GTiff")
    write("packed.tif", packed, scales=(0.01,), offsets=(285,), **t2m)
    write("unpacked.tif", (packed * 0.01 + 285).astype("float32"), **t2m)


if __name__ == "__main__":
    main()
