package postclose

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IS908/optix/internal/marketdata"
)

func TestBuildChartPayloadPlotsChangeVsPrevClose(t *testing.T) {
	p := buildChartPayload("2026-12-18",
		[]marketdata.SectorQuote{{Symbol: "XLK", Name: "Technology", ChangePct: 1.69}},
		[]WatchlistQuote{{Mover: Mover{Symbol: "MU", ChangeVsPrevClosePct: -6.22, CombinedPct: -6.46, AfterHoursPct: -0.26}}},
	)
	if p.SessionDate != "2026-12-18" || len(p.Sectors) != 1 || p.Sectors[0].Name != "Technology" || p.Sectors[0].ChangePct != 1.69 {
		t.Fatalf("sectors payload = %+v", p)
	}
	if len(p.Watchlist) != 1 || p.Watchlist[0].ChangePct != -6.22 {
		t.Fatalf("watchlist chart must plot change vs previous close, got %+v", p.Watchlist)
	}
	empty := buildChartPayload("", nil, nil)
	if empty.Sectors == nil || empty.Watchlist == nil {
		t.Fatal("empty series must marshal as [] for the renderer")
	}
}

// Chart rendering is best-effort: a missing interpreter is a warning in the
// result, never an error or a panic, and Files stays a non-nil empty slice.
func TestRenderChartsDegradesWhenPythonMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "charts")
	got := RenderCharts(context.Background(), filepath.Join(t.TempDir(), "no-such-python"), dir, "2026-12-18", nil, nil)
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
