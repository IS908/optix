package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/IS908/optix/internal/intel"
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
	for _, k := range []string{"pulse", "sectors", "charts", "watchlist_quotes", "watchlist_missing", "warnings"} {
		if _, ok := base[k]; ok {
			t.Errorf("default output must omit %q", k)
		}
	}

	full := keys(postcloseOutput{
		BundleDTO: postclose.BundleDTO{WatchlistQuotes: []postclose.WatchlistQuote{{Mover: postclose.Mover{Symbol: "MU"}}}, WatchlistNote: "n"},
		Pulse:     &intel.PulseDTO{View: "postclose"},
		Sectors:   &marketdata.SectorSnapshot{Sectors: []marketdata.SectorQuote{}},
		Charts:    &postclose.ChartsDTO{Files: []string{}},
	})
	for _, k := range []string{"pulse", "sectors", "charts", "watchlist_quotes", "watchlist_note"} {
		if _, ok := full[k]; !ok {
			t.Errorf("aggregated output lacks %q", k)
		}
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
