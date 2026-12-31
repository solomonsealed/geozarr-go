package cogsrc

import (
	"slices"

	geotiff "github.com/solomonsealed/geotiff-go"
	"github.com/solomonsealed/geotiff-go/geokeys"
)

// verticalUnit returns the unit of the heights of an image with a vertical
// CRS, by its name in PROJ: "" if it has none, or one that is not known. GDAL
// gives it to every band without a unit of its own.
func verticalUnit(img *geotiff.Image) string {
	keys := img.GeoKeys()
	if keys == nil {
		return ""
	}
	c := keys.CRS()
	switch {
	case c.ProjectedCRS == 0 && c.GeodeticCRS == 0: // GDAL reads no CRS
		return ""
	case c.VerticalCRS != 0 && c.VerticalCRS != geokeys.UserDefined: // whatever VerticalUnits says
		in := func(r [2]int) bool { return r[0] <= c.VerticalCRS && c.VerticalCRS <= r[1] }
		if slices.ContainsFunc(metreCRSs, in) {
			return "metre"
		}
		return footCRSs[c.VerticalCRS]
	case c.VerticalUnits != 0:
		return lengthUnits[c.VerticalUnits]
	case c.VerticalCRS != 0 || c.VerticalDatum != 0:
		return "metre"
	}
	return ""
}

// lengthUnits are the EPSG units of heights.
var lengthUnits = map[int]string{9001: "metre", 9002: "foot", 9003: "US survey foot", 9036: "kilometre", 9095: "British foot (1936)"}

// The 299 EPSG vertical CRSs of PROJ 9.8.1's database (vertical_crs, with the
// unit of their axis): first those that are not in metres.
var footCRSs = map[int]string{
	5702: "US survey foot", 5614: "foot", 5754: "British foot (1936)", 6130: "foot", 6131: "foot", 6132: "foot",
	6358: "US survey foot", 6359: "US survey foot", 6360: "US survey foot", 8050: "foot", 8051: "foot",
	8052: "US survey foot", 8053: "US survey foot", 8228: "foot", 8897: "foot", 10919: "US survey foot",
}

var metreCRSs = [][2]int{ // from and to
	{3855, 3855}, {3886, 3886}, {3900, 3900}, {4440, 4440}, {4458, 4458}, {5193, 5193}, {5195, 5195}, {5214, 5214},
	{5237, 5237}, {5317, 5317}, {5336, 5336}, {5597, 5597}, {5600, 5613}, {5615, 5621}, {5701, 5701}, {5703, 5706},
	{5709, 5753}, {5755, 5799}, {5829, 5829}, {5831, 5831}, {5843, 5843}, {5861, 5874}, {5941, 5941}, {6178, 6187},
	{6357, 6357}, {6638, 6644}, {6647, 6647}, {6693, 6695}, {6916, 6916}, {7446, 7447}, {7651, 7652}, {7699, 7700},
	{7707, 7707}, {7832, 7832}, {7837, 7837}, {7839, 7839}, {7841, 7841}, {7888, 7890}, {7962, 7962}, {7968, 7968},
	{7976, 7976}, {7979, 7979}, {8089, 8089}, {8266, 8267}, {8357, 8358}, {8378, 8378}, {8434, 8434}, {8675, 8675},
	{8690, 8691}, {8841, 8841}, {8881, 8881}, {8904, 8904}, {8911, 8911}, {9130, 9130}, {9245, 9245}, {9255, 9255},
	{9274, 9274}, {9279, 9279}, {9287, 9288}, {9303, 9303}, {9335, 9335}, {9351, 9351}, {9389, 9390}, {9392, 9402},
	{9451, 9451}, {9458, 9458}, {9471, 9471}, {9650, 9651}, {9663, 9663}, {9666, 9666}, {9669, 9669}, {9672, 9672},
	{9675, 9675}, {9681, 9681}, {9721, 9722}, {9923, 9923}, {9927, 9927}, {10150, 10151}, {10190, 10190}, {10349, 10349},
	{10352, 10354}, {10364, 10364}, {10370, 10379}, {10482, 10485}, {10547, 10552}, {10565, 10565}, {10588, 10588}, {10642, 10642},
	{10649, 10650}, {10678, 10678}, {10740, 10740}, {10763, 10763}, {10900, 10900}, {10918, 10918}, {10999, 10999}, {11157, 11157},
	{20000, 20000}, {20034, 20036},
}
