package geozarr_test

import (
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
)

func TestValidateNodeNonFiniteAttributes(t *testing.T) {
	doc := []byte(`{"zarr_format":3,"node_type":"group","attributes":{
		"zarr_conventions":[{"uuid":"f17cb550-5864-4468-aeb7-f3180cfb622f","schema_url":"https://raw.githubusercontent.com/zarr-conventions/proj/refs/tags/v0.1/schema.json"}],
		"proj:code":"EPSG:4326","nodata":NaN,"bounds":[-Infinity,Infinity]
	}}`)
	if err := geo.ProjConvention.ValidateNode(doc, "r3"); err != nil {
		t.Fatal(err)
	}
}
