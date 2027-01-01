package consistency

import (
	"context"
	"fmt"
	"strings"
	"testing"

	geozarr "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// TestReferenceDates writes and appends times whose units spell the
// reference date in ways that the generated units leave out. The variable
// appended to has the units as a plain attribute, because the units of an
// encoding are always written in the same form.
func TestReferenceDates(t *testing.T) {
	o := pythonOracle(t)
	ctx := context.Background()
	// Hours after 1992-10-08, in the type of a calendar.
	times := func(calendar string, hours ...int64) *geozarr.Data {
		if calendar == "noleap" {
			d := &geozarr.Data{Shape: []uint64{uint64(len(hours))}}
			for _, h := range hours {
				d.Dates = append(d.Dates, geozarr.Date{Year: 1992, Month: 10, Day: 8, Calendar: calendar, HasYearZero: true}.AddMicroseconds(h*3600e6))
			}
			return d
		}
		v := make([]int64, len(hours))
		for i, h := range hours {
			v[i] = (718502400 + h*3600) * 1e9
		}
		nd, err := zarr.FromValues([]uint64{uint64(len(hours))}, zarr.Datetime64("ns", 1), v)
		if err != nil {
			t.Fatal(err)
		}
		return &geozarr.Data{Values: nd}
	}
	numbers, err := zarr.FromSlice([]uint64{2}, []int64{0, 3600})
	if err != nil {
		t.Fatal(err)
	}
	for i, ref := range []string{
		"1992-10-8 15:15:42 -6:00", "1992-10-08 15:15:42 -6", "1992-10-08T15:15:42-6:00", "1992-10-08 15:15 +5:30", "1992-10-08 15:15-0630", "1992-10-08 15:15:42 +05",
		"1992-10-08 15:15:42Z", "1992-10-08 15:15:42 GMT", "1992-10-08 3:15 PM", "1992-10-08 12:15 am -6", "1992-10-08, 15:15", "1992-10-08 151542",
		"1992-10", "1992/10/8 15:15 -6:00", "19921008", "19921008T151542-6",
		// pandas refuses these, and cftime reads their beginning.
		"1992-10-08_15:15:42", "1992-10-08 15:15:42 -0600 CST", "1992-10-08 15:15:42 utc", "1992-10-08 (J2000)",
	} {
		for j, calendar := range []string{"standard", "noleap"} {
			if calendar == "noleap" && !strings.HasPrefix(ref, "1992-10-") {
				continue // cftime reads no other form of a date
			}
			units := "seconds since " + ref
			format := 2 + (i+j)%2
			dataset := func(data *geozarr.Data, attrs geozarr.Attrs, encoding map[string]any) *geozarr.DatasetSpec {
				return &geozarr.DatasetSpec{Variables: []*geozarr.VariableSpec{{Name: "time", Dims: []string{"time"}, Data: data, Attrs: attrs, Encoding: encoding}}}
			}
			for _, c := range []struct {
				name  string
				steps []*geozarr.DatasetSpec
			}{
				{"new", []*geozarr.DatasetSpec{dataset(times(calendar, 30, 36), nil, map[string]any{"units": units, "calendar": calendar})}},
				{"appended", []*geozarr.DatasetSpec{
					dataset(&geozarr.Data{Values: numbers}, geozarr.NewAttrs("units", units, "calendar", calendar), nil),
					dataset(times(calendar, 30, 36), nil, nil),
				}},
			} {
				dir := fmt.Sprintf("out/reference/%d/%s/%s", i, calendar, c.name)
				st := writeStore(o, dir+"/go")
				for k, ds := range c.steps {
					label := fmt.Sprintf("%q in %s, %s, step %d", units, calendar, c.name, k)
					opts := &geozarr.WriteOptions{ZarrFormat: format}
					if k > 0 {
						opts.AppendDim = "time"
					}
					var py pyStore
					pyErr := o.call("write_dataset", map[string]any{"path": dir + "/py", "fresh": k == 0, "dataset": datasetWire(ds, format), "options": optionsWire(opts)}, &py)
					goErr := geozarr.Write(ctx, st, "", ds, opts)
					if !agree(t, label, goErr, pyErr) || goErr != nil || !compareStores(t, label, st, py) {
						break
					}
					if c.name == "new" || calendar == "standard" {
						// See README: in noleap, cftime ignores part of the units
						// that are stored as they were given.
						compareReopened(t, o, label, st, dir+"/go", "", k, py)
					}
					count("write steps compared", 1)
				}
			}
		}
	}
}
