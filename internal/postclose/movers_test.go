package postclose

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/IS908/optix/internal/marketdata"
	"github.com/IS908/optix/pkg/model"
)

func pcBar(y, m, d, hh, mm int, close float64, vol int64) model.OHLCV {
	loc := nyLoc
	return model.OHLCV{
		Timestamp: time.Date(y, time.Month(m), d, hh, mm, 0, 0, loc).UTC(),
		Close:     close,
		Volume:    vol,
	}
}

func near(got, want float64) bool { return math.Abs(got-want) < 0.001 }

// muDaily / muBars reproduce the real 2026-12-17/18 MU tape that exposed #222:
// earnings landed at 16:00 on the 17th, so the 16:00 5m bar (827.11) sat far
// from the official close (859.81).
func muDaily() map[string][]marketdata.DailyBar {
	return map[string][]marketdata.DailyBar{"MU": {
		{Date: "2026-12-16", Open: 788.44, Close: 801.79, Volume: 43392100},
		{Date: "2026-12-17", Open: 816.65, Close: 859.81, Volume: 52451600},
		{Date: "2026-12-18", Open: 797.88, Close: 806.37, Volume: 69951600},
	}}
}

func muBars() map[string][]model.OHLCV {
	return map[string][]model.OHLCV{"MU": {
		pcBar(2026, 12, 17, 15, 55, 862.47, 3161737),
		pcBar(2026, 12, 17, 16, 0, 827.11, 0),
		pcBar(2026, 12, 17, 16, 20, 819.35, 0),
		pcBar(2026, 12, 18, 15, 55, 806.48, 2390206),
		pcBar(2026, 12, 18, 16, 0, 804.65, 0),
		pcBar(2026, 12, 18, 16, 10, 805.34, 0),
	}}
}

func TestBuildSessionQuotesUsesOfficialDailyCloses(t *testing.T) {
	now := time.Date(2026, 12, 18, 22, 30, 0, 0, nyLoc)
	got, warnings := BuildSessionQuotes(muDaily(), muBars(), map[string]bool{"MU": true}, now)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %+v", warnings)
	}
	if len(got) != 1 {
		t.Fatalf("quotes = %+v", got)
	}
	m := got[0]
	if m.Symbol != "MU" || !m.Watchlist || m.SessionDate != "2026-12-18" || m.Basis != "delayed" || m.Source != "yfinance" {
		t.Fatalf("identity = %+v", m)
	}
	if m.PrevClose != 859.81 || m.RegularClose != 806.37 || m.RegularOpen == nil || *m.RegularOpen != 797.88 || m.Volume != 69951600 {
		t.Fatalf("prices = %+v", m)
	}
	// Official day change is -6.2153%. The pre-#222 code reported -2.72% here
	// because it took the 16:00 after-hours bars (827.11 → 804.65) as closes.
	if !near(m.ChangeVsPrevClosePct, -6.2153) || m.RegularPct != m.ChangeVsPrevClosePct {
		t.Fatalf("change_vs_prev_close_pct = %.4f, regular_pct = %.4f", m.ChangeVsPrevClosePct, m.RegularPct)
	}
	if m.IntradayOpenToClosePct == nil || !near(*m.IntradayOpenToClosePct, 1.0641) {
		t.Fatalf("intraday_open_to_close_pct = %v", m.IntradayOpenToClosePct)
	}
	if m.AfterHoursPrice == nil || *m.AfterHoursPrice != 805.34 {
		t.Fatalf("after_hours_price = %v", m.AfterHoursPrice)
	}
	if want := time.Date(2026, 12, 18, 16, 10, 0, 0, nyLoc).UTC(); m.AfterHoursAsOf == nil || !m.AfterHoursAsOf.Equal(want) {
		t.Fatalf("after_hours_as_of = %v", m.AfterHoursAsOf)
	}
	if !near(m.AfterHoursPct, -0.1277) || !near(m.CombinedPct, -6.3351) {
		t.Fatalf("after/combined = %.4f/%.4f", m.AfterHoursPct, m.CombinedPct)
	}
	if m.VolRatio != nil {
		t.Fatalf("vol_ratio needs 20 prior sessions, got %v from 2", *m.VolRatio)
	}
}

