package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/IS908/optix/internal/intel"
	"github.com/IS908/optix/internal/intelshared"
	"github.com/IS908/optix/internal/marketdata"
	"github.com/IS908/optix/internal/postclose"
)

func TestPostcloseCmd(t *testing.T) {
	cmd := newPostcloseCmd()
	if cmd.Use != "postclose" {
		t.Errorf("Use = %q", cmd.Use)
	}
	if cmd.Flags().Lookup("format") == nil {
		t.Error("missing --format")
	}
	if !strings.Contains(cmd.Long, "earnings") {
		t.Error("Long should describe the bundle")
	}
}

// The JSON contract flattens the service bundle and puts the optional cards
// beside it; optional cards are absent (not null) unless requested.
func TestPostcloseOutputJSONShape(t *testing.T) {
	keys := func(out postcloseOutput) map[string]any {
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var top map[string]any
		if err := json.Unmarshal(raw, &top); err != nil {
			t.Fatal(err)
		}
		return top
	}

	base := keys(postcloseOutput{})
	for _, k := range []string{"calendar", "earnings", "timeline", "read_across", "movers"} {
		if _, ok := base[k]; !ok {
			t.Errorf("default output lacks %q", k)
		}
	}
	for _, k := range []string{"pulse", "sectors", "sectors_missing", "charts", "watchlist_quotes", "watchlist_missing", "warnings"} {
		if _, ok := base[k]; ok {
			t.Errorf("default output must omit %q", k)
		}
	}

	full := keys(postcloseOutput{
		BundleDTO:      postclose.BundleDTO{WatchlistQuotes: []postclose.WatchlistQuote{{Mover: postclose.Mover{Symbol: "MU"}}}, WatchlistNote: "n"},
		Pulse:          &intel.PulseDTO{View: "postclose"},
		Sectors:        []marketdata.SectorQuote{}, // requested, nothing priced
		SectorsMissing: []string{"XLK"},
		Charts:         &postclose.ChartsDTO{Files: []string{}},
	})
	for _, k := range []string{"pulse", "sectors", "sectors_missing", "charts", "watchlist_quotes", "watchlist_note"} {
		if _, ok := full[k]; !ok {
			t.Errorf("aggregated output lacks %q", k)
		}
	}
	// Same shape as pulse's sectors[]: an array, and [] (not absent) when the
	// card was requested but no ETF could be priced.
	if arr, ok := full["sectors"].([]any); !ok || len(arr) != 0 {
		t.Errorf("sectors = %v, want []", full["sectors"])
	}
	if _, ok := full["BundleDTO"]; ok {
		t.Error("bundle must be flattened, not nested under BundleDTO")
	}
}

func TestPostcloseAndPulseFlagsRegistered(t *testing.T) {
	pc := newPostcloseCmd()
	for _, name := range []string{"all-watchlist", "fresh-only", "upcoming-days", "with-pulse", "with-sectors", "render-charts", "format"} {
		if pc.Flags().Lookup(name) == nil {
			t.Errorf("postclose lacks --%s", name)
		}
	}
	if newPulseCmd().Flags().Lookup("with-sectors") == nil {
		t.Error("pulse lacks --with-sectors")
	}
}

func TestPostcloseFlagsNormalize(t *testing.T) {
	// --render-charts plots the sector and watchlist series, so it implies both.
	f := postcloseFlags{format: "json", chartsDir: "/tmp/x", freshOnly: true, upcomingDays: 7}
	if err := f.normalize(); err != nil {
		t.Fatal(err)
	}
	if !f.allWatchlist || !f.withSectors || f.withPulse {
		t.Fatalf("render-charts implications = %+v", f)
	}
	if opts := f.bundleOptions(); !opts.AllWatchlist || !opts.FreshOnly || opts.UpcomingDays != 7 {
		t.Fatalf("bundle options = %+v", opts)
	}

	plain := postcloseFlags{format: "text"}
	if err := plain.normalize(); err != nil {
		t.Fatal(err)
	}
	if plain.allWatchlist || plain.withSectors {
		t.Fatalf("defaults must not opt into extras: %+v", plain)
	}
	if opts := plain.bundleOptions(); opts != (postclose.BundleOptions{}) {
		t.Fatalf("default bundle options = %+v", opts)
	}

	// Out-of-range windows are rejected, not silently clamped.
	for _, days := range []int{-1, postclose.MaxUpcomingDays + 1} {
		bad := postcloseFlags{format: "json", upcomingDays: days}
		if err := bad.normalize(); err == nil || !strings.Contains(err.Error(), "--upcoming-days") {
			t.Errorf("upcomingDays=%d: err = %v", days, err)
		}
	}
	if err := (&postcloseFlags{format: "json", upcomingDays: postclose.MaxUpcomingDays}).normalize(); err != nil {
		t.Errorf("max window must be accepted: %v", err)
	}
	if err := (&postcloseFlags{format: "yaml"}).normalize(); err == nil {
		t.Error("invalid --format must be rejected")
	}
}

// --with-pulse mid-session: pulse is the market now while everything else is
// the previous close, and the postclose view still marks indices "frozen" —
// only this warning tells the reader.
func TestPulseLiveWarningOnlyDuringRegularSession(t *testing.T) {
	ny := intelshared.NY()
	cases := []struct {
		at   time.Time
		want bool
	}{
		{time.Date(2026, 12, 18, 8, 0, 0, 0, ny), false},  // premarket: cash indices still at the prior close
		{time.Date(2026, 12, 18, 9, 30, 0, 0, ny), true},  // open
		{time.Date(2026, 12, 18, 15, 59, 0, 0, ny), true}, // last minute
		{time.Date(2026, 12, 18, 16, 0, 0, 0, ny), false}, // closed
		{time.Date(2026, 12, 24, 12, 59, 0, 0, ny), true}, // half day, before 13:00
		{time.Date(2026, 12, 24, 13, 0, 0, 0, ny), false}, // half day close
		{time.Date(2026, 12, 19, 11, 0, 0, 0, ny), false}, // Saturday
		{time.Date(2026, 12, 25, 11, 0, 0, 0, ny), false}, // holiday
	}
	for _, c := range cases {
		if got := pulseLiveWarning(c.at) != ""; got != c.want {
			t.Errorf("pulseLiveWarning(%s) present = %v, want %v", c.at.Format(time.RFC3339), got, c.want)
		}
	}
}
