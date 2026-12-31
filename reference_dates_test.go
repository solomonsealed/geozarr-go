package geozarr_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// unitsStore holds a time coordinate with the given units and the value 0.
func unitsStore(t *testing.T, units, calendar string) *zarr.MemoryStore {
	t.Helper()
	s := zarr.NewMemoryStore()
	if _, err := zarr.CreateGroup(t.Context(), s, "", zarr.GroupSpec{}, nil); err != nil {
		t.Fatal(err)
	}
	a, err := zarr.CreateArray(t.Context(), s, "time", zarr.ArraySpec{Shape: []uint64{1}, DataType: "int64", DimensionNames: []string{"time"},
		Attributes: map[string]any{"units": units, "calendar": calendar}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	zero, err := zarr.FromSlice([]uint64{1}, []int64{0})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Write(t.Context(), []uint64{0}, zero); err != nil {
		t.Fatal(err)
	}
	return s
}

// timeSpec has a time coordinate with the given times, as Dates of the
// noleap calendar or as datetimes.
func timeSpec(t *testing.T, calendar string, encoding map[string]any, times ...time.Time) *geo.DatasetSpec {
	t.Helper()
	data := &geo.Data{}
	if calendar == "noleap" {
		for _, x := range times {
			data.Dates = append(data.Dates, geo.Date{Year: x.Year(), Month: int(x.Month()), Day: x.Day(), Hour: x.Hour(), Minute: x.Minute(), Second: x.Second(), Microsecond: x.Nanosecond() / 1000, Calendar: calendar, HasYearZero: true})
		}
	} else {
		var err error
		if data.Values, err = zarr.FromValues([]uint64{uint64(len(times))}, zarr.Datetime64("ns", 1), times); err != nil {
			t.Fatal(err)
		}
	}
	return &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "time", Dims: []string{"time"}, Data: data, Encoding: encoding}}}
}

