package postclose

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/IS908/optix/internal/marketdata"
	"github.com/IS908/optix/internal/portfolio"
	"github.com/IS908/optix/pkg/model"
)

type fakeSource struct {
	earnings map[string][]marketdata.EarningsEvent
	bars     map[string][]model.OHLCV
	daily    map[string][]marketdata.DailyBar
	meta     map[string]marketdata.SymbolMeta
	err      error
	dailyErr error
	metaErr  error
}

func (f fakeSource) Earnings(context.Context, []string, int) (map[string][]marketdata.EarningsEvent, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.earnings, nil
}

func (f fakeSource) PostcloseBars(context.Context, []string, int) (map[string][]model.OHLCV, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.bars, nil
}

func (f fakeSource) DailyBars(context.Context, []string) (map[string][]marketdata.DailyBar, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.dailyErr != nil {
		return nil, f.dailyErr
	}
	return f.daily, nil
}

func (f fakeSource) SymbolMeta(context.Context, []string) (map[string]marketdata.SymbolMeta, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.metaErr != nil {
		return nil, f.metaErr
	}
	return f.meta, nil
}

type countingSource struct {
	fakeSource
	barCalls int
}

func (f *countingSource) Earnings(ctx context.Context, symbols []string, limit int) (map[string][]marketdata.EarningsEvent, error) {
	return f.fakeSource.Earnings(ctx, symbols, limit)
}

func (f *countingSource) PostcloseBars(ctx context.Context, symbols []string, days int) (map[string][]model.OHLCV, error) {
	f.barCalls++
	return f.fakeSource.PostcloseBars(ctx, symbols, days)
}

func testSectorMap() *portfolio.SectorMap {
	return &portfolio.SectorMap{
		SectorLabels: map[string]string{"mega-cap-tech": "Mega-cap Tech"},
		TickerSectors: map[string]string{
			"AAPL": "mega-cap-tech",
			"MSFT": "mega-cap-tech",
		},
	}
}

func TestServiceDegradesSourceFailureWithNonNilSlices(t *testing.T) {
	svc := NewService(fakeSource{err: errors.New("source down")}, testSectorMap(), "<test>")
	svc.Now = func() time.Time { return time.Date(2026, 6, 13, 0, 0, 0, 0, time.UTC) }

	earnings, err := svc.Earnings(context.Background(), []string{"AAPL"})
	if err != nil {
		t.Fatal(err)
	}
	if earnings.Reports == nil || len(earnings.Warnings) == 0 {
		t.Fatalf("earnings degradation = %+v", earnings)
	}

	movers, err := svc.Movers(context.Background(), []string{"AAPL"})
	if err != nil {
		t.Fatal(err)
	}
	if movers.Gainers == nil || movers.Losers == nil || len(movers.Warnings) == 0 {
		t.Fatalf("movers degradation = %+v", movers)
	}
}

func TestServiceMoversKeepsEmptyRanksAsNonNilSlices(t *testing.T) {
	svc := NewService(fakeSource{bars: map[string][]model.OHLCV{}}, testSectorMap(), "<test>")
	svc.Now = func() time.Time { return time.Date(2026, 6, 13, 0, 0, 0, 0, time.UTC) }

	movers, err := svc.Movers(context.Background(), []string{"AAPL"})
	if err != nil {
		t.Fatal(err)
	}
	if movers.Gainers == nil || movers.Losers == nil {
		t.Fatalf("empty movers should serialize as arrays, got %+v", movers)
	}
}

