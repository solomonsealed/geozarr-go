"""Generates ../crs_epsg_table.go: PROJ strings, names and datum names of
common EPSG CRSs, from pyproj (the PROJ database), and the WKT1 names
(GDAL's and ESRI's) of their datums and of the datums of datum shifts, with
the names PROJ reads them as. The UTM families are computed in Go instead.

    .venv/bin/python -I consistency/gen_epsg.py
"""

import os
import re
import warnings

warnings.simplefilter("ignore")

import pyproj  # noqa: E402

SUPPORTED = {"longlat", "tmerc", "utm", "lcc", "merc", "webmerc", "stere", "ups", "sterea", "aea", "laea", "geos", "sinu", "cea", "eqc"}

GEOGRAPHIC = [4326, 4269, 4258, 4283, 7844, 4167, 4674, 6668, 4612, 4490, 4230, 4277, 4322, 4267, 4019, 4617, 4148, 4152, 4171, 4135, 4618, 4326, 4807, 4740, 4284, 4314, 4746, 4755, 4759]

PROJECTED = [
    3857, 3395, 4087, 32662, 3035, 3034, 5070, 6350, 3413, 3031, 3976, 3995, 3996, 6933, 6931, 6932,
    27700, 2154, 3577, 3112, 2193, 28992, 3067, 3006, 3338, 3005, 3978, 3979, 9311, 2163, 3573, 3574,
    3575, 3576, 3571, 3572, 3832, 3994, 3308, 3111, 32198, 3348, 2180, 3763, 3301, 3346, 5641, 3411,
    3412, 32661, 32761, 2263, 2227, 2272, 3857, 5041, 5042, 3410, 3408, 3409, 3973, 3974, 3975, 6931,
    3577, 3112, 7856, 8857, 54009, 3087, 3086, 6355, 2988, 3043, 3044, 2056, 21781, 31370, 3812, 3416,
    2100, 2039, 23700, 3414, 3375, 3376, 3168, 29873, 3062, 3059, 3070, 3071, 3072, 3073, 3074, 3082,
    3083, 3084, 3085, 102003, 5514, 2062, 3080, 3081, 26986, 2275, 2276, 2277, 2278, 2264, 2229,
    2230, 2232, 2240, 2248, 2263, 2268, 2283, 2284, 2285, 2286, 2869, 6539, 6538, 3420, 3417, 3433,
    3435, 3436, 3438, 3440, 3442, 3443, 3444, 3445, 3446, 3447, 3448, 3449, 3450, 3451, 3452, 3453,
    3454, 3455, 3456, 3457, 3458, 3459, 3460, 3461, 3462, 3463, 3464, 3465, 3466, 3467, 3468, 3469,
    3470, 3471, 3472, 3473, 3474, 3475, 3476, 3477, 3478, 3479, 3480, 3481, 3482, 3483, 3484, 3485,
    3486, 3487, 3488, 3489, 3490, 3491, 3492, 3493, 3494, 3495, 3496, 3497, 3498, 3499, 3500, 3501,
    2154, 3942, 3943, 3944, 3945, 3946, 3947, 3948, 3949, 3950, 25884, 3106, 3107, 2193, 2134, 2135,
    3297, 3832, 3460, 6703, 32761, 32661, 5181, 5179, 5186, 5187, 5174, 5178, 2097, 2326, 3826, 3828,
    32198, 2947, 2950, 2951, 2952, 3979, 3347, 3348, 3401, 3402, 3403, 3404, 3405, 3406, 3407, 3157,
    3158, 3159, 3160, 2955, 2956, 2957, 2958, 2959, 2960, 2961, 2962,
]

# The UTM families of crs_epsg.go: a code of each, for its datum.
UTM = [32601, 32701, 32201, 32301, 26901, 26703, 25828, 28348, 7846]

# Geographic CRSs of the datums of datum shifts (NAD83(2011), ITRF2008,
# ITRF2014, ITRF2020, and WGS 84 (G1762), (G2139) and (G2296)), and the
# vertical CRSs of compound CRSs (NAVD88, EGM96 and EGM2008 heights).
DATUMS = [6318, 8999, 9000, 9990, 9057, 9755, 10606]
VERTICAL = [5703, 5773, 3855]