// readTimes reads a store's time coordinate.
func readTimes(t *testing.T, s zarr.Store) ([]string, error) {
	t.Helper()
	ds, err := geo.Open(t.Context(), geo.StoreSource(s), "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := ds.Variable("time").Read(t.Context())
	if err != nil {
		return nil, err
	}
	var out []string
	for _, x := range d.Dates {
		out = append(out, strings.TrimSuffix(x.String(), "00000"))
	}
	if d.Values != nil {
		at, err := d.Values.Times()
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range at {
			out = append(out, x.UTC().Format("2006-01-02 15:04:05.999"))
		}
	}
	return out, nil
}

// numbers reads the numbers that a store's time coordinate holds.
func numbers(t *testing.T, s zarr.Store) string {
	t.Helper()
	a, err := zarr.OpenArray(t.Context(), s, "time", nil)
	if err != nil {
		t.Fatal(err)
	}
	nd, err := a.ReadAll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	v, _ := nd.Values()
	return fmt.Sprint(v)
}

// Time units count from the offset that their reference date gives, in
// every calendar, when times are read, written, and appended to a variable
// that has the units already.
func TestReferenceDates(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct{ date, want string }{
		// In the standard calendars xarray 2026.9.0 reads the same (pandas
		// 3.1.0). In noleap, cftime 1.6.6.1 ignores an offset of one digit.
		{"1992-10-8 15:15:42.5 -6:00", "1992-10-08 21:15:42.5"}, // the example of the CF conventions
		{"1992-10-08 15:15:42.5 -06:00", "1992-10-08 21:15:42.5"},
		{"1992-10-08 15:15:42 -0600", "1992-10-08 21:15:42"},
		{"1992-10-08 15:15:42 -06", "1992-10-08 21:15:42"},
		{"1992-10-08 15:15:42 -6", "1992-10-08 21:15:42"},
		{"1992-10-08T15:15:42-6:00", "1992-10-08 21:15:42"},
		{"1992-10-08 15:15:42 +5:30", "1992-10-08 09:45:42"},
		{"1992-10-08 15:15:42+05:30", "1992-10-08 09:45:42"},
		{"1992-10-08 15:15 -0:30", "1992-10-08 15:45:00"},
		{"1992-10-08 15 +5", "1992-10-08 10:00:00"},
		{"1992-10-08 15:15:42.5Z", "1992-10-08 15:15:42.5"},
		{"1992-10-08 15:15:42 UTC", "1992-10-08 15:15:42"},
		{"1992-10-08 15:15:42 GMT", "1992-10-08 15:15:42"},
		{"1992-10-08 3:15 PM", "1992-10-08 15:15:00"},
		{"1992-10-08 12:15 AM -6:00", "1992-10-08 06:15:00"},
		{"1992-10-08, 15:15:42", "1992-10-08 15:15:42"},
		{"1992-10-08 1515", "1992-10-08 15:15:00"},
		{"1992-10-08", "1992-10-08 00:00:00"},
		{"1992-10", "1992-10-01 00:00:00"},
		{"1992/10/8 15:15 -6:00", "1992-10-08 21:15:00"},
		{"19921008", "1992-10-08 00:00:00"},
		{"19921008T151542-0600", "1992-10-08 21:15:42"},

		// The CF conventions allow these too. xarray reads an offset of 53
		// hours, none, the times of day 5:30 and 0:00:00.5, and midnight.
		{"1992-10-08 15:15:42 +530", "1992-10-08 09:45:42"},
		{"1992-10-08 15:15:42 6", "1992-10-08 09:15:42"},
		{"1992-10-08 15:15:42 5:30", "1992-10-08 09:45:42"},
		{"1992-10-08 15:15:42.5 0:00", "1992-10-08 15:15:42.5"},
		{"1992-10-08 9", "1992-10-08 09:00:00"},

		// An offset without a time, which cftime takes for the time.
		{"1992-10-08+05:30", "1992-10-07 18:30:00"},

		// cftime reads the beginning of these. No number is left out.
		{"1992-10-08_15:15:42", "1992-10-08 15:15:42"},
		{"1992-10-08 15:15:42 -0600 CST", "1992-10-08 21:15:42"},
		{"1992-10-08 15:15:42 utc", "1992-10-08 15:15:42"},
		{"1992-10-08 3:15 PM utc", "1992-10-08 15:15:00"}, // cftime ignores PM too
		{"1992-10-08 15:15:42 UTC+00:00", "1992-10-08 15:15:42"},
		{"1992-10-08 12:00 (J2000)", "1992-10-08 12:00:00"},
	} {
		first, err := time.Parse("2006-01-02 15:04:05", tc.want)
		if err != nil {
			t.Fatal(err)
		}
		next := first.Add(time.Hour)
		units, want := "seconds since "+tc.date, []string{tc.want, next.Format("2006-01-02 15:04:05.999")}
		for _, calendar := range []string{"standard", "proleptic_gregorian", "noleap"} {
			check := func(what string, s zarr.Store, want ...string) {
				t.Helper()
				if got, err := readTimes(t, s); err != nil || !slices.Equal(got, want) {
					t.Errorf("%q in %s, %s: read %q (%v), want %q", units, calendar, what, got, err, want)
				}
			}
			s := unitsStore(t, units, calendar)
			check("the value 0", s, want[0])
			if err := geo.Write(ctx, s, "", timeSpec(t, calendar, nil, next), &geo.WriteOptions{AppendDim: "time"}); err != nil {
				t.Errorf("%q in %s: append: %v", units, calendar, err)
				continue
			}
			check("appended", s, want...)
			if got := numbers(t, s); got != "[0 3600]" {
				t.Errorf("%q in %s: an hour later is appended as %s", units, calendar, got)
			}

			s = zarr.NewMemoryStore()
			if err := geo.Write(ctx, s, "", timeSpec(t, calendar, map[string]any{"units": units, "calendar": calendar}, first, next), nil); err != nil {
				t.Errorf("%q in %s: %v", units, calendar, err)
				continue
			}
			check("written", s, want...)
			if got := numbers(t, s); got != "[0 3600]" {
				t.Errorf("%q in %s: written as %s", units, calendar, got)
			}
		}
	}
}

// A reference date with a number that has no clear meaning is refused, and
// the error names it. xarray reads the date without the number, except where
// a comment says otherwise.
func TestUnclearReferenceDates(t *testing.T) {
	ctx := t.Context()
	noon := time.Date(2000, 1, 2, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ date, unclear string }{
		{"2000-01-02 06:30:15 UTC+6", "UTC+6"}, // 6 hours west of UTC, in a standard calendar
		{"2000-01-02 06:30:15 UTC+06:00", "UTC+06:00"},
		{"2000-01-02 06:30:15 (-6:00)", "(-6:00)"},
		{"2000-01-02 06:30:15 +5.5", "+5.5"},
		{"2000-01-02 06h30", "06h30"}, // 6:30, in a standard calendar
		{"2000-01-02 630", "630"},
		{"01-02-2000", "00"},         // 2 January 2000 in a standard calendar, 20 February of the year 1 in noleap
		{"01/02/2000", "01/02/2000"}, // 2 January 2000 in a standard calendar, an error in noleap
		{"1/2/03", "1/2/03"},         // an error
	} {
		units := "seconds since " + tc.date
		for _, calendar := range []string{"standard", "noleap"} {
			refused := func(what string, err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), tc.unclear) {
					t.Errorf("%q in %s, %s: got error %v, want one with %q", units, calendar, what, err, tc.unclear)
				}
			}
			s := unitsStore(t, units, calendar)
			_, err := readTimes(t, s)
			refused("read", err)
			before := snapshot(t, s)
			refused("append", geo.Write(ctx, s, "", timeSpec(t, calendar, nil, noon), &geo.WriteOptions{AppendDim: "time"}))
			if after := snapshot(t, s); !maps.Equal(before, after) {
				t.Errorf("%q in %s: the store changed: %v", units, calendar, changedKeys(before, after))
			}
			refused("write", geo.Write(ctx, zarr.NewMemoryStore(), "", timeSpec(t, calendar, map[string]any{"units": units, "calendar": calendar}, noon), nil))
		}
	}
}
