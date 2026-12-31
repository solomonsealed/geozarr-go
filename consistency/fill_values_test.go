package consistency

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"testing"

	geozarr "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// TestWriteFillValues writes and appends to variables with fill values that
// the generated encodings leave out: integers that int64 or float64 cannot
// hold, such as netCDF's defaults for int64 and uint64, and infinities.
func TestWriteFillValues(t *testing.T) {
	o := pythonOracle(t)
	ctx := context.Background()
	array := func(nd *zarr.NDArray, err error) *geozarr.Data {
		if err != nil {
			t.Fatal(err)
		}
		return &geozarr.Data{Values: nd}
	}
	unsigned := func(fill uint64) *geozarr.Data { return array(zarr.FromSlice([]uint64{3}, []uint64{1, fill, 2})) }
	signed := func(fill int64) *geozarr.Data { return array(zarr.FromSlice([]uint64{3}, []int64{1, fill, 2})) }
	float := func(fill float64) *geozarr.Data { return array(zarr.FromSlice([]uint64{3}, []float64{1, fill, 2})) }
	inf := math.Inf(1)
	type variable struct {
		data *geozarr.Data
		enc  map[string]any
	}
	var cases []variable
	for _, fill := range []uint64{1 << 63, math.MaxUint64 - 1, math.MaxUint64} {
		cases = append(cases,
			variable{unsigned(fill), map[string]any{"_FillValue": fill}},
			variable{unsigned(fill), map[string]any{"missing_value": fill}},
			variable{unsigned(fill), map[string]any{"_FillValue": fill, "missing_value": fill}},
			variable{unsigned(fill), map[string]any{"_FillValue": json.Number(fmt.Sprint(fill))}},
			variable{float(4), map[string]any{"_FillValue": fill, "dtype": "uint64", "scale_factor": 0.5}},
			variable{float(4), map[string]any{"missing_value": fill}})
	}
	cases = append(cases,
		variable{signed(math.MinInt64 + 2), map[string]any{"_FillValue": int64(math.MinInt64 + 2)}},
		variable{signed(math.MinInt64 + 2), map[string]any{"missing_value": int64(math.MinInt64 + 2)}},
		variable{float(inf), map[string]any{"_FillValue": inf, "missing_value": inf}},
		variable{float(-inf), map[string]any{"_FillValue": -inf, "missing_value": -inf}},
		// Both refuse these, whose fill values conflict.
		variable{float(inf), map[string]any{"_FillValue": inf, "missing_value": -inf}},
		variable{float(1), map[string]any{"_FillValue": 1.0, "missing_value": inf}})
	for i, c := range cases {
		for _, format := range []int{2, 3} {
			dir := fmt.Sprintf("out/fill/%d/v%d", i, format)
			st := writeStore(o, dir+"/go")
			for step, opts := range []*geozarr.WriteOptions{{ZarrFormat: format}, {ZarrFormat: format, AppendDim: "x"}} {
				v := &geozarr.VariableSpec{Name: "v", Dims: []string{"x"}, Data: c.data}
				if step == 0 {
					v.Encoding = c.enc
				}
				ds := &geozarr.DatasetSpec{Variables: []*geozarr.VariableSpec{v}}
				label := fmt.Sprintf("v%d %v, step %d", format, c.enc, step)
				var py pyStore
				pyErr := o.call("write_dataset", map[string]any{"path": dir + "/py", "fresh": step == 0, "dataset": datasetWire(ds, format), "options": optionsWire(opts)}, &py)
				goErr := geozarr.Write(ctx, st, "", ds, opts)
				if !agree(t, label, goErr, pyErr) || goErr != nil || !compareStores(t, label, st, py) {
					break
				}
				compareReopened(t, o, label, st, dir+"/go", "", step, py)
				count("write steps compared", 1)
			}
		}
	}
}
