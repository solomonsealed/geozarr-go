package geozarr_test

import (
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// times renders datetimes, dates or durations, whatever their unit.
func times(t *testing.T, d *geo.Data) []string {
	t.Helper()
	out := []string{}
	for _, x := range d.Dates {
		out = append(out, x.String())
	}
	if d.Values == nil {
		return out
	}
	v, err := d.Values.Values()
	if err != nil {
		t.Fatal(err)
	}
	per := map[string]time.Duration{"s": time.Second, "ms": time.Millisecond, "us": time.Microsecond, "ns": 1}[d.Values.DataType.Unit]
	for _, x := range v.([]int64) {
		switch {
		case x == math.MinInt64:
			out = append(out, "NaT")
		case d.Values.DataType.Kind == zarr.KindTimedelta:
			out = append(out, (time.Duration(x) * per).String())
		default:
			out = append(out, time.Unix(0, 0).UTC().Add(time.Duration(x)*per).Format("2006-01-02 15:04:05"))
		}
	}
	return out
}

// Times written to an existing variable, by an append, a region or in mode
// "a", read back as they were written, or are refused with the store as it
// was: the variable keeps its units, calendar and data type. For the times
// that are accepted xarray 2026.9.0 stores the same numbers, except where a
// comment says so. For the refused ones it stores numbers that read back as
// other times.
func TestTimesIntoExistingVariable(t *testing.T) {
	ctx := t.Context()
	array := func(dt zarr.DataType, v any) *zarr.NDArray {
		a, err := zarr.FromValues([]uint64{uint64(reflect.ValueOf(v).Len())}, dt, v)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	const hour, day, nat = 3600, 86400, math.MinInt64
	const jan1 = 1704067200 // 2024-01-01
	datetimes := func(v ...int64) *geo.Data { return &geo.Data{Values: array(zarr.Datetime64("s", 1), v)} }
	durations := func(v ...int64) *geo.Data { return &geo.Data{Values: array(zarr.Timedelta64("s", 1), v)} }
	noleap := func(year, month, day, hour int) *geo.Data {
		return &geo.Data{Dates: []geo.Date{{Year: year, Month: month, Day: day, Hour: hour, Calendar: "noleap", HasYearZero: true}}}
	}
	attrs := func(kv ...any) map[string]any { return geo.NewAttrs(kv...).Map() }
	days := attrs("units", "days since 2024-01-01")
	noleapDays := attrs("units", "days since 2024-01-01", "calendar", "noleap")
	hours := attrs("units", "hours", "dtype", "timedelta64[s]")
	appended := geo.WriteOptions{AppendDim: "time"}
	region := geo.WriteOptions{Region: map[string][2]int{"time": {1, 2}}}
	overwritten := geo.WriteOptions{Mode: "a"}
	for _, tc := range []struct {
		name   string
		dtype  string
		attrs  map[string]any
		write  *geo.Data
		opts   geo.WriteOptions
		stored any    // the numbers in the end, the first two being 0 and 1
		err    string // in the error, if the times are refused
	}{
		{"days", "int64", days, datetimes(jan1+2*day, jan1+31*day), appended, []int64{0, 1, 2, 31}, ""},
		{"hours", "int64", days, datetimes(jan1 + 30*hour), appended, nil, `stored as int64 in "days since 2024-01-01", and these times need "hours since 2024-01-01"`},
		{"hours in a region", "int64", days, datetimes(jan1 + 30*hour), region, nil, `these times need "hours since 2024-01-01"`},
		{"hours over days", "int64", days, datetimes(jan1+6*hour, jan1+12*hour), overwritten, nil, `these times need "hours since 2024-01-01"`},
		{"hours in floats", "float64", days, datetimes(jan1 + 30*hour), appended, []float64{0, 1, 1.25}, ""},
		{"days in hours", "int64", attrs("units", "hours since 2024-01-01T00:00:00"), datetimes(jan1 + 2*day), appended, []int64{0, 1, 48}, ""},
		{"seconds in minutes", "int32", attrs("units", "Minutes since 2024-01-01"), datetimes(jan1 + 90), appended, nil, `stored as int32 in "Minutes since 2024-01-01", and these times need "seconds since 2024-01-01"`},
		{"NaT", "int64", days, datetimes(nat, jan1+2*day), appended, []int64{0, 1, nat, 2}, ""},
		{"NaT in days from noon", "int64", attrs("units", "days since 2024-01-01 12:00:00"), datetimes(nat), appended, []int64{0, 1, nat}, ""},
		{"nothing", "int64", days, datetimes(), appended, []int64{0, 1}, ""},
		{"noleap days", "int64", noleapDays, noleap(2024, 3, 1, 0), appended, []int64{0, 1, 59}, ""},
		{"noleap hours", "int64", noleapDays, noleap(2024, 1, 2, 6), appended, nil, `these times need "hours since 2024-01-01 00:00:00.000000"`},
		{"durations of hours", "int64", hours, durations(3*hour, 90*hour), appended, []int64{0, 1, 3, 90}, ""},
		{"durations of minutes", "int64", hours, durations(90 * 60), appended, nil, `stored as int64 in "hours", and these times need "minutes"`},

		// The data type cannot hold the number. xarray stores what is left of it.
		{"after int32", "int32", attrs("units", "seconds since 1970-01-01"), datetimes(2208988800), appended, nil, "stored as int32, which cannot hold these times"},
		{"before uint16", "uint16", days, datetimes(jan1 - day), appended, nil, "stored as uint16, which cannot hold these times"},
		{"after int16, with a fill value", "int16", attrs("units", "hours since 1970-01-01", "_FillValue", -1, "calendar", "noleap"), datetimes(nat, jan1), appended, nil, "stored as int16, which cannot hold these times"},
		{"NaT in int32", "int32", days, datetimes(nat), appended, nil, "stored as int32, which cannot hold these times"},
		{"NaT in int32, with a fill value", "int32", attrs("units", "days since 2024-01-01", "_FillValue", -1), datetimes(nat, jan1+2*day), appended, []int32{0, 1, -1, 2}, ""},

		// Without a calendar, readers take the standard one, which is Julian
		// before 1582-10-15. xarray counts in the calendar of the values. It
		// stores 17522952 for the first, which reads back as 2000-01-03, and
		// 8766 for the second, which reads back as 2024-01-01.
		{"no calendar", "int64", attrs("units", "hours since 0001-01-01"), datetimes(947030400), appended, []int64{0, 1, 17523000}, ""},
		{"no calendar, noleap date", "int64", attrs("units", "days since 2000-01-01"), noleap(2024, 1, 7, 0), appended, []int64{0, 1, 8772}, ""},
		{"no calendar, 1500", "int64", attrs("units", "days since 1970-01-01"), datetimes(-14831769600), appended, nil, "prior to the reform date"},
		{"no calendar, NaT", "int64", days, datetimes(nat), appended, []int64{0, 1, nat}, ""},
		{"no units", "int64", nil, datetimes(jan1), appended, nil, "has no time units"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, no := zarr.NewMemoryStore(), false
			if _, err := zarr.CreateGroup(ctx, s, "", zarr.GroupSpec{}, nil); err != nil {
				t.Fatal(err)
			}
			a, err := zarr.CreateArray(ctx, s, "valid", zarr.ArraySpec{Shape: []uint64{2}, DataType: tc.dtype, DimensionNames: []string{"time"}, Attributes: tc.attrs}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Write(ctx, []uint64{0}, array(a.DataType(), []int64{0, 1})); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, s)
			tc.opts.Consolidated = &no
			err = geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "valid", Dims: []string{"time"}, Data: tc.write}}}, &tc.opts)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(err.Error(), `"valid"`) {
					t.Errorf("got error %v, want one with %q", err, tc.err)
				}
				if after := snapshot(t, s); !maps.Equal(before, after) {
					t.Errorf("store changed: %v", changedKeys(before, after))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if a, err = zarr.OpenArray(ctx, s, "valid", nil); err != nil {
				t.Fatal(err)
			}
			raw, err := a.ReadAll(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := raw.Values(); !reflect.DeepEqual(got, tc.stored) {
				t.Errorf("stored %v, want %v", got, tc.stored)
			}
			ds, err := geo.Open(ctx, geo.StoreSource(s), "")
			if err != nil {
				t.Fatal(err)
			}
			d, err := ds.Variable("valid").Read(ctx, zarr.Slice(2, zarr.End))
			if err != nil {
				t.Fatal(err)
			}
			if got, want := times(t, d), times(t, tc.write); !slices.Equal(got, want) {
				t.Errorf("wrote %v, read %v", want, got)
			}
		})
	}
}

