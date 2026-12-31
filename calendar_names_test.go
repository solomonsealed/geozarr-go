package geozarr_test

import (
	"fmt"
	"slices"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// CF has two names for some calendars, and readers take them in any case.
// Times read back as they were written whichever name the store, the
// encoding or the dates have. The numbers are those xarray 2026.9.0 stores
// (cftime 1.6.6.1), and the calendar attribute is spelled as there.
func TestCalendarNames(t *testing.T) {
	ctx := t.Context()
	// open reads the time variable of a store.
	open := func(s zarr.Store) (*geo.Variable, []geo.Date) {
		t.Helper()
		ds, err := geo.Open(ctx, geo.StoreSource(s), "")
		if err != nil {
			t.Fatal(err)
		}
		v := ds.Variable("time")
		d, err := v.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return v, d.Dates
	}
	// numbers reads what is stored.
	numbers := func(s zarr.Store) string {
		t.Helper()
		a, err := zarr.OpenArray(ctx, s, "time", nil)
		if err != nil {
			t.Fatal(err)
		}
		nd, err := a.ReadAll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v, _ := nd.Values()
		return fmt.Sprint(v)
	}
	write := func(s zarr.WritableStore, dates []geo.Date, encoding map[string]any, opts *geo.WriteOptions) {
		t.Helper()
		err := geo.Write(ctx, s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "time", Dims: []string{"time"}, Data: &geo.Data{Dates: dates}, Encoding: encoding}}}, opts)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		names []string
		units string
		dates string // noon of days 55000 and 55001 since the reference date
	}{
		{[]string{"noleap", "365_day", "NOLEAP"}, "days since 1850-01-01", "[2000-09-08 12:00:00 2000-09-09 12:00:00]"},
		{[]string{"all_leap", "366_day"}, "days since 1850-01-01", "[2000-04-10 12:00:00 2000-04-11 12:00:00]"},
		{[]string{"360_day", "360_DAY"}, "days since 1850-01-01", "[2002-10-11 12:00:00 2002-10-12 12:00:00]"},
		{[]string{"standard", "gregorian", "Gregorian"}, "days since 0850-01-01", "[1000-08-01 12:00:00 1000-08-02 12:00:00]"},
	} {
		for _, name := range tc.names {
			t.Run(name, func(t *testing.T) {
				// As a climate model writes it.
				model := zarr.NewMemoryStore()
				a, err := zarr.CreateArray(ctx, model, "time", zarr.ArraySpec{Shape: []uint64{2}, DataType: "float64", DimensionNames: []string{"time"},
					Attributes: map[string]any{"units": tc.units, "calendar": name}}, nil)
				if err != nil {
					t.Fatal(err)
				}
				nd, err := zarr.FromSlice([]uint64{2}, []float64{55000.5, 55001.5})
				if err != nil {
					t.Fatal(err)
				}
				if err := a.Write(ctx, []uint64{0}, nd); err != nil {
					t.Fatal(err)
				}
				v, dates := open(model)
				if fmt.Sprint(dates) != tc.dates {
					t.Fatalf("read %v, want %s", dates, tc.dates)
				}

				// Copied with the encoding Open reports, and the next day appended.
				copied := zarr.NewMemoryStore()
				write(copied, dates, v.Encoding, nil)
				write(copied, []geo.Date{dates[1].AddMicroseconds(86400e6)}, nil, &geo.WriteOptions{AppendDim: "time"})
				if got := numbers(copied); got != "[55000.5 55001.5 55002.5]" {
					t.Errorf("copied and appended to: stored %s", got)
				}
				if v, _ := open(copied); v.Encoding["calendar"] != name {
					t.Errorf("copied: calendar %v, want %s", v.Encoding["calendar"], name)
				}

				// Dates that have the name themselves.
				named := slices.Clone(dates)
				for i := range named {
					named[i].Calendar = name
				}
				if next := named[0].AddMicroseconds(86400e6); next != dates[1] {
					t.Errorf("%v in %s and a day: %v in %s, want %v in %s", named[0], name, next, next.Calendar, dates[1], dates[1].Calendar)
				}
				s := zarr.NewMemoryStore()
				write(s, named, nil, nil)
				if got := numbers(s); got != "[0 1]" {
					t.Errorf("dates in %s: stored %s", name, got)
				}
				if v, got := open(s); v.Encoding["calendar"] != tc.names[0] || !slices.Equal(got, dates) {
					t.Errorf("dates in %s: read %v in %v, want %v in %s", name, got, v.Encoding["calendar"], dates, tc.names[0])
				}
			})
		}
	}

	// A date without a calendar is in that of the encoding, and noleap has a
	// year 0 whatever HasYearZero says.
	s := zarr.NewMemoryStore()
	write(s, []geo.Date{{Year: 2001, Month: 3, Day: 1}, {Year: 0, Month: 1, Day: 1}}, map[string]any{"calendar": "365_day", "units": "days since 2001-02-28"}, nil)
	if got := numbers(s); got != "[1 -730423]" {
		t.Errorf("no calendar: stored %s", got)
	}
	// Without either, or in a calendar that CF does not have, it is nowhere.
	for _, name := range []string{"", "lunar"} {
		d := geo.Date{Year: 2001, Month: 1, Day: 31, Calendar: name}
		if got := d.AddMicroseconds(86400e6); got != (geo.Date{}) {
			t.Errorf("calendar %q: a day after %v is %v", name, d, got)
		}
	}
	// Such dates are refused, and those that their calendar does not have.
	first := geo.Date{Year: 2001, Month: 2, Day: 28, Calendar: "365_day"}
	for _, d := range []geo.Date{{}, {Year: 2001, Month: 1, Day: 31, Calendar: "lunar"}, {Year: 2001, Month: 2, Day: 29, Calendar: "365_day"}, {Year: 2001, Month: 13, Day: 1, Calendar: "365_day"}} {
		for _, encoding := range []map[string]any{nil, {"calendar": "365_day"}} {
			err := geo.Write(ctx, zarr.NewMemoryStore(), "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{{Name: "time", Dims: []string{"time"}, Data: &geo.Data{Dates: []geo.Date{first, d}}, Encoding: encoding}}}, nil)
			if err == nil {
				t.Errorf("%v in calendar %q, encoding %v: written", d, d.Calendar, encoding)
			}
		}
	}
}
