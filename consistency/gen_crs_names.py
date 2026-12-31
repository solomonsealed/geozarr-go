"""Generates ../crs_names.txt.gz: the names and aliases of the datums and
geographic CRSs in PROJ's database (pyproj's copy of it), with their
ellipsoids and prime meridians, so that Go finds the ellipsoid of a CF grid
mapping that only names its datum or its geographic CRS, as pyproj does.

    .venv/bin/python -I consistency/gen_crs_names.py
"""

import collections
import gzip
import os
import re
import sqlite3

import pyproj

HERE = os.path.dirname(os.path.abspath(__file__))

# Every name: of a datum or a CRS, whether it is deprecated, its authority,
# whether it is an alias, and the datum's ellipsoid and prime meridian.
NAMES = """
WITH named AS (
  SELECT 0 AS is_crs, deprecated, auth_name, 0 AS is_alias, name, auth_name AS datum_auth_name, code AS datum_code
    FROM geodetic_datum
  UNION ALL SELECT 0, d.deprecated, d.auth_name, 1, n.alt_name, d.auth_name, d.code
    FROM alias_name n JOIN geodetic_datum d USING (auth_name, code) WHERE n.table_name = 'geodetic_datum'
  UNION ALL SELECT 1, deprecated, auth_name, 0, name, datum_auth_name, datum_code
    FROM geodetic_crs WHERE type LIKE 'geographic%'
  UNION ALL SELECT 1, c.deprecated, c.auth_name, 1, n.alt_name, c.datum_auth_name, c.datum_code
    FROM alias_name n JOIN geodetic_crs c USING (auth_name, code) WHERE n.table_name = 'geodetic_crs' AND c.type LIKE 'geographic%'
)
SELECT named.name, e.semi_major_axis * u.conv_factor, e.inv_flattening, e.semi_minor_axis * u.conv_factor, p.name, p.longitude
  FROM named
  JOIN geodetic_datum d ON d.auth_name = datum_auth_name AND d.code = datum_code
  JOIN ellipsoid e ON e.auth_name = d.ellipsoid_auth_name AND e.code = d.ellipsoid_code
  JOIN unit_of_measure u ON u.auth_name = e.uom_auth_name AND u.code = e.uom_code
  JOIN prime_meridian p ON p.auth_name = d.prime_meridian_auth_name AND p.code = d.prime_meridian_code
  ORDER BY named.deprecated, is_crs, named.auth_name != 'EPSG', named.auth_name, is_alias, named.name, d.code
"""


def key(name):
    """The name as nameKey in crs_names.go spells it."""
    name = re.sub(r"^(gcs|d)_", "", name.lower())
    return re.sub(r"(?<=[a-z])19(?=\d\d)", "", re.sub(r"[^a-z0-9]", "", name))


def main():
    db = sqlite3.connect(os.path.join(pyproj.datadir.get_data_dir(), "proj.db"))
    found = {}
    for name, a, rf, b, meridian, longitude in db.execute(NAMES):
        # The first counts where two have the same name.
        found.setdefault(key(name), (repr(a), repr(rf or 0), repr(0 if rf or b is None else b), meridian if longitude else ""))
    lines = collections.defaultdict(list)
    for k, geodesy in found.items():
        lines["\t".join(geodesy)].append(k)
    out = os.path.join(HERE, "..", "crs_names.txt.gz")
    with gzip.GzipFile(out, "wb", mtime=0) as f:
        for geodesy, names in sorted(lines.items()):
            f.write(f"{geodesy}\t{' '.join(sorted(names))}\n".encode())
    print(f"{len(found)} names, {len(lines)} ellipsoids and prime meridians, {os.path.getsize(out)} bytes (PROJ {pyproj.proj_version_str})")


if __name__ == "__main__":
    main()