// A series that starts with one hourly step has whole days as its units,
// as xarray infers them. The next hour is refused, unless the first step
// was written with units that fit.
func TestAppendHourlySteps(t *testing.T) {
	ctx := t.Context()
	for _, format := range []int{2, 3} {
		for _, encoding := range []map[string]any{nil, {"units": "hours since 1970-01-01"}, {"dtype": "float64"}} {
			s := zarr.NewMemoryStore()
			var want []string
			var err error
			for hour := range 3 {
				step := time.Date(2024, 1, 1, hour, 0, 0, 0, time.UTC)
				a, ferr := zarr.FromValues([]uint64{1}, zarr.Datetime64("ns", 1), []time.Time{step})
				if ferr != nil {
					t.Fatal(ferr)
				}
				opts := &geo.WriteOptions{ZarrFormat: format}
				if hour > 0 {
					opts.AppendDim = "time"
				}
				if err = geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "time", Dims: []string{"time"}, Data: &geo.Data{Values: a}, Encoding: encoding}}}, opts); err != nil {
					break
				}
				want = append(want, step.Format(time.DateTime))
			}
			if refused := err != nil; refused != (encoding == nil) || refused && !strings.Contains(err.Error(), `"hours since 2024-01-01"`) {
				t.Errorf("v%d, encoding %v: %v", format, encoding, err)
			}
			ds, err := geo.Open(ctx, geo.StoreSource(s), "")
			if err != nil {
				t.Fatal(err)
			}
			d, err := ds.Variable("time").Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got := times(t, d); !slices.Equal(got, want) {
				t.Errorf("v%d, encoding %v: wrote %v, read %v", format, encoding, want, got)
			}
		}
	}
}

