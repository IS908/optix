package postclose

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IS908/optix/internal/marketdata"
)

func TestBuildChartPayloadPlotsChangeVsPrevClose(t *testing.T) {
	p := buildChartPayload(
		[]marketdata.SectorQuote{{Symbol: "XLK", Name: "Technology", ChangePct: 1.69, SessionDate: "2026-12-18"}},
		[]WatchlistQuote{{Mover: Mover{Symbol: "MU", SessionDate: "2026-12-18", ChangeVsPrevClosePct: -6.22, CombinedPct: -6.46, AfterHoursPct: -0.26}}},
	)
	if len(p.Sectors) != 1 || p.Sectors[0].Name != "Technology" || p.Sectors[0].ChangePct != 1.69 {
		t.Fatalf("sectors payload = %+v", p)
	}
	if len(p.Watchlist) != 1 || p.Watchlist[0].ChangePct != -6.22 {
		t.Fatalf("watchlist chart must plot change vs previous close, got %+v", p.Watchlist)
	}
	if p.SectorsSession != "2026-12-18" || p.WatchlistSession != "2026-12-18" {
		t.Fatalf("session labels = %q / %q", p.SectorsSession, p.WatchlistSession)
	}
	empty := buildChartPayload(nil, nil)
	if empty.Sectors == nil || empty.Watchlist == nil {
		t.Fatal("empty series must marshal as [] for the renderer")
	}
}

// Each chart is captioned from ITS OWN rows. The series are fetched separately,
// so one must never borrow the other's date, and rows from different sessions
// must not be captioned with a single date.
func TestChartSessionLabelsComeFromEachSeries(t *testing.T) {
	p := buildChartPayload(
		[]marketdata.SectorQuote{{Symbol: "XLK", SessionDate: "2026-12-17"}, {Symbol: "XLE", SessionDate: "2026-12-17"}},
		[]WatchlistQuote{
			{Mover: Mover{Symbol: "MU", SessionDate: "2026-12-18"}},
			{Mover: Mover{Symbol: "HALT", SessionDate: "2026-12-16"}},
		},
	)
	if p.SectorsSession != "2026-12-17" {
		t.Fatalf("sectors session = %q", p.SectorsSession)
	}
	if p.WatchlistSession != "mixed sessions, latest 2026-12-18" {
		t.Fatalf("watchlist session = %q", p.WatchlistSession)
	}
	if got := sessionLabel(nil); got != "session date unknown" {
		t.Fatalf("empty label = %q", got)
	}
}

// Chart rendering is best-effort: a missing interpreter is a warning in the
// result, never an error or a panic, and Files stays a non-nil empty slice.
func TestRenderChartsDegradesWhenPythonMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "charts")
	got := RenderCharts(context.Background(), filepath.Join(t.TempDir(), "no-such-python"), dir, nil, nil)
	if got.Files == nil || len(got.Files) != 0 {
		t.Fatalf("files = %+v", got.Files)
	}
	if len(got.Warnings) != 1 || !strings.HasPrefix(got.Warnings[0], "charts: ") {
		t.Fatalf("warnings = %+v", got.Warnings)
	}
	if got.OutputDir != dir {
		t.Fatalf("output_dir = %q, want absolute %q", got.OutputDir, dir)
	}
}