def datum_aliases(codes, vertical):
    """The WKT1 datum names PROJ reads as other names: GDAL's containing
    "_" (which PROJ looks up in its database by equivalent names), and
    ESRI's (which it looks up as ESRI aliases)."""
    aliases = {}
    for code in codes + vertical:
        crs = pyproj.CRS.from_epsg(code)
        if code not in vertical:
            crs = crs.geodetic_crs
        for fmt in ("WKT1_GDAL", "WKT1_ESRI"):
            wkt = crs.to_wkt(fmt)
            m = re.search(r'\b(?:VERT_DATUM|VDATUM)\["([^"]*)"' if code in vertical else r'\bDATUM\["([^"]*)"', wkt or "")
            if not m or fmt == "WKT1_GDAL" and "_" not in m.group(1):
                continue
            read = pyproj.CRS.from_wkt(wkt)
            name = (read.sub_crs_list[-1] if code in vertical and read.is_compound else read).datum.name
            if name != m.group(1):
                aliases[m.group(1)] = name
    keys = {}
    for alias, name in aliases.items():
        k = equivalent_key(alias)
        if keys.setdefault(k, name) != name:
            raise SystemExit(f"{alias!r} is equivalent to names of {keys[k]!r} and {name!r}")
    return aliases


def equivalent_key(s):
    """Names as datumKey in ../crs_datum.go compares them."""
    return "".join(c for c in s.lower() if c not in " _-/().&,")


def main():
    entries = {}
    for code in GEOGRAPHIC + PROJECTED:
        try:
            crs = pyproj.CRS.from_epsg(code)
        except pyproj.exceptions.CRSError:
            continue
        p4 = crs.to_proj4()
        if crs.coordinate_operation is not None and crs.coordinate_operation.method_code == "1024":
            # Pseudo-Mercator: PROJ projects it with webmerc (its PROJ
            # string's spherical merc is equivalent, but loses the method).
            p4 = "+" + crs.coordinate_operation.to_proj4().split("+step +")[-1]
        if not p4:
            continue
        parts = [p for p in p4.split() if not p.startswith(("+type=", "+no_defs", "+towgs84=", "+nadgrids=", "+wktext"))]
        proj = next((p.split("=", 1)[1] for p in parts if p.startswith("+proj=")), None)
        if proj not in SUPPORTED or any(p.startswith(("+axis=", "+pm=", "+approx")) for p in parts):
            continue
        entries[code] = (" ".join(parts), crs.name, crs.datum.name)
    aliases = datum_aliases(sorted(entries) + UTM + DATUMS, VERTICAL)
    lines = [
        "// Code generated by consistency/gen_epsg.py from pyproj " + pyproj.__version__ + " (PROJ " + pyproj.proj_version_str + "); DO NOT EDIT.",
        "",
        "package geozarr",
        "",
        "// epsgTable holds PROJ strings, names and datum names of common EPSG",
        "// CRSs.",
        "var epsgTable = map[int][3]string{",
    ]
    for code in sorted(entries):
        p4, name, datum = entries[code]
        lines.append(f"\t{code}: {{{go_str(p4)}, {go_str(name)}, {go_str(datum)}}},")
    lines += [
        "}",
        "",
        "// datumAliases maps WKT1 names of datums (GDAL's and ESRI's) to the names",
        "// PROJ reads them as.",
        "var datumAliases = map[string]string{",
    ]
    for alias in sorted(aliases):
        lines.append(f"\t{go_str(alias)}: {go_str(aliases[alias])},")
    lines.append("}")
    out = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "crs_epsg_table.go")
    with open(out, "w") as f:
        f.write("\n".join(lines) + "\n")
    print(f"{len(entries)} codes, {len(aliases)} datum aliases")


def go_str(s):
    return '"' + s.replace("\\", "\\\\").replace('"', '\\"') + '"'


if __name__ == "__main__":
    main()