// Mode "a-" does not write an existing variable without the appended
// dimension, so times its units cannot hold do not matter.
func TestAppendLeavesOtherTimesAlone(t *testing.T) {
	ctx := t.Context()
	s := zarr.NewMemoryStore()
	run := func(hour int64) *geo.VariableSpec {
		a, err := zarr.FromValues([]uint64{}, zarr.Datetime64("s", 1), []int64{1704067200 + 3600*hour})
		if err != nil {
			t.Fatal(err)
		}
		return &geo.VariableSpec{Name: "run", Dims: []string{}, Data: &geo.Data{Values: a}}
	}
	if err := geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "x", "x", 1, 2), run(0)}}, nil); err != nil {
		t.Fatal(err)
	}
	next := &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "x", "x", 3), run(6)}}
	if err := geo.Write(ctx, s, "", next, &geo.WriteOptions{AppendDim: "x"}); err == nil || !strings.Contains(err.Error(), `(encoding variable "run")`) {
		t.Errorf("mode a: got error %v", err)
	}
	if err := geo.Write(ctx, s, "", next, &geo.WriteOptions{Mode: "a-", AppendDim: "x"}); err != nil {
		t.Errorf("mode a-: %v", err)
	}
	if got := values(t, s, "", "x"); fmt.Sprint(got) != "[1 2 3]" {
		t.Errorf("x reads %v", got)
	}
}
