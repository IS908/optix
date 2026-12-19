package marketdata

import (
	"context"
	"fmt"
	"time"

	"github.com/IS908/optix/internal/intelshared"
)

// SectorETF is one of the 11 Select Sector SPDR funds used as the GICS sector
// proxy set.
type SectorETF struct {
	Symbol string
	Name   string
}

// SectorETFs：11 只 SPDR 行业 ETF（#222 P0-2）。顺序即输出顺序。
var SectorETFs = []SectorETF{
	{"XLK", "Technology"},
	{"XLY", "Consumer Discretionary"},
	{"XLC", "Communication Services"},
	{"XLE", "Energy"},
	{"XLF", "Financials"},
	{"XLI", "Industrials"},
	{"XLV", "Health Care"},
	{"XLP", "Consumer Staples"},
	{"XLU", "Utilities"},
	{"XLRE", "Real Estate"},
	{"XLB", "Materials"},
}

// SectorQuote is one sector ETF's latest session versus its previous official
// close. Price is the regular-session close once Basis is frozen, and the
// (delayed) last price while that session is still open.
type SectorQuote struct {
	Symbol      string  `json:"symbol"`
	Name        string  `json:"name"`
	Price       float64 `json:"price"`
	PrevClose   float64 `json:"prev_close"`
	Change      float64 `json:"change"`
	ChangePct   float64 `json:"change_pct"`
	SessionDate string  `json:"session_date"`
	Basis       string  `json:"basis"`
	Source      string  `json:"source"`
}

// SectorSnapshot is the sector card. Sectors is never nil; a sector that could
// not be priced is listed in Missing (never silently dropped).
type SectorSnapshot struct {
	AsOf     time.Time     `json:"as_of"`
	Sectors  []SectorQuote `json:"sectors"`
	Missing  []string      `json:"missing,omitempty"`
	Warnings []string      `json:"warnings,omitempty"`
}

// SectorMode picks which session the sector card describes.
type SectorMode int

const (
	// SectorsLatest: the newest daily row, which during regular hours is today's
	// still-forming bar (basis delayed). What `pulse` wants: the market now.
	SectorsLatest SectorMode = iota
	// SectorsCompleted: the last COMPLETED regular session only; today's forming
	// bar is ignored. What `postclose` wants, so the sector card, the watchlist
	// quotes and the charts all describe the same session.
	SectorsCompleted
)

// FetchSectorSnapshot fetches the 11 sector ETFs' official daily bars and
// builds the sector card. A source failure degrades to all-missing + warning;
// it never returns an error (same absent-not-error contract as pulse).
func FetchSectorSnapshot(ctx context.Context, pythonBin string, now time.Time, mode SectorMode) SectorSnapshot {
	symbols := make([]string, 0, len(SectorETFs))
	for _, e := range SectorETFs {
		symbols = append(symbols, e.Symbol)
	}
	bars, err := RawDailyBars(ctx, pythonBin, symbols, "1mo")
	if err != nil {
		out := BuildSectorSnapshot(nil, now, mode)
		out.Warnings = append(out.Warnings, "sectors: "+err.Error())
		return out
	}
	return BuildSectorSnapshot(bars, now, mode)
}

// BuildSectorSnapshot is the pure half of FetchSectorSnapshot.
func BuildSectorSnapshot(bars map[string][]DailyBar, now time.Time, mode SectorMode) SectorSnapshot {
	out := SectorSnapshot{AsOf: now.UTC(), Sectors: []SectorQuote{}}
	expected := intelshared.LastCompletedSession(now).Format("2006-01-02")
	for _, etf := range SectorETFs {
		rows := bars[etf.Symbol]
		if mode == SectorsCompleted {
			done := make([]DailyBar, 0, len(rows))
			for _, r := range rows {
				if r.Date <= expected {
					done = append(done, r)
				}
			}
			rows = done
		}
		if len(rows) < 2 {
			out.Missing = append(out.Missing, etf.Symbol)
			continue
		}
		last, prev := rows[len(rows)-1], rows[len(rows)-2]
		if last.Close <= 0 || prev.Close <= 0 {
			out.Missing = append(out.Missing, etf.Symbol)
			continue
		}
		// The newest daily row is either a finished session (frozen close) or,
		// during regular hours, today's still-forming bar (delayed last price).
		basis := BasisFrozen
		if last.Date > expected {
			basis = BasisDelayed
		} else if last.Date < expected {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s: 最新日线为 %s，早于最近收盘交易日 %s", etf.Symbol, last.Date, expected))
		}
		out.Sectors = append(out.Sectors, SectorQuote{
			Symbol:      etf.Symbol,
			Name:        etf.Name,
			Price:       last.Close,
			PrevClose:   prev.Close,
			Change:      last.Close - prev.Close,
			ChangePct:   (last.Close - prev.Close) / prev.Close * 100,
			SessionDate: last.Date,
			Basis:       string(basis),
			Source:      yfinanceSourceName,
		})
	}
	return out
}
