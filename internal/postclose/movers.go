package postclose

import (
	"fmt"
	"sort"
	"time"

	"github.com/IS908/optix/internal/intelshared"
	"github.com/IS908/optix/internal/marketdata"
	"github.com/IS908/optix/pkg/model"
)

var nyLoc = intelshared.NY()

var curatedUniverse = []string{"AAPL", "NVDA", "MSFT", "AMZN", "META", "GOOGL", "TSLA", "AVGO", "AMD", "SPY", "QQQ"}

const (
	dateLayout = "2006-01-02"
	// afterHoursWindow：常规收盘后的盘后窗口（16:00–20:00；半日 13:00–17:00）。
	afterHoursWindow = 4 * time.Hour
	// volRatioSessions：vol_ratio 基线 = 此前 20 个交易日的日均成交量。
	volRatioSessions = 20

	afterHoursAbsentWarning = ": 盘后 bar 缺席，使用常规收盘价"
)

func Universe(watchlist []string) (symbols []string, inWL map[string]bool) {
	inWL = map[string]bool{}
	seen := map[string]bool{}
	add := func(s string, wl bool) {
		s = intelshared.NormalizeSymbol(s)
		if s == "" {
			return
		}
		if wl {
			inWL[s] = true
		}
		if seen[s] {
			return
		}
		seen[s] = true
		symbols = append(symbols, s)
	}
	for _, s := range watchlist {
		add(s, true)
	}
	for _, s := range curatedUniverse {
		add(s, false)
	}
	return symbols, inWL
}

// BuildSessionQuotes turns official daily bars plus 5m extended-hours bars into
// one Mover per symbol for the LAST COMPLETED regular session at now.
//
// Why two series (#222): a 5m series cannot give an official close. Its last
// regular bar is not the closing-auction print, and Yahoo labels bars by START
// time, so the 16:00 bar is already after-hours. The pre-#222 code counted that
// 16:00 bar as the regular close, which on an earnings night turned MU's
// official −6.22% day into a reported −2.72%. Closes therefore come from the
// daily series; 5m bars only supply the after-hours price.
//
// A symbol with no usable daily rows falls back to a 5m derivation (with the
// session boundary fixed) and is marked Basis "approx" plus a warning.
// Results are sorted by |combined_pct| descending.
func BuildSessionQuotes(daily map[string][]marketdata.DailyBar, intraday map[string][]model.OHLCV, watchlist map[string]bool, now time.Time) ([]Mover, []string) {
	out := []Mover{}
	warnings := []string{}
	lastCompleted := intelshared.LastCompletedSession(now).Format(dateLayout)

	symbols := map[string]bool{}
	dailyBySym := map[string][]marketdata.DailyBar{}
	for sym, rows := range daily {
		if s := intelshared.NormalizeSymbol(sym); s != "" {
			symbols[s] = true
			dailyBySym[s] = rows
		}
	}
	intradayBySym := map[string][]model.OHLCV{}
	for sym, bars := range intraday {
		if s := intelshared.NormalizeSymbol(sym); s != "" {
			symbols[s] = true
			intradayBySym[s] = bars
		}
	}
	ordered := make([]string, 0, len(symbols))
	for s := range symbols {
		ordered = append(ordered, s)
	}
	sort.Strings(ordered) // deterministic warnings + stable ties

	for _, symbol := range ordered {
		bars := sortedBars(intradayBySym[symbol])
		m, ok := quoteFromDaily(symbol, dailyBySym[symbol], lastCompleted)
		if !ok {
			m, ok = quoteFromIntraday(symbol, bars, lastCompleted)
			if !ok {
				continue
			}
			warnings = append(warnings, symbol+": 官方日线缺席，收盘价由 5m bar 推导（approx，非官方收盘价）")
		} else if m.SessionDate < lastCompleted {
			warnings = append(warnings, fmt.Sprintf("%s: 最新日线为 %s，早于最近收盘交易日 %s", symbol, m.SessionDate, lastCompleted))
		}
		if price, at, has := afterHoursPrint(bars, m.SessionDate, now); has {
			p, ts := price, at
			m.AfterHoursPrice, m.AfterHoursAsOf = &p, &ts
			m.AfterHoursPct = (price - m.RegularClose) / m.RegularClose * 100
			m.CombinedPct = (price - m.PrevClose) / m.PrevClose * 100
		} else {
			m.CombinedPct = m.ChangeVsPrevClosePct
			warnings = append(warnings, symbol+afterHoursAbsentWarning)
		}
		m.Watchlist = watchlist[symbol]
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool { return abs(out[i].CombinedPct) > abs(out[j].CombinedPct) })
	return out, warnings
}

// quoteFromDaily reads the last completed session (and the one before it) off
// the official daily series. Rows dated after lastCompleted are today's
// still-forming bar and are ignored: this view reports finished sessions only.
func quoteFromDaily(symbol string, rows []marketdata.DailyBar, lastCompleted string) (Mover, bool) {
	done := make([]marketdata.DailyBar, 0, len(rows))
	for _, r := range rows {
		if r.Date <= lastCompleted && r.Close > 0 {
			done = append(done, r)
		}
	}
	if len(done) < 2 {
		return Mover{}, false
	}
	sort.Slice(done, func(i, j int) bool { return done[i].Date < done[j].Date })
	last, prev := done[len(done)-1], done[len(done)-2]
	m := Mover{
		Symbol:               symbol,
		Source:               "yfinance",
		Basis:                string(marketdata.BasisDelayed),
		SessionDate:          last.Date,
		PrevClose:            prev.Close,
		RegularClose:         last.Close,
		ChangeVsPrevClosePct: (last.Close - prev.Close) / prev.Close * 100,
		Volume:               last.Volume,
	}
	m.RegularPct = m.ChangeVsPrevClosePct
	if last.Open > 0 {
		open := last.Open
		v := (last.Close - open) / open * 100
		m.RegularOpen, m.IntradayOpenToClosePct = &open, &v
	}
	m.VolRatio = volRatio(done)
	return m, true
}