// The bar stamped 16:00 covers 16:00–16:05: it is the FIRST after-hours bar,
// never a regular one. With it as the only after-hours bar it must be the
// after-hours price.
func TestCloseTimeBarIsAfterHoursNotRegular(t *testing.T) {
	now := time.Date(2026, 12, 18, 16, 3, 0, 0, nyLoc)
	bars := map[string][]model.OHLCV{"MU": {
		pcBar(2026, 12, 18, 15, 55, 806.48, 100),
		pcBar(2026, 12, 18, 16, 0, 804.65, 0),
		pcBar(2026, 12, 18, 16, 10, 805.34, 0), // after now → ignored
	}}
	got, _ := BuildSessionQuotes(muDaily(), bars, nil, now)
	if len(got) != 1 || got[0].AfterHoursPrice == nil || *got[0].AfterHoursPrice != 804.65 {
		t.Fatalf("quotes = %+v", got)
	}
	closeBell := time.Date(2026, 12, 18, 16, 0, 0, 0, nyLoc)
	if isRegular(closeBell) || !isAfterHours(closeBell) {
		t.Fatal("16:00 bar must be after-hours")
	}
	if !isRegular(closeBell.Add(-5*time.Minute)) || isAfterHours(closeBell.Add(4*time.Hour)) {
		t.Fatal("15:55 is regular; 20:00 is outside the after-hours window")
	}
}

// Before today's close the daily series carries today's still-forming bar. It
// is not a close: the view must keep reporting the last COMPLETED session.
func TestBuildSessionQuotesIgnoresInProgressSession(t *testing.T) {
	now := time.Date(2026, 12, 18, 11, 0, 0, 0, nyLoc)
	got, warnings := BuildSessionQuotes(muDaily(), muBars(), nil, now)
	if len(got) != 1 || len(warnings) != 0 {
		t.Fatalf("quotes = %+v warnings = %+v", got, warnings)
	}
	m := got[0]
	if m.SessionDate != "2026-12-17" || m.RegularClose != 859.81 || m.PrevClose != 801.79 {
		t.Fatalf("session = %+v", m)
	}
	if m.AfterHoursPrice == nil || *m.AfterHoursPrice != 819.35 {
		t.Fatalf("after_hours_price should come from the 17th, got %v", m.AfterHoursPrice)
	}
}

func TestBuildSessionQuotesFallsBackTo5mWhenDailyMissing(t *testing.T) {
	now := time.Date(2026, 12, 18, 22, 30, 0, 0, nyLoc)
	got, warnings := BuildSessionQuotes(nil, muBars(), nil, now)
	if len(got) != 1 {
		t.Fatalf("quotes = %+v", got)
	}
	m := got[0]
	if m.Basis != "approx" {
		t.Fatalf("5m-derived closes must be basis approx, got %q", m.Basis)
	}
	// Regular closes are the 15:55 bars — the 16:00 bars are after-hours.
	if m.PrevClose != 862.47 || m.RegularClose != 806.48 {
		t.Fatalf("fallback closes = %v/%v", m.PrevClose, m.RegularClose)
	}
	if m.AfterHoursPrice == nil || *m.AfterHoursPrice != 805.34 || m.VolRatio != nil {
		t.Fatalf("fallback after-hours/vol_ratio = %+v", m)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "官方日线缺席") {
		t.Fatalf("warnings = %+v", warnings)
	}
}

