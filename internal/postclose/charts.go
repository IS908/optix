package postclose

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/IS908/optix/internal/marketdata"
)

//go:embed render_charts.py
var renderChartsSource []byte

// ChartsDTO reports what --render-charts produced. Files are absolute paths.
// Rendering is best-effort: a failure is a warning here, never a command error,
// so the JSON bundle a caller asked for still arrives.
type ChartsDTO struct {
	OutputDir string   `json:"output_dir"`
	Files     []string `json:"files"`
	Warnings  []string `json:"warnings,omitempty"`
}

type chartRow struct {
	Symbol    string  `json:"symbol"`
	Name      string  `json:"name,omitempty"`
	ChangePct float64 `json:"change_pct"`
}

type chartPayload struct {
	// Each chart names the session ITS data describes; the two series are
	// fetched separately and are never assumed to share a date.
	SectorsSession   string     `json:"sectors_session"`
	WatchlistSession string     `json:"watchlist_session"`
	Sectors          []chartRow `json:"sectors"`
	Watchlist        []chartRow `json:"watchlist"`
}

// buildChartPayload picks the single series each chart plots: change versus the
// previous regular close, for the sector ETFs and for the watchlist.
func buildChartPayload(sectors []marketdata.SectorQuote, watchlist []WatchlistQuote) chartPayload {
	p := chartPayload{Sectors: []chartRow{}, Watchlist: []chartRow{}}
	var sectorDates, watchlistDates []string
	for _, s := range sectors {
		p.Sectors = append(p.Sectors, chartRow{Symbol: s.Symbol, Name: s.Name, ChangePct: s.ChangePct})
		sectorDates = append(sectorDates, s.SessionDate)
	}
	for _, q := range watchlist {
		p.Watchlist = append(p.Watchlist, chartRow{Symbol: q.Symbol, ChangePct: q.ChangeVsPrevClosePct})
		watchlistDates = append(watchlistDates, q.SessionDate)
	}
	p.SectorsSession, p.WatchlistSession = sessionLabel(sectorDates), sessionLabel(watchlistDates)
	return p
}

// sessionLabel describes the session(s) behind a plotted series: the date when
// every row agrees, otherwise an explicit "mixed" label — a chart must not put
// one date on bars that come from different sessions.
func sessionLabel(dates []string) string {
	latest, mixed := "", false
	for _, d := range dates {
		if d == "" {
			continue
		}
		if latest != "" && d != latest {
			mixed = true
		}
		if d > latest {
			latest = d
		}
	}
	if latest == "" {
		return "session date unknown"
	}
	if mixed {
		return "mixed sessions, latest " + latest
	}
	return latest
}

// RenderCharts draws sectors_overview.png and watchlist_movers.png into outDir
// with the local Python (matplotlib). It draws only the data it is handed — no
// fetching — and never returns an error: problems land in ChartsDTO.Warnings.
func RenderCharts(ctx context.Context, pythonBin, outDir string, sectors []marketdata.SectorQuote, watchlist []WatchlistQuote) ChartsDTO {
	out := ChartsDTO{OutputDir: outDir, Files: []string{}}
	abs, err := filepath.Abs(outDir)
	if err != nil {
		out.Warnings = append(out.Warnings, "charts: "+err.Error())
		return out
	}
	out.OutputDir = abs
	if pythonBin == "" {
		pythonBin = "python3"
	}
	payload, err := json.Marshal(buildChartPayload(sectors, watchlist))
	if err != nil {
		out.Warnings = append(out.Warnings, "charts: "+err.Error())
		return out
	}
	script, err := os.CreateTemp("", "optix-render-charts-*.py")
	if err != nil {
		out.Warnings = append(out.Warnings, "charts: stage renderer: "+err.Error())
		return out
	}
	defer os.Remove(script.Name())
	_, werr := script.Write(renderChartsSource)
	if cerr := script.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		out.Warnings = append(out.Warnings, "charts: stage renderer: "+werr.Error())
		return out
	}

	cmd := exec.CommandContext(ctx, pythonBin, script.Name(), abs)
	cmd.Stdin = bytes.NewReader(payload)
	cmd.WaitDelay = 5 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 3 {
			msg = "matplotlib 未安装于 " + pythonBin + "（pip install matplotlib 后重试）"
		} else if msg == "" {
			msg = err.Error()
		}
		out.Warnings = append(out.Warnings, "charts: "+lastLine(msg))
		return out
	}
	var res struct {
		Files    []string `json:"files"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(stdout, &res); err != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("charts: parse renderer output: %v", err))
		return out
	}
	if res.Files != nil {
		out.Files = res.Files
	}
	for _, w := range res.Warnings {
		out.Warnings = append(out.Warnings, "charts: "+w)
	}
	return out
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
