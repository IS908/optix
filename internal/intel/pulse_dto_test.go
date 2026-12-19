package intel

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/IS908/optix/internal/marketdata"
)

func TestToPulseDTOCarriesCalendar(t *testing.T) {
	snap := &marketdata.PulseSnapshot{SnapshotAt: time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC), View: marketdata.ViewPostclose}
	dto := ToPulseDTO(snap, true, dET(2026, 12, 19, 9, 0)) // Saturday
	if dto.Calendar.TodayET != "2026-12-19" || dto.Calendar.IsTradingDay || dto.Calendar.LastTradingDay != "2026-12-18" || dto.Calendar.NextTradingDay != "2026-12-21" {
		t.Fatalf("calendar = %+v", dto.Calendar)
	}
	var top map[string]any
	raw, _ := json.Marshal(dto)
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	cal, ok := top["calendar"].(map[string]any)
	if !ok {
		t.Fatalf("calendar missing from JSON: %s", raw)
	}
	for _, key := range []string{"today_et", "is_trading_day", "is_early_close", "early_close_et", "holiday_name", "last_trading_day", "next_trading_day"} {
		if _, present := cal[key]; !present {
			t.Errorf("calendar lacks %q: %v", key, cal)
		}
	}
	if cal["holiday_name"] != nil || cal["early_close_et"] != nil {
		t.Errorf("ordinary Saturday: holiday_name/early_close_et must be null, got %v", cal)
	}
	if _, present := top["sectors"]; present {
		t.Error("sectors must be absent unless requested")
	}
}

// The snapshot is a cached, shared pointer: attaching sectors must never write
// through into its Missing/Warnings backing arrays.
func TestWithSectorsDoesNotMutateSharedSnapshot(t *testing.T) {
	missing := make([]string, 1, 8) // spare capacity = an in-place append would land here
	missing[0] = "VIX"
	warnings := make([]string, 1, 8)
	warnings[0] = "w0"
	snap := &marketdata.PulseSnapshot{View: marketdata.ViewPostclose, Missing: missing, Warnings: warnings}
	base := ToPulseDTO(snap, false, dET(2026, 12, 18, 22, 0))

	with := base.WithSectors(marketdata.SectorSnapshot{
		Sectors:  []marketdata.SectorQuote{{Symbol: "XLK", Price: 168.27}},
		Missing:  []string{"XLE"},
		Warnings: []string{"sectors: partial"},
	})
	if len(with.Sectors) != 1 || len(with.Missing) != 2 || with.Missing[1] != "XLE" || len(with.Warnings) != 2 {
		t.Fatalf("with sectors = %+v", with)
	}
	if len(snap.Missing) != 1 || len(snap.Warnings) != 1 {
		t.Fatalf("snapshot lengths changed: %+v", snap)
	}
	if got := snap.Missing[:2][1]; got != "" {
		t.Fatalf("append wrote into the cached snapshot's backing array: %q", got)
	}
	if got := snap.Warnings[:2][1]; got != "" {
		t.Fatalf("append wrote into the cached snapshot's warnings array: %q", got)
	}
	// All sectors failed: sectors is [] (not null) and every symbol is in missing.
	none := base.WithSectors(marketdata.SectorSnapshot{Missing: []string{"XLK", "XLY"}})
	raw, _ := json.Marshal(none)
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	if arr, ok := top["sectors"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("sectors must serialize as [] when every sector failed, got %v", top["sectors"])
	}
	if len(none.Missing) != 3 {
		t.Fatalf("missing = %+v", none.Missing)
	}
}
