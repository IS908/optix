package postclose

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/IS908/optix/internal/intelshared"
	"github.com/IS908/optix/internal/marketdata"
)

// BuildEarningsReports filters raw earnings events into the [now-past, now+future]
// window and flags rows older than staleAfter (relative to now) as Stale. past
// must be > staleAfter for the Stale flag to be reachable; the legacy
// past == staleAfter == 14d made Stale structurally unreachable (every row that
// survived the filter was newer than the threshold). #174.2
func BuildEarningsReports(raw map[string][]marketdata.EarningsEvent, now time.Time, past, future, staleAfter time.Duration) []EarningsReport {
	start := now.Add(-past)
	end := now.Add(future)
	staleBefore := now.Add(-staleAfter)
	out := []EarningsReport{}
	for sym, rows := range raw {
		for _, r := range rows {
			if r.EventTime.Before(start) || r.EventTime.After(end) {
				continue
			}
			symbol := strings.ToUpper(strings.TrimSpace(r.Symbol))
			if symbol == "" {
				symbol = strings.ToUpper(strings.TrimSpace(sym))
			}
			out = append(out, EarningsReport{
				Symbol:          symbol,
				Source:          "yfinance",
				Basis:           string(marketdata.BasisDelayed),
				EventTime:       r.EventTime.UTC(),
				Timing:          r.Timing,
				EPSEstimate:     r.EPSEstimate,
				EPSReported:     r.EPSReported,
				EPSSurprisePct:  r.EPSSurprisePct,
				RevenueEstimate: r.RevenueEstimate,
				RevenueReported: r.RevenueReported,
				RevenueCurrency: revenueCurrency(r.RevenueCurrency, r.RevenueEstimate, r.RevenueReported),
				SurpriseLabel:   surpriseLabel(r.EPSReported, r.EPSEstimate, r.EPSSurprisePct),
				Stale:           r.EventTime.Before(staleBefore),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EventTime.Equal(out[j].EventTime) {
			return out[i].Symbol < out[j].Symbol
		}
		return out[i].EventTime.Before(out[j].EventTime)
	})
	return out
}

// BuildUpcomingEarnings lists not-yet-reported earnings dates from now through
// the days-th trading day after today (ET calendar dates, NYSE calendar aware),
// soonest first. A row that already carries a reported EPS is never upcoming,
// whatever its timestamp says.
func BuildUpcomingEarnings(raw map[string][]marketdata.EarningsEvent, watchlist map[string]bool, now time.Time, days int) []UpcomingEarnings {
	out := []UpcomingEarnings{}
	if days <= 0 {
		return out
	}
	today := now.In(nyLoc).Format(dateLayout)
	lastDay := intelshared.TradingDaysAhead(now, days).Format(dateLayout)
	for sym, rows := range raw {
		for _, r := range rows {
			if r.EPSReported != nil || !r.EventTime.After(now) {
				continue
			}
			eventDay := r.EventTime.In(nyLoc).Format(dateLayout)
			if eventDay > lastDay {
				continue
			}
			symbol := strings.ToUpper(strings.TrimSpace(r.Symbol))
			if symbol == "" {
				symbol = strings.ToUpper(strings.TrimSpace(sym))
			}
			out = append(out, UpcomingEarnings{
				Symbol:          symbol,
				Source:          "yfinance",
				Basis:           string(marketdata.BasisDelayed),
				EventTime:       r.EventTime.UTC(),
				EventDateET:     eventDay,
				Timing:          r.Timing,
				TradingDaysAway: tradingDaysBetween(today, r.EventTime),
				EPSEstimate:     r.EPSEstimate,
				RevenueEstimate: r.RevenueEstimate,
				RevenueCurrency: revenueCurrency(r.RevenueCurrency, r.RevenueEstimate),
				Watchlist:       watchlist[symbol],
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EventTime.Equal(out[j].EventTime) {
			return out[i].Symbol < out[j].Symbol
		}
		return out[i].EventTime.Before(out[j].EventTime)
	})
	return out
}

// revenueCurrency labels a revenue figure with the currency it is denominated
// in. No figure → no label; a figure whose currency Yahoo did not report is
// labeled "unknown" rather than left to be read as USD.
func revenueCurrency(currency string, figures ...*float64) string {
	for _, f := range figures {
		if f != nil {
			if c := strings.ToUpper(strings.TrimSpace(currency)); c != "" {
				return c
			}
			return "unknown"
		}
	}
	return ""
}

// tradingDaysBetween counts trading days d with today < d <= the event's
// session day. An event dated on a non-trading day (weekend/holiday) belongs to
// the next trading day after it, so it never reads as 0 = "later today".
func tradingDaysBetween(today string, event time.Time) int {
	target := event.In(nyLoc)
	if !intelshared.IsTradingDay(target) {
		target = intelshared.NextTradingDay(target)
	}
	targetDay := target.Format(dateLayout)
	n := 0
	day, _ := time.ParseInLocation(dateLayout, today, nyLoc)
	for i := 0; i < 60; i++ { // bounded: the window is at most 20 trading days
		day = day.AddDate(0, 0, 1)
		if day.Format(dateLayout) > targetDay {
			break
		}
		if intelshared.IsTradingDay(day) {
			n++
		}
	}
	return n
}

func surpriseLabel(reported, estimate, surprisePct *float64) string {
	if reported == nil {
		return "scheduled"
	}
	var pct float64
	if surprisePct != nil {
		pct = *surprisePct
	} else if estimate != nil && *estimate != 0 {
		pct = (*reported - *estimate) / math.Abs(*estimate) * 100
	} else {
		return "reported"
	}
	switch {
	case pct >= 2:
		return "beat"
	case pct <= -2:
		return "miss"
	default:
		return "inline"
	}
}