func TestBuildSessionQuotesNoAfterHoursBar(t *testing.T) {
	now := time.Date(2026, 12, 18, 22, 30, 0, 0, nyLoc)
	bars := map[string][]model.OHLCV{"MU": {pcBar(2026, 12, 18, 15, 55, 806.48, 100)}}
	got, warnings := BuildSessionQuotes(muDaily(), bars, nil, now)
	if len(got) != 1 {
		t.Fatalf("quotes = %+v", got)
	}
	m := got[0]
	if m.AfterHoursPrice != nil || m.AfterHoursAsOf != nil || m.AfterHoursPct != 0 || m.CombinedPct != m.ChangeVsPrevClosePct {
		t.Fatalf("no after-hours bar: %+v", m)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "盘后 bar 缺席") {
		t.Fatalf("warnings = %+v", warnings)
	}
	var row map[string]any
	if err := json.Unmarshal(mustJSON(t, m), &row); err != nil {
		t.Fatal(err)
	}
	if v, ok := row["after_hours_price"]; !ok || v != nil {
		t.Fatalf("after_hours_price must be an explicit null, row = %+v", row)
	}
	if v, ok := row["vol_ratio"]; !ok || v != nil {
		t.Fatalf("vol_ratio must be an explicit null, row = %+v", row)
	}
	for _, key := range []string{"prev_close", "regular_close", "change_vs_prev_close_pct", "intraday_open_to_close_pct", "regular_pct", "session_date"} {
		if _, ok := row[key]; !ok {
			t.Fatalf("missing key %q in %+v", key, row)
		}
	}
}

// Early-close day: the regular session ends at 13:00 ET, so 13:00–17:00 bars
// are after-hours and a 17:05 bar is outside the window.
func TestBuildSessionQuotesEarlyCloseDay(t *testing.T) {
	now := time.Date(2026, 11, 27, 20, 0, 0, 0, nyLoc)
	daily := map[string][]marketdata.DailyBar{"AAPL": {
		{Date: "2026-11-25", Open: 99, Close: 100, Volume: 10},
		{Date: "2026-11-27", Open: 101, Close: 102, Volume: 5},
	}}
	bars := map[string][]model.OHLCV{"AAPL": {
		pcBar(2026, 11, 27, 12, 55, 101.9, 10),
		pcBar(2026, 11, 27, 13, 0, 102.5, 0),
		pcBar(2026, 11, 27, 14, 0, 103, 0),
		pcBar(2026, 11, 27, 17, 5, 110, 0),
	}}
	got, _ := BuildSessionQuotes(daily, bars, nil, now)
	if len(got) != 1 || got[0].SessionDate != "2026-11-27" || got[0].PrevClose != 100 {
		t.Fatalf("quotes = %+v", got)
	}
	if got[0].AfterHoursPrice == nil || *got[0].AfterHoursPrice != 103 {
		t.Fatalf("after_hours_price = %v, want the 14:00 bar", got[0].AfterHoursPrice)
	}
	// Same day through the 5m fallback: the 13:00 bar must not count as regular.
	fb, _ := BuildSessionQuotes(nil, map[string][]model.OHLCV{"AAPL": append([]model.OHLCV{pcBar(2026, 11, 25, 15, 55, 100, 10)}, bars["AAPL"]...)}, nil, now)
	if len(fb) != 1 || fb[0].RegularClose != 101.9 {
		t.Fatalf("fallback half-day close = %+v", fb)
	}
}

func TestBuildSessionQuotesVolRatio(t *testing.T) {
	now := time.Date(2026, 12, 18, 22, 30, 0, 0, nyLoc)
	series := func(prior int) []marketdata.DailyBar {
		rows := []marketdata.DailyBar{}
		day := time.Date(2026, 12, 18, 0, 0, 0, 0, nyLoc)
		for i := prior; i >= 1; i-- {
			rows = append(rows, marketdata.DailyBar{Date: day.AddDate(0, 0, -i).Format("2006-01-02"), Open: 10, Close: 10, Volume: 1000})
		}
		return append(rows, marketdata.DailyBar{Date: "2026-12-18", Open: 10, Close: 11, Volume: 2500})
	}
	got, _ := BuildSessionQuotes(map[string][]marketdata.DailyBar{"AAA": series(20), "BBB": series(19)}, nil, nil, now)
	by := map[string]Mover{}
	for _, m := range got {
		by[m.Symbol] = m
	}
	if by["AAA"].VolRatio == nil || !near(*by["AAA"].VolRatio, 2.5) {
		t.Fatalf("AAA vol_ratio = %v, want 2.5", by["AAA"].VolRatio)
	}
	if by["BBB"].VolRatio != nil {
		t.Fatalf("BBB has only 19 prior sessions; vol_ratio must be null, got %v", *by["BBB"].VolRatio)
	}
}

