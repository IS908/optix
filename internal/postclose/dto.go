package postclose

import (
	"time"

	"github.com/IS908/optix/internal/intelshared"
)

type EarningsReport struct {
	Symbol         string    `json:"symbol"`
	Source         string    `json:"source"`
	Basis          string    `json:"basis"`
	EventTime      time.Time `json:"event_time"`
	Timing         string    `json:"timing"`
	EPSEstimate    *float64  `json:"eps_estimate,omitempty"`
	EPSReported    *float64  `json:"eps_reported,omitempty"`
	EPSSurprisePct *float64  `json:"eps_surprise_pct,omitempty"`
	// Revenue fields are best-effort and usually absent: yfinance only carries a
	// revenue consensus for the next scheduled report, and reported revenue
	// only once its quarterly income statement has caught up.
	RevenueEstimate *float64 `json:"revenue_estimate,omitempty"`
	RevenueReported *float64 `json:"revenue_reported,omitempty"`
	// RevenueCurrency is the ISSUER'S REPORTING currency the revenue figures are
	// in — TWD for TSM, KRW for SK hynix, CNY for BABA — not necessarily the USD
	// the share price is quoted in. Present whenever a revenue figure is;
	// "unknown" when Yahoo did not say (never assume USD). The EPS fields carry
	// no currency at all: Yahoo does not label it and it varies by issuer.
	RevenueCurrency string `json:"revenue_currency,omitempty"`
	SurpriseLabel   string `json:"surprise_label"`
	Stale           bool   `json:"stale"`
}

// UpcomingEarnings is a not-yet-reported earnings date inside the next few
// trading days (#222 P1-4).
type UpcomingEarnings struct {
	Symbol      string    `json:"symbol"`
	Source      string    `json:"source"`
	Basis       string    `json:"basis"`
	EventTime   time.Time `json:"event_time"`
	EventDateET string    `json:"event_date_et"`
	// Timing: premarket | postmarket | unknown (derived from the ET hour Yahoo
	// attaches to the date; "unknown" means Yahoo gave no usable hour).
	Timing string `json:"timing"`
	// TradingDaysAway counts trading days after today up to the event date:
	// 0 = later today, 1 = the next trading day. An event dated on a weekend or
	// holiday counts as the next trading day after it (the first session that
	// can react), so 0 always means "today, and today trades".
	TradingDaysAway int      `json:"trading_days_away"`
	EPSEstimate     *float64 `json:"eps_estimate,omitempty"`
	RevenueEstimate *float64 `json:"revenue_estimate,omitempty"`
	// RevenueCurrency: issuer reporting currency of revenue_estimate (see
	// EarningsReport.RevenueCurrency).
	RevenueCurrency string `json:"revenue_currency,omitempty"`
	Watchlist       bool   `json:"watchlist"`
}

type EarningsDTO struct {
	AsOf         time.Time        `json:"as_of"`
	Source       string           `json:"source"`
	UniverseNote string           `json:"universe_note"`
	Reports      []EarningsReport `json:"reports"`
	// StaleDropped is how many stale reports --fresh-only removed from Reports.
	StaleDropped int `json:"stale_dropped,omitempty"`
	// Upcoming is never nil. UpcomingWindow names the window it covers.
	Upcoming       []UpcomingEarnings `json:"upcoming_earnings"`
	UpcomingWindow string             `json:"upcoming_window,omitempty"`
	Warnings       []string           `json:"warnings,omitempty"`
}

type TimelineEvent struct {
	TS       time.Time `json:"ts"`
	Symbol   string    `json:"symbol,omitempty"`
	Kind     string    `json:"kind"`
	Title    string    `json:"title"`
	Detail   string    `json:"detail"`
	Severity string    `json:"severity"`
}

type TimelineDTO struct {
	AsOf     time.Time       `json:"as_of"`
	Events   []TimelineEvent `json:"events"`
	Warnings []string        `json:"warnings,omitempty"`
}

type ReadAcrossEdge struct {
	Driver              string  `json:"driver"`
	Peer                string  `json:"peer"`
	SectorID            string  `json:"sector_id"`
	SectorLabel         string  `json:"sector_label"`
	Direction           string  `json:"direction"`
	SignalStrength      float64 `json:"signal_strength"`
	Lag                 string  `json:"lag"`
	DriverAfterHoursPct float64 `json:"driver_after_hours_pct"`
	Note                string  `json:"note"`
}

type ReadAcrossDTO struct {
	AsOf         time.Time        `json:"as_of"`
	SectorSource string           `json:"sector_source"`
	Edges        []ReadAcrossEdge `json:"edges"`
	Warnings     []string         `json:"warnings,omitempty"`
}