func TestServiceBundleBuildsAllCards(t *testing.T) {
	now := time.Date(2026, 6, 13, 0, 0, 0, 0, time.UTC)
	src := fakeSource{
		earnings: map[string][]marketdata.EarningsEvent{
			"AAPL": {
				{Symbol: "AAPL", EventTime: now.Add(-time.Hour), Timing: "postmarket", EPSEstimate: fptr(1), EPSReported: fptr(1.1)},
			},
		},
		bars: map[string][]model.OHLCV{
			"AAPL": {
				pcBar(2026, 6, 11, 15, 55, 100, 1000),
				pcBar(2026, 6, 12, 15, 55, 105, 2000),
				pcBar(2026, 6, 12, 18, 0, 110, 500),
			},
			"MSFT": {
				pcBar(2026, 6, 11, 15, 55, 200, 1000),
				pcBar(2026, 6, 12, 15, 55, 201, 2000),
				pcBar(2026, 6, 12, 18, 0, 202, 500),
			},
		},
	}
	svc := NewService(src, testSectorMap(), "<test>")
	svc.Now = func() time.Time { return now }
	got, err := svc.Bundle(context.Background(), []string{"AAPL", "MSFT"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Earnings.Reports) != 1 {
		t.Fatalf("earnings = %+v", got.Earnings)
	}
	if len(got.Movers.Gainers) == 0 {
		t.Fatalf("movers = %+v", got.Movers)
	}
	if got.ReadAcross.Edges == nil || got.Timeline.Events == nil {
		t.Fatalf("nil slices in bundle = %+v", got)
	}
}

func TestServiceTimelineReusesMoverFetchForReadAcross(t *testing.T) {
	now := time.Date(2026, 6, 13, 0, 0, 0, 0, time.UTC)
	src := &countingSource{fakeSource: fakeSource{
		earnings: map[string][]marketdata.EarningsEvent{
			"AAPL": {
				{Symbol: "AAPL", EventTime: now.Add(-time.Hour), Timing: "postmarket", EPSEstimate: fptr(1), EPSReported: fptr(1.1)},
			},
		},
		bars: map[string][]model.OHLCV{
			"AAPL": {
				pcBar(2026, 6, 11, 15, 55, 100, 1000),
				pcBar(2026, 6, 12, 15, 55, 105, 2000),
				pcBar(2026, 6, 12, 18, 0, 110, 500),
			},
			"MSFT": {
				pcBar(2026, 6, 11, 15, 55, 200, 1000),
				pcBar(2026, 6, 12, 15, 55, 201, 2000),
				pcBar(2026, 6, 12, 18, 0, 202, 500),
			},
		},
	}}
	svc := NewService(src, testSectorMap(), "<test>")
	svc.Now = func() time.Time { return now }

	got, err := svc.Timeline(context.Background(), []string{"AAPL", "MSFT"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Events) == 0 {
		t.Fatalf("timeline = %+v", got)
	}
	if src.barCalls != 1 {
		t.Fatalf("PostcloseBars calls = %d, want 1", src.barCalls)
	}
}

func TestServiceBundleReusesMoverFetchForReadAcross(t *testing.T) {
	now := time.Date(2026, 6, 13, 0, 0, 0, 0, time.UTC)
	src := &countingSource{fakeSource: fakeSource{
		earnings: map[string][]marketdata.EarningsEvent{
			"AAPL": {
				{Symbol: "AAPL", EventTime: now.Add(-time.Hour), Timing: "postmarket", EPSEstimate: fptr(1), EPSReported: fptr(1.1)},
			},
		},
		bars: map[string][]model.OHLCV{
			"AAPL": {
				pcBar(2026, 6, 11, 15, 55, 100, 1000),
				pcBar(2026, 6, 12, 15, 55, 105, 2000),
				pcBar(2026, 6, 12, 18, 0, 110, 500),
			},
			"MSFT": {
				pcBar(2026, 6, 11, 15, 55, 200, 1000),
				pcBar(2026, 6, 12, 15, 55, 201, 2000),
				pcBar(2026, 6, 12, 18, 0, 202, 500),
			},
		},
	}}
	svc := NewService(src, testSectorMap(), "<test>")
	svc.Now = func() time.Time { return now }

	got, err := svc.Bundle(context.Background(), []string{"AAPL", "MSFT"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Timeline.Events) == 0 {
		t.Fatalf("bundle timeline = %+v", got.Timeline)
	}
	if src.barCalls != 1 {
		t.Fatalf("PostcloseBars calls = %d, want 1", src.barCalls)
	}
}

func bundleFixture() fakeSource {
	return fakeSource{
		daily: map[string][]marketdata.DailyBar{
			"MU":   muDaily()["MU"],
			"SKHY": {{Date: "2026-12-17", Open: 131.5, Close: 136.82, Volume: 100}, {Date: "2026-12-18", Open: 129.28, Close: 132.26, Volume: 120}},
			"AAPL": {{Date: "2026-12-17", Open: 10, Close: 10, Volume: 1}, {Date: "2026-12-18", Open: 10, Close: 10.5, Volume: 1}},
		},
		bars: muBars(),
		meta: map[string]marketdata.SymbolMeta{
			"MU":   {Symbol: "MU", Name: "Micron Technology, Inc.", QuoteType: "EQUITY", Market: "us_market", Exchange: "NasdaqGS", Country: "United States", FinancialCurrency: "USD"},
			"SKHY": {Symbol: "SKHY", Name: "SK hynix Inc.", QuoteType: "EQUITY", Market: "us_market", Exchange: "NasdaqGS", Country: "South Korea", FinancialCurrency: "KRW"},
		},
	}
}

func fridayNight() time.Time { return time.Date(2026, 12, 18, 22, 30, 0, 0, nyLoc) }

func TestBundleAllWatchlistEmitsEveryWatchlistSymbol(t *testing.T) {
	svc := NewService(bundleFixture(), testSectorMap(), "<test>")
	svc.Now = fridayNight
	got, err := svc.BundleWith(context.Background(), []string{"mu", "SKHY", "NODATA", "MU"}, BundleOptions{AllWatchlist: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.WatchlistQuotes) != 2 || got.WatchlistQuotes[0].Symbol != "MU" || got.WatchlistQuotes[1].Symbol != "SKHY" {
		t.Fatalf("watchlist_quotes = %+v", got.WatchlistQuotes)
	}
	if len(got.WatchlistMissing) != 1 || got.WatchlistMissing[0] != "NODATA" {
		t.Fatalf("watchlist_missing = %+v", got.WatchlistMissing)
	}
	mu, sk := got.WatchlistQuotes[0], got.WatchlistQuotes[1]
	if mu.PrevClose != 859.81 || mu.RegularClose != 806.37 || mu.AfterHoursPrice == nil || !mu.Watchlist {
		t.Fatalf("MU row = %+v", mu)
	}
	if mu.Exchange != "NasdaqGS" || mu.Market != "us_market" || mu.IsADR == nil || *mu.IsADR {
		t.Fatalf("MU meta = %+v", mu)
	}
	if sk.Country != "South Korea" || sk.IsADR == nil || !*sk.IsADR {
		t.Fatalf("SKHY must be flagged as an ADR-style listing: %+v", sk)
	}
	if got.WatchlistNote == "" || got.Calendar.TodayET != "2026-12-18" || got.Calendar.LastTradingDay != "2026-12-18" {
		t.Fatalf("note/calendar = %q %+v", got.WatchlistNote, got.Calendar)
	}
	// Non-watchlist universe symbols never leak into watchlist_quotes.
	for _, q := range got.WatchlistQuotes {
		if q.Symbol == "AAPL" {
			t.Fatal("AAPL is curated-only, not on the watchlist")
		}
	}
	// Flattened JSON contract: Mover fields sit beside the metadata fields.
	var rows []map[string]any
	if err := json.Unmarshal(mustJSON(t, got.WatchlistQuotes), &rows); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"symbol", "prev_close", "regular_close", "after_hours_price", "change_vs_prev_close_pct", "intraday_open_to_close_pct", "vol_ratio", "market", "exchange", "is_adr"} {
		if _, ok := rows[1][key]; !ok {
			t.Fatalf("watchlist_quotes row lacks %q: %+v", key, rows[1])
		}
	}
}

func TestBundleDefaultOmitsWatchlistQuotes(t *testing.T) {
	svc := NewService(bundleFixture(), testSectorMap(), "<test>")
	svc.Now = fridayNight
	got, _ := svc.Bundle(context.Background(), []string{"MU"})
	var top map[string]any
	if err := json.Unmarshal(mustJSON(t, got), &top); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"watchlist_quotes", "watchlist_missing", "watchlist_note"} {
		if _, ok := top[key]; ok {
			t.Fatalf("%q must be absent without --all-watchlist", key)
		}
	}
	if _, ok := top["calendar"]; !ok {
		t.Fatal("calendar must always be present")
	}
}

func TestBundleAllWatchlistSurvivesMetaFailure(t *testing.T) {
	src := bundleFixture()
	src.meta, src.metaErr = nil, errors.New("meta down")
	svc := NewService(src, testSectorMap(), "<test>")
	svc.Now = fridayNight
	got, _ := svc.BundleWith(context.Background(), []string{"MU"}, BundleOptions{AllWatchlist: true})
	if len(got.WatchlistQuotes) != 1 || got.WatchlistQuotes[0].RegularClose != 806.37 {
		t.Fatalf("prices must survive a metadata failure: %+v", got.WatchlistQuotes)
	}
	if got.WatchlistQuotes[0].IsADR != nil || got.WatchlistQuotes[0].Exchange != "" {
		t.Fatalf("metadata must be absent, not guessed: %+v", got.WatchlistQuotes[0])
	}
	if len(got.Warnings) == 0 || !strings.Contains(got.Warnings[0], "meta down") {
		t.Fatalf("warnings = %+v", got.Warnings)
	}
}

func TestMoversDegradeToApproxWhenDailyFetchFails(t *testing.T) {
	src := bundleFixture()
	src.dailyErr = errors.New("daily down")
	svc := NewService(src, testSectorMap(), "<test>")
	svc.Now = fridayNight
	got, _ := svc.Movers(context.Background(), []string{"MU"})
	all := append(append([]Mover{}, got.Gainers...), got.Losers...)
	if len(all) != 1 || all[0].Basis != "approx" || all[0].RegularClose != 806.48 {
		t.Fatalf("movers = %+v", all)
	}
	joined := strings.Join(got.Warnings, "\n")
	if !strings.Contains(joined, "daily down") || !strings.Contains(joined, "官方日线缺席") {
		t.Fatalf("warnings = %+v", got.Warnings)
	}
}

func earningsFixture(now time.Time) map[string][]marketdata.EarningsEvent {
	return map[string][]marketdata.EarningsEvent{
		"MU": {
			{Symbol: "MU", EventTime: now.Add(-26 * time.Hour), Timing: "postmarket", EPSEstimate: fptr(38.44), EPSReported: fptr(39.93), RevenueReported: fptr(5.4e10)},
			{Symbol: "MU", EventTime: now.Add(-20 * 24 * time.Hour), Timing: "postmarket", EPSEstimate: fptr(1), EPSReported: fptr(1.2)},
		},
		"NVDA": {
			// Tue 2026-12-22 16:05 ET → 2 trading days away.
			{Symbol: "NVDA", EventTime: time.Date(2026, 12, 22, 16, 5, 0, 0, nyLoc), Timing: "postmarket", EPSEstimate: fptr(2.87), RevenueEstimate: fptr(1.3e11)},
			// Mon 2026-12-28 = 5th trading day (12/24 half day counts, 12/25 holiday does not).
			{Symbol: "NVDA", EventTime: time.Date(2026, 12, 28, 7, 0, 0, 0, nyLoc), Timing: "premarket"},
			// Tue 2026-12-29 = 6th trading day → outside the default window.
			{Symbol: "NVDA", EventTime: time.Date(2026, 12, 29, 7, 0, 0, 0, nyLoc), Timing: "premarket"},
		},
	}
}

func TestEarningsUpcomingWindowIsTradingDayAware(t *testing.T) {
	now := fridayNight()
	svc := NewService(fakeSource{earnings: earningsFixture(now)}, testSectorMap(), "<test>")
	svc.Now = func() time.Time { return now }
	got, _ := svc.Earnings(context.Background(), []string{"MU"})
	if len(got.Upcoming) != 2 {
		t.Fatalf("upcoming_earnings = %+v", got.Upcoming)
	}
	first, second := got.Upcoming[0], got.Upcoming[1]
	if first.Symbol != "NVDA" || first.EventDateET != "2026-12-22" || first.TradingDaysAway != 2 || first.Timing != "postmarket" || first.Watchlist {
		t.Fatalf("first = %+v", first)
	}
	if first.EPSEstimate == nil || first.RevenueEstimate == nil || *first.RevenueEstimate != 1.3e11 {
		t.Fatalf("first estimates = %+v", first)
	}
	if second.EventDateET != "2026-12-28" || second.TradingDaysAway != 5 {
		t.Fatalf("second = %+v", second)
	}
	if !strings.Contains(got.UpcomingWindow, "2026-12-28") {
		t.Fatalf("upcoming_window = %q", got.UpcomingWindow)
	}
	// Default (no fresh-only) keeps the stale report and carries revenue through.
	if len(got.Reports) < 2 || got.StaleDropped != 0 {
		t.Fatalf("reports = %+v", got.Reports)
	}
}

func TestBundleFreshOnlyDropsStaleReports(t *testing.T) {
	now := fridayNight()
	svc := NewService(fakeSource{earnings: earningsFixture(now), bars: muBars(), daily: muDaily()}, testSectorMap(), "<test>")
	svc.Now = func() time.Time { return now }
	got, _ := svc.BundleWith(context.Background(), []string{"MU"}, BundleOptions{FreshOnly: true, UpcomingDays: 6})
	for _, r := range got.Earnings.Reports {
		if r.Stale {
			t.Fatalf("stale report survived --fresh-only: %+v", r)
		}
	}
	if got.Earnings.StaleDropped != 1 {
		t.Fatalf("stale_dropped = %d, want 1", got.Earnings.StaleDropped)
	}
	var fresh *EarningsReport
	for i := range got.Earnings.Reports {
		if got.Earnings.Reports[i].Symbol == "MU" && got.Earnings.Reports[i].EPSReported != nil {
			fresh = &got.Earnings.Reports[i]
		}
	}
	if fresh == nil || fresh.RevenueReported == nil || *fresh.RevenueReported != 5.4e10 {
		t.Fatalf("fresh MU report / revenue_reported = %+v", fresh)
	}
	if len(got.Earnings.Upcoming) != 3 {
		t.Fatalf("UpcomingDays=6 should include 2026-12-29: %+v", got.Earnings.Upcoming)
	}
	// The timeline is built from the same filtered reports.
	for _, e := range got.Timeline.Events {
		if e.Kind == "earnings" && e.TS.Before(now.Add(-14*24*time.Hour)) {
			t.Fatalf("stale earnings event leaked into the timeline: %+v", e)
		}
	}
}

func TestUpcomingEarningsNeverNilAndSkipsReportedRows(t *testing.T) {
	now := fridayNight()
	svc := NewService(fakeSource{err: errors.New("down")}, testSectorMap(), "<test>")
	svc.Now = func() time.Time { return now }
	got, _ := svc.Earnings(context.Background(), nil)
	if got.Upcoming == nil {
		t.Fatal("upcoming_earnings must serialize as [] on source failure")
	}
	raw := map[string][]marketdata.EarningsEvent{"X": {
		{Symbol: "X", EventTime: now.Add(time.Hour), EPSReported: fptr(1)}, // already reported
		{Symbol: "X", EventTime: now.Add(-time.Hour)},                      // in the past
		{Symbol: "X", EventTime: now.Add(30 * time.Minute)},                // later today → 0 days away
	}}
	up := BuildUpcomingEarnings(raw, map[string]bool{"X": true}, now, 5)
	if len(up) != 1 || up[0].TradingDaysAway != 0 || !up[0].Watchlist {
		t.Fatalf("upcoming = %+v", up)
	}
}

func TestLikelyADR(t *testing.T) {
	cases := []struct {
		name string
		meta marketdata.SymbolMeta
		want *bool
	}{
		{"US issuer", marketdata.SymbolMeta{QuoteType: "EQUITY", Market: "us_market", Country: "United States", FinancialCurrency: "USD"}, bptr(false)},
		{"foreign issuer, foreign reporting currency", marketdata.SymbolMeta{QuoteType: "EQUITY", Market: "us_market", Country: "South Korea", FinancialCurrency: "KRW"}, bptr(true)},
		{"foreign direct listing reporting in USD", marketdata.SymbolMeta{QuoteType: "EQUITY", Market: "us_market", Country: "Canada", FinancialCurrency: "USD"}, bptr(false)},
		{"ETF", marketdata.SymbolMeta{QuoteType: "ETF", Market: "us_market"}, bptr(false)},
		{"equity with no country", marketdata.SymbolMeta{QuoteType: "EQUITY", Market: "us_market", FinancialCurrency: "USD"}, nil},
		{"no metadata at all", marketdata.SymbolMeta{}, nil},
	}
	for _, c := range cases {
		got := likelyADR(c.meta)
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func bptr(v bool) *bool { return &v }

// --all-watchlist with nothing priceable still emits "watchlist_quotes": [] —
// "asked but got nothing" must not look like "not asked".
func TestBundleAllWatchlistEmitsEmptyArrayWhenNothingPriced(t *testing.T) {
	svc := NewService(fakeSource{}, testSectorMap(), "<test>")
	svc.Now = fridayNight
	got, _ := svc.BundleWith(context.Background(), []string{"NODATA"}, BundleOptions{AllWatchlist: true})
	var top map[string]any
	if err := json.Unmarshal(mustJSON(t, got), &top); err != nil {
		t.Fatal(err)
	}
	arr, ok := top["watchlist_quotes"].([]any)
	if !ok || len(arr) != 0 {
		t.Fatalf("watchlist_quotes = %v, want []", top["watchlist_quotes"])
	}
	if miss, _ := top["watchlist_missing"].([]any); len(miss) != 1 || miss[0] != "NODATA" {
		t.Fatalf("watchlist_missing = %v", top["watchlist_missing"])
	}
}
