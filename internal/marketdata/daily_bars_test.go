package marketdata

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/IS908/optix/internal/intelshared"
)

func TestParseDailyBarsSortsAndSkipsBadRows(t *testing.T) {
	raw := []byte(`{
	  "mu": [
	    {"date":"2026-12-18","open":797.88,"high":812.74,"low":764.38,"close":806.37,"volume":69951600},
	    {"date":"2026-12-17","open":816.65,"high":877.0,"low":811.67,"close":859.81,"volume":52451600},
	    {"date":"bad","open":1,"close":1,"volume":1},
	    {"date":"2026-12-16","open":1,"close":0,"volume":1}
	  ],
	  "EMPTY": [{"date":"2026-12-18","close":0}]
	}`)
	got, err := parseDailyBars(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["EMPTY"]; ok {
		t.Fatal("a symbol with no usable rows must be absent")
	}
	mu := got["MU"]
	if len(mu) != 2 || mu[0].Date != "2026-12-17" || mu[1].Date != "2026-12-18" {
		t.Fatalf("MU rows = %+v", mu)
	}
	if mu[1].Close != 806.37 || mu[1].Open != 797.88 || mu[1].Volume != 69951600 {
		t.Fatalf("MU last row = %+v", mu[1])
	}
	if _, err := parseDailyBars([]byte(`not json`)); err == nil {
		t.Fatal("malformed payload must error")
	}
}

func TestParseSymbolMeta(t *testing.T) {
	got, err := parseSymbolMeta([]byte(`{"skhy":{"symbol":"SKHY","name":"SK hynix Inc.","quote_type":"EQUITY","market":"us_market","exchange":"NasdaqGS","country":"South Korea","currency":"USD","financial_currency":"KRW"}}`))
	if err != nil {
		t.Fatal(err)
	}
	m := got["SKHY"]
	if m.Name != "SK hynix Inc." || m.Exchange != "NasdaqGS" || m.Country != "South Korea" || m.FinancialCurrency != "KRW" || m.QuoteType != "EQUITY" {
		t.Fatalf("meta = %+v", m)
	}
}

func TestParseRawEarningsCarriesRevenue(t *testing.T) {
	got, err := parseRawEarnings([]byte(`{"TSLA":[
	  {"symbol":"TSLA","event_time":"2027-01-27T21:00:00+00:00","timing":"postmarket","eps_estimate":0.5,"eps_reported":null,"eps_surprise_pct":null,"revenue_estimate":29089947860.0,"revenue_reported":null},
	  {"symbol":"TSLA","event_time":"2026-10-21T20:00:00+00:00","timing":"postmarket","eps_estimate":0.4,"eps_reported":0.5,"eps_surprise_pct":25,"revenue_estimate":null,"revenue_reported":2.8e10}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	rows := got["TSLA"]
	if len(rows) != 2 || rows[0].RevenueEstimate == nil || *rows[0].RevenueEstimate != 29089947860.0 || rows[0].RevenueReported != nil {
		t.Fatalf("upcoming row = %+v", rows)
	}
	if rows[1].RevenueReported == nil || *rows[1].RevenueReported != 2.8e10 || rows[1].RevenueEstimate != nil {
		t.Fatalf("reported row = %+v", rows[1])
	}
	// A pre-#222 payload without revenue keys still parses, fields nil.
	old, err := parseRawEarnings([]byte(`{"X":[{"symbol":"X","event_time":"2026-10-21T20:00:00+00:00","timing":"unknown","eps_estimate":1,"eps_reported":1,"eps_surprise_pct":0}]}`))
	if err != nil || old["X"][0].RevenueEstimate != nil || old["X"][0].RevenueReported != nil {
		t.Fatalf("legacy payload: %+v %v", old, err)
	}
}

func sectorBars(dates ...string) map[string][]DailyBar {
	out := map[string][]DailyBar{}
	for i, etf := range SectorETFs {
		rows := []DailyBar{}
		for j, d := range dates {
			rows = append(rows, DailyBar{Date: d, Close: 100 + float64(i) + float64(j)})
		}
		out[etf.Symbol] = rows
	}
	return out
}

func TestBuildSectorSnapshotOrderMissingAndBasis(t *testing.T) {
	ny := intelshared.NY()
	afterClose := time.Date(2026, 12, 18, 22, 0, 0, 0, ny)
	bars := sectorBars("2026-12-17", "2026-12-18")
	delete(bars, "XLE")                                        // source returned nothing
	bars["XLRE"] = []DailyBar{{Date: "2026-12-18", Close: 44}} // one row: no previous close
	bars["XLK"] = []DailyBar{{Date: "2026-12-17", Close: 165.48}, {Date: "2026-12-18", Close: 168.27}}
	got := BuildSectorSnapshot(bars, afterClose, SectorsLatest)
	if len(got.Sectors) != 9 || got.Sectors[0].Symbol != "XLK" || got.Sectors[1].Symbol != "XLY" {
		t.Fatalf("sectors = %+v", got.Sectors)
	}
	if strings.Join(got.Missing, ",") != "XLE,XLRE" {
		t.Fatalf("missing = %+v, want XLE,XLRE (never silently dropped)", got.Missing)
	}
	xlk := got.Sectors[0]
	if xlk.Name != "Technology" || xlk.Price != 168.27 || xlk.PrevClose != 165.48 || math.Abs(xlk.ChangePct-1.686) > 0.001 {
		t.Fatalf("XLK = %+v", xlk)
	}
	if xlk.Basis != "frozen" || xlk.SessionDate != "2026-12-18" || xlk.Source != "yfinance" {
		t.Fatalf("XLK basis/session = %+v", xlk)
	}
	if len(got.Warnings) != 0 {
		t.Fatalf("warnings = %+v", got.Warnings)
	}

	// Mid-session the newest row is today's forming bar: delayed, not frozen.
	intraday := BuildSectorSnapshot(sectorBars("2026-12-17", "2026-12-18"), time.Date(2026, 12, 18, 11, 0, 0, 0, ny), SectorsLatest)
	if intraday.Sectors[0].Basis != "delayed" {
		t.Fatalf("intraday basis = %q, want delayed", intraday.Sectors[0].Basis)
	}
	// A series that stops before the last completed session is flagged.
	stale := BuildSectorSnapshot(sectorBars("2026-12-16", "2026-12-17"), afterClose, SectorsLatest)
	if len(stale.Warnings) != len(SectorETFs) || !strings.Contains(stale.Warnings[0], "早于最近收盘交易日 2026-12-18") {
		t.Fatalf("stale warnings = %+v", stale.Warnings)
	}
}

func TestBuildSectorSnapshotAllMissingOnEmptySource(t *testing.T) {
	got := BuildSectorSnapshot(nil, time.Date(2026, 12, 18, 22, 0, 0, 0, intelshared.NY()), SectorsLatest)
	if got.Sectors == nil || len(got.Sectors) != 0 || len(got.Missing) != len(SectorETFs) {
		t.Fatalf("empty source must list all 11 sectors as missing: %+v", got)
	}
}

func TestSectorETFListIsTheElevenSPDRFunds(t *testing.T) {
	want := "XLK,XLY,XLC,XLE,XLF,XLI,XLV,XLP,XLU,XLRE,XLB"
	syms := make([]string, 0, len(SectorETFs))
	for _, e := range SectorETFs {
		syms = append(syms, e.Symbol)
	}
	if strings.Join(syms, ",") != want {
		t.Fatalf("sector ETFs = %v", syms)
	}
}

// #222 P0-2：收盘视图必须含纳指综合与黄金；任何视图都带黄金。
func TestViewCompositionsCarryIXICAndGold(t *testing.T) {
	has := func(view View, id string) bool {
		for _, r := range viewCompositions[view] {
			if r.ID == id {
				return true
			}
		}
		return false
	}
	for _, v := range []View{ViewIntraday, ViewPostclose} {
		if !has(v, "IXIC") {
			t.Errorf("%s view lacks IXIC", v)
		}
	}
	for _, v := range ValidViews {
		if !has(v, "GOLD") {
			t.Errorf("%s view lacks GOLD", v)
		}
	}
	if ya := yahooAssets["IXIC"]; ya.symbol != "^IXIC" {
		t.Fatalf("IXIC maps to %q", ya.symbol)
	}
	if ya := yahooAssets["GOLD"]; ya.symbol != "GC=F" {
		t.Fatalf("GOLD maps to %q", ya.symbol)
	}
}

// postclose mode: mid-session, today's forming bar must be ignored so the
// sector card describes the same completed session as the rest of the brief.
func TestBuildSectorSnapshotCompletedModeIgnoresFormingBar(t *testing.T) {
	ny := intelshared.NY()
	midSession := time.Date(2026, 12, 18, 11, 0, 0, 0, ny)
	bars := sectorBars("2026-12-16", "2026-12-17", "2026-12-18")
	got := BuildSectorSnapshot(bars, midSession, SectorsCompleted)
	if len(got.Sectors) != len(SectorETFs) {
		t.Fatalf("sectors = %+v missing = %+v", got.Sectors, got.Missing)
	}
	for _, q := range got.Sectors {
		if q.SessionDate != "2026-12-17" || q.Basis != "frozen" {
			t.Fatalf("%s: session %s basis %s, want the completed 2026-12-17 session, frozen", q.Symbol, q.SessionDate, q.Basis)
		}
	}
	// XLK: closes are 100/101/102 for the three dates → 12-17 vs 12-16.
	if got.Sectors[0].Price != 101 || got.Sectors[0].PrevClose != 100 {
		t.Fatalf("XLK = %+v", got.Sectors[0])
	}
	if len(got.Warnings) != 0 {
		t.Fatalf("warnings = %+v", got.Warnings)
	}
	// Same input in pulse mode keeps the live bar.
	if live := BuildSectorSnapshot(bars, midSession, SectorsLatest); live.Sectors[0].SessionDate != "2026-12-18" || live.Sectors[0].Basis != "delayed" {
		t.Fatalf("latest mode = %+v", live.Sectors[0])
	}
	// Only the forming bar plus one completed row → no previous close → missing.
	thin := BuildSectorSnapshot(sectorBars("2026-12-17", "2026-12-18"), midSession, SectorsCompleted)
	if len(thin.Sectors) != 0 || len(thin.Missing) != len(SectorETFs) {
		t.Fatalf("thin = %+v", thin)
	}
}