// Mover is one symbol's last completed regular session plus its after-hours
// move.
//
// Percent naming (#222 P0-1) — three different bases, never interchangeable:
//   - ChangeVsPrevClosePct: regular close vs the PREVIOUS regular close. This
//     is the headline "day change" every vendor prints. RegularPct is the same
//     number under its pre-#222 name, kept for existing consumers.
//   - IntradayOpenToClosePct: regular close vs the same day's regular open.
//   - AfterHoursPct: after-hours price vs the regular close.
//   - CombinedPct: after-hours price vs the previous regular close.
//
// Closes come from official unadjusted daily bars (Basis "delayed"). When the
// daily series is unavailable they are derived from 5m bars and Basis becomes
// "approx": close to, but not, the official closing print.
type Mover struct {
	Symbol      string  `json:"symbol"`
	Source      string  `json:"source"`
	Basis       string  `json:"basis"`
	SessionDate string  `json:"session_date"`
	PrevClose   float64 `json:"prev_close"`
	// RegularOpen is null when the source has no open for the session (then
	// intraday_open_to_close_pct is null too) — never a 0 placeholder.
	RegularOpen *float64 `json:"regular_open"`
	// RegularClose is the official regular-session close of SessionDate.
	RegularClose float64 `json:"regular_close"`
	// AfterHoursPrice is the last after-hours print of SessionDate; null when
	// no after-hours bar exists (then after_hours_pct is 0 and combined_pct
	// equals change_vs_prev_close_pct).
	AfterHoursPrice        *float64   `json:"after_hours_price"`
	AfterHoursAsOf         *time.Time `json:"after_hours_as_of,omitempty"`
	ChangeVsPrevClosePct   float64    `json:"change_vs_prev_close_pct"`
	IntradayOpenToClosePct *float64   `json:"intraday_open_to_close_pct"`
	RegularPct             float64    `json:"regular_pct"`
	AfterHoursPct          float64    `json:"after_hours_pct"`
	CombinedPct            float64    `json:"combined_pct"`
	Volume                 int64      `json:"volume"`
	// VolRatio is SessionDate's regular volume over the mean of the 20 sessions
	// before it; null when fewer than 20 prior sessions are available.
	VolRatio  *float64 `json:"vol_ratio"`
	Watchlist bool     `json:"watchlist"`
}

// WatchlistQuote is a Mover plus listing metadata, emitted for EVERY watchlist
// symbol (movers[] only carries the ranked top/bottom) — #222 P0-1.
type WatchlistQuote struct {
	Mover
	Name     string `json:"name,omitempty"`
	Market   string `json:"market,omitempty"`
	Exchange string `json:"exchange,omitempty"`
	Country  string `json:"country,omitempty"`
	// IsADR is a HEURISTIC (yfinance has no authoritative ADR flag): a US-listed
	// equity whose issuer country is not the United States and whose reporting
	// currency is not USD. null when the metadata needed to decide is missing.
	IsADR *bool `json:"is_adr"`
}

type MoversDTO struct {
	AsOf         time.Time `json:"as_of"`
	UniverseNote string    `json:"universe_note"`
	Gainers      []Mover   `json:"gainers"`
	Losers       []Mover   `json:"losers"`
	Warnings     []string  `json:"warnings,omitempty"`
}

type BundleDTO struct {
	// Calendar says whether "today" was a trading day at all, so a brief built
	// on a weekend or holiday does not report a stale close as today's.
	Calendar   intelshared.CalendarDTO `json:"calendar"`
	Earnings   EarningsDTO             `json:"earnings"`
	Timeline   TimelineDTO             `json:"timeline"`
	ReadAcross ReadAcrossDTO           `json:"read_across"`
	Movers     MoversDTO               `json:"movers"`
	// WatchlistQuotes / WatchlistMissing / WatchlistNote are present only with
	// BundleOptions.AllWatchlist. Every watchlist symbol is in exactly one of
	// the first two.
	// omitzero（非 omitempty）：没要 --all-watchlist 时 nil → 省略；要了但自选为空
	// 或全部缺数据时输出 []，不让「没取到」看起来像「没请求」。
	WatchlistQuotes  []WatchlistQuote `json:"watchlist_quotes,omitzero"`
	WatchlistMissing []string         `json:"watchlist_missing,omitempty"`
	WatchlistNote    string           `json:"watchlist_note,omitempty"`
	Warnings         []string         `json:"warnings,omitempty"`
}