// volRatio：最新一日成交量 / 此前 volRatioSessions 个交易日均量。样本不足或
// 均量为 0（指数类无成交量）时返回 nil —— 不拿短样本冒充 20 日均量。
func volRatio(done []marketdata.DailyBar) *float64 {
	if len(done) < volRatioSessions+1 {
		return nil
	}
	last := done[len(done)-1]
	var sum int64
	for _, r := range done[len(done)-1-volRatioSessions : len(done)-1] {
		sum += r.Volume
	}
	if sum <= 0 || last.Volume <= 0 {
		return nil
	}
	v := float64(last.Volume) / (float64(sum) / volRatioSessions)
	return &v
}

// quoteFromIntraday is the degraded path: closes approximated from 5m bars.
// Regular bars are [09:30, close) — the close-time bar itself is after-hours.
func quoteFromIntraday(symbol string, bars []model.OHLCV, lastCompleted string) (Mover, bool) {
	type session struct {
		date        string
		open, close float64
		volume      int64
	}
	var sessions []session
	for _, b := range bars {
		et := b.Timestamp.In(nyLoc)
		day := et.Format(dateLayout)
		if day > lastCompleted || !isRegular(et) || b.Close <= 0 {
			continue
		}
		if n := len(sessions); n == 0 || sessions[n-1].date != day {
			sessions = append(sessions, session{date: day, open: b.Open})
		}
		cur := &sessions[len(sessions)-1]
		cur.close = b.Close
		cur.volume += b.Volume
	}
	if len(sessions) < 2 {
		return Mover{}, false
	}
	last, prev := sessions[len(sessions)-1], sessions[len(sessions)-2]
	m := Mover{
		Symbol:               symbol,
		Source:               "yfinance",
		Basis:                string(marketdata.BasisApprox),
		SessionDate:          last.date,
		PrevClose:            prev.close,
		RegularClose:         last.close,
		ChangeVsPrevClosePct: (last.close - prev.close) / prev.close * 100,
		Volume:               last.volume,
	}
	m.RegularPct = m.ChangeVsPrevClosePct
	if last.open > 0 {
		open := last.open
		v := (last.close - open) / open * 100
		m.RegularOpen, m.IntradayOpenToClosePct = &open, &v
	}
	return m, true
}

// afterHoursPrint returns the last after-hours bar of sessionDate at or before
// now: bars starting in [close, close+4h), where close is 16:00 ET or 13:00 ET
// on an early-close day.
func afterHoursPrint(bars []model.OHLCV, sessionDate string, now time.Time) (price float64, at time.Time, ok bool) {
	for _, b := range bars {
		et := b.Timestamp.In(nyLoc)
		if et.Format(dateLayout) != sessionDate || b.Timestamp.After(now) || b.Close <= 0 {
			continue
		}
		if isAfterHours(et) {
			price, at, ok = b.Close, b.Timestamp.UTC(), true
		}
	}
	return price, at, ok
}

func sortedBars(bars []model.OHLCV) []model.OHLCV {
	out := append([]model.OHLCV(nil), bars...) // never reorder the caller's slice
	sort.Slice(out, func(i, j int) bool { return out[i].Timestamp.Before(out[j].Timestamp) })
	return out
}

// isRegular：bar 起始时刻落在 [09:30, 收盘)。bar 以起始时刻标注，故收盘钟点
// 那根（16:00，半日 13:00）已属盘后，不能算常规时段（#222 根因）。
func isRegular(t time.Time) bool {
	et := t.In(nyLoc)
	open := time.Date(et.Year(), et.Month(), et.Day(), 9, 30, 0, 0, nyLoc)
	return !et.Before(open) && et.Before(intelshared.SessionClose(et))
}

// isAfterHours：bar 起始时刻落在 [收盘, 收盘+4h)。
func isAfterHours(t time.Time) bool {
	et := t.In(nyLoc)
	closeAt := intelshared.SessionClose(et)
	return !et.Before(closeAt) && et.Before(closeAt.Add(afterHoursWindow))
}

func rankPostcloseMovers(in []Mover) (gainers, losers []Mover) {
	for _, m := range in {
		if m.CombinedPct >= 0 {
			gainers = append(gainers, m)
		} else {
			losers = append(losers, m)
		}
	}
	sort.SliceStable(gainers, func(i, j int) bool { return gainers[i].CombinedPct > gainers[j].CombinedPct })
	sort.SliceStable(losers, func(i, j int) bool { return losers[i].CombinedPct < losers[j].CombinedPct })
	const top = 8
	if len(gainers) > top {
		gainers = gainers[:top]
	}
	if len(losers) > top {
		losers = losers[:top]
	}
	return gainers, losers
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