func TestBuildSessionQuotesWarnsOnStaleDailySeries(t *testing.T) {
	now := time.Date(2026, 12, 18, 22, 30, 0, 0, nyLoc)
	daily := map[string][]marketdata.DailyBar{"HALT": {
		{Date: "2026-12-15", Open: 10, Close: 10, Volume: 1},
		{Date: "2026-12-16", Open: 10, Close: 11, Volume: 1},
	}}
	got, warnings := BuildSessionQuotes(daily, nil, nil, now)
	if len(got) != 1 || got[0].SessionDate != "2026-12-16" {
		t.Fatalf("quotes = %+v", got)
	}
	found := false
	for _, w := range warnings {
		if strings.Contains(w, "早于最近收盘交易日 2026-12-18") {
			found = true
		}
	}
	if !found {
		t.Fatalf("stale-series warning missing: %+v", warnings)
	}
}

func TestBuildSessionQuotesDoesNotReorderCallerBars(t *testing.T) {
	bars := muBars()
	in := bars["MU"]
	in[0], in[5] = in[5], in[0] // deliberately unsorted
	first := in[0].Timestamp
	BuildSessionQuotes(muDaily(), bars, nil, time.Date(2026, 12, 18, 22, 30, 0, 0, nyLoc))
	if !in[0].Timestamp.Equal(first) {
		t.Fatal("BuildSessionQuotes sorted the caller's slice in place")
	}
}

func TestRankPostcloseMoversSplitsGainersAndLosers(t *testing.T) {
	in := []Mover{
		{Symbol: "AAPL", CombinedPct: 3.2},
		{Symbol: "NVDA", CombinedPct: -4.1},
		{Symbol: "MSFT", CombinedPct: 1.0},
	}
	g, l := rankPostcloseMovers(in)
	if len(g) == 0 || g[0].Symbol != "AAPL" {
		t.Fatalf("gainers = %+v", g)
	}
	if len(l) == 0 || l[0].Symbol != "NVDA" {
		t.Fatalf("losers = %+v", l)
	}
}

func TestUniverseNormalizesInteriorWhitespace(t *testing.T) {
	symbols, inWL := Universe([]string{" brk b ", "BRK\tB"})
	if len(symbols) == 0 || symbols[0] != "BRKB" {
		t.Fatalf("symbols = %#v, want BRKB first", symbols)
	}
	if !inWL["BRKB"] {
		t.Fatalf("watchlist map = %#v, want BRKB marked", inWL)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A session whose open the source did not report: regular_open and
// intraday_open_to_close_pct are both null — never a 0 placeholder that reads
// as "opened at zero".
func TestBuildSessionQuotesMissingOpenIsNull(t *testing.T) {
	now := time.Date(2026, 12, 18, 22, 30, 0, 0, nyLoc)
	daily := map[string][]marketdata.DailyBar{"X": {
		{Date: "2026-12-17", Open: 10, Close: 10, Volume: 1},
		{Date: "2026-12-18", Close: 11, Volume: 1},
	}}
	got, _ := BuildSessionQuotes(daily, nil, nil, now)
	if len(got) != 1 || got[0].RegularOpen != nil || got[0].IntradayOpenToClosePct != nil {
		t.Fatalf("quotes = %+v", got)
	}
	var row map[string]any
	if err := json.Unmarshal(mustJSON(t, got[0]), &row); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"regular_open", "intraday_open_to_close_pct"} {
		if v, ok := row[key]; !ok || v != nil {
			t.Fatalf("%s must be an explicit null, row = %+v", key, row)
		}
	}
}
