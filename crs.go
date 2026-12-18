package geozarr

import (
	geodesy "github.com/solomonsealed/geodesy-go"
	"github.com/solomonsealed/geozarr-go/internal/geoerr"
)

// The CRS, projection and datum code is geodesy-go's
// (github.com/solomonsealed/geodesy-go), which was extracted from this
// package. Its types are aliased here, so a geozarr.CRS is a geodesy.CRS
// and either package's functions take it.

// A CRS is a coordinate reference system: geographic (longitude and
// latitude), or projected with one of the projections geodesy-go
// implements (the PROJ projections tmerc, utm, lcc, merc, webmerc, stere,
// ups, sterea, aea, laea, geos, sinu, cea and eqc), or rotated longitude
// and latitude (PROJ's ob_tran). See geodesy.CRS for its methods.
//
// Coordinates go from the CRS's own geographic coordinates: longitude and
// latitude in degrees on its ellipsoid. Datum shifts (from WGS 84, say)
// are not applied, except by a Transformer; for most data they are below a
// pixel, but they can reach some hundred metres.
type CRS = geodesy.CRS

// A Transformer transforms coordinates from one CRS to another with the
// datum shift between their datums, as PROJ's proj_create_crs_to_crs does.
// See geodesy.Transformer.
type Transformer = geodesy.Transformer

// A Helmert is a time-dependent Helmert transformation between geocentric
// frames, as PROJ's helmert applies it. See geodesy.Helmert.
type Helmert = geodesy.Helmert

// ErrUnsupported is wrapped by errors for what this package or geodesy-go
// does not implement: values xarray would decode to Python objects other
// than dates, encodings, projections, datums and datum shifts. It is
// geodesy-go's, so errors.Is holds with either package's. Diagnostics created
// here retain the geozarr prefix.
var ErrUnsupported = geodesy.ErrUnsupported

// ErrOutsideDomain is wrapped by errors for coordinates a projection
// cannot transform, and for points a vertical grid does not cover. It is
// geodesy-go's.
var ErrOutsideDomain = geodesy.ErrOutsideDomain

var (
	errUnsupported   = geoerr.Unsupported
	errOutsideDomain = geoerr.OutsideDomain
)

// ErrInvalidProjection is wrapped by the errors of a CRS whose projection
// parameters PROJ would not project with (UTM on a sphere, say): as with
// PROJ, the CRS reads, but transformations fail. It is geodesy-go's.
var ErrInvalidProjection = geodesy.ErrInvalidProjection

// ParseCRS parses a CRS definition: an authority code ("EPSG:4326",
// "OGC:CRS84"), WKT (WKT1, as GDAL or ESRI write it, or WKT2), PROJJSON,
// or a PROJ string, as geodesy.ParseCRS does. It refuses WKT or PROJJSON
// nested deeper than 64 levels.
func ParseCRS(def string) (*CRS, error) { return geodesy.ParseCRS(def) }

// ParseWKT parses a WKT CRS definition, as geodesy.ParseWKT does.
func ParseWKT(s string) (*CRS, error) { return geodesy.ParseWKT(s) }

// ParsePROJJSON parses a PROJJSON CRS definition, as geodesy.ParsePROJJSON
// does.
func ParsePROJJSON(doc []byte) (*CRS, error) { return geodesy.ParsePROJJSON(doc) }

// CRSFromPROJJSON reads a decoded PROJJSON CRS definition, as
// geodesy.CRSFromPROJJSON does.
func CRSFromPROJJSON(m map[string]any) (*CRS, error) { return geodesy.CRSFromPROJJSON(m) }

// ParseProjString parses a PROJ string ("+proj=utm +zone=33
// +datum=WGS84"), for the projections geodesy-go implements, as
// geodesy.ParseProjString does.
func ParseProjString(s string) (*CRS, error) { return geodesy.ParseProjString(s) }

// CRSFromCode returns the CRS of an authority code: "EPSG:<n>" (the UTM
// zones of WGS 84, WGS 72, NAD83, NAD27, ETRS89, GDA94 and GDA2020, and
// geodesy-go's common EPSG CRSs), "OGC:CRS84", "OGC:CRS83" and
// "OGC:CRS27", or a code given to RegisterCRS, as geodesy.CRSFromCode
// does.
func CRSFromCode(code string) (*CRS, error) { return geodesy.CRSFromCode(code) }

// RegisterCRS makes CRSFromCode (and ParseCRS) resolve code ("EPSG:2056")
// to a definition in any form ParseCRS reads. It registers the code with
// geodesy.RegisterCRS, so geodesy-go's functions resolve it too.
func RegisterCRS(code, def string) { geodesy.RegisterCRS(code, def) }

// KnownCodes lists the codes CRSFromCode resolves without RegisterCRS, as
// geodesy.KnownCodes does.
func KnownCodes() []string { return geodesy.KnownCodes() }

// TransformCoords transforms coordinates from one CRS to another, through
// their geographic coordinates (without datum shifts: see NewTransformer),
// as geodesy.TransformCoords does.
func TransformCoords(from, to *CRS, x, y float64) (float64, float64, error) {
	return geodesy.TransformCoords(from, to, x, y)
}

// NewTransformer returns the transformation from one CRS to another, as
// geodesy.NewTransformer does. If their datums (CRS.Datum) differ, it
// shifts between them as PROJ does, between NAD83(2011), ITRF2008,
// ITRF2014, ITRF2020, and WGS 84's realizations G1762, G2139 and G2296;
// others wrap ErrUnsupported.
func NewTransformer(from, to *CRS) (*Transformer, error) { return geodesy.NewTransformer(from, to) }
