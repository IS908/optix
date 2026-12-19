package postclose

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/IS908/optix/internal/intelshared"
	"github.com/IS908/optix/internal/marketdata"
	"github.com/IS908/optix/internal/portfolio"
	"github.com/IS908/optix/pkg/model"
)

const (
	earningsLimit = 12
	marketDays    = 5
	// DefaultUpcomingDays：upcoming_earnings 默认覆盖未来 5 个交易日。
	DefaultUpcomingDays = 5
	// MaxUpcomingDays：upcoming_earnings 窗口上限（取数只覆盖未来 30 自然日）。
	MaxUpcomingDays = 20

	earningsPastWindow   = 30 * 24 * time.Hour
	earningsFutureWindow = 30 * 24 * time.Hour
	earningsStaleAfter   = 14 * 24 * time.Hour

	watchlistNote = "regular_close/prev_close 取官方未复权日线；change_vs_prev_close_pct=收盘对前收，" +
		"intraday_open_to_close_pct=收盘对当日开盘；is_adr 为启发式（美股上市 + 发行人国家非美国 + 财报货币非 USD），" +
		"yfinance 无权威 ADR 标识"
)

type MarketSource interface {
	Earnings(ctx context.Context, symbols []string, limit int) (map[string][]marketdata.EarningsEvent, error)
	// PostcloseBars: 5m bars including pre/post market (after-hours prices).
	PostcloseBars(ctx context.Context, symbols []string, days int) (map[string][]model.OHLCV, error)
	// DailyBars: official unadjusted daily bars (closes, opens, volumes).
	DailyBars(ctx context.Context, symbols []string) (map[string][]marketdata.DailyBar, error)
	// SymbolMeta: listing metadata; only fetched for --all-watchlist.
	SymbolMeta(ctx context.Context, symbols []string) (map[string]marketdata.SymbolMeta, error)
}

// BundleOptions selects the optional parts of the postclose bundle (#222).
// The zero value reproduces the pre-#222 bundle plus calendar and
// upcoming_earnings.
type BundleOptions struct {
	// AllWatchlist adds watchlist_quotes[] — one row per watchlist symbol with
	// absolute prices and listing metadata, not just the ranked movers.
	AllWatchlist bool
	// FreshOnly drops stale earnings reports (older than 14 days).
	FreshOnly bool
	// UpcomingDays is the upcoming_earnings window in trading days
	// (0 → DefaultUpcomingDays).
	UpcomingDays int
}

type Service struct {
	src          MarketSource
	sectors      *portfolio.SectorMap
	sectorSource string
	Now          func() time.Time
}

func NewService(src MarketSource, sectors *portfolio.SectorMap, sectorSource string) *Service {
	if sectors == nil {
		sectors = &portfolio.SectorMap{SectorLabels: map[string]string{}, TickerSectors: map[string]string{}}
	}
	if sectorSource == "" {
		sectorSource = "<unknown>"
	}
	return &Service{src: src, sectors: sectors, sectorSource: sectorSource}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) Earnings(ctx context.Context, watchlist []string) (EarningsDTO, error) {
	return s.earnings(ctx, watchlist, BundleOptions{}, s.now()), nil
}

func (s *Service) earnings(ctx context.Context, watchlist []string, opts BundleOptions, now time.Time) EarningsDTO {
	days := normalizeUpcomingDays(opts.UpcomingDays)
	out := EarningsDTO{
		AsOf:           now.UTC(),
		Source:         "yfinance earnings_dates (EPS-only degraded consensus)",
		UniverseNote:   "自选股 + 内置精选集；EPS 共识为免费 yfinance 降级口径；营收字段尽力而为（多数缺席）",
		Reports:        []EarningsReport{},
		Upcoming:       []UpcomingEarnings{},
		UpcomingWindow: fmt.Sprintf("未来 %d 个交易日（至 %s ET）", days, intelshared.TradingDaysAhead(now, days).Format(dateLayout)),
	}
	symbols, inWL := Universe(watchlist)
	raw, err := s.src.Earnings(ctx, symbols, earningsLimit)
	if err != nil {
		out.Warnings = append(out.Warnings, "earnings: "+err.Error())
		return out
	}
	// 30d past window keeps rows older than the 14d staleAfter threshold so the
	// Stale flag is reachable (#174.2); 30d future window catches scheduled
	// upcoming earnings for the same Postclose view.
	out.Reports = BuildEarningsReports(raw, now.UTC(), earningsPastWindow, earningsFutureWindow, earningsStaleAfter)
	if len(out.Reports) == 0 {
		out.Warnings = append(out.Warnings, "earnings: 当前 universe 内无近期财报行")
	}
	if opts.FreshOnly {
		fresh := make([]EarningsReport, 0, len(out.Reports))
		for _, r := range out.Reports {
			if r.Stale {
				out.StaleDropped++
				continue
			}
			fresh = append(fresh, r)
		}
		out.Reports = fresh
	}
	out.Upcoming = BuildUpcomingEarnings(raw, inWL, now, days)
	return out
}

func normalizeUpcomingDays(days int) int {
	switch {
	case days <= 0:
		return DefaultUpcomingDays
	case days > MaxUpcomingDays:
		return MaxUpcomingDays
	default:
		return days
	}
}

// sessionSnapshot is one round of market data for the whole universe: every
// symbol's last-completed-session quote, unranked.
type sessionSnapshot struct {
	quotes   []Mover
	warnings []string
	// sourceWarnings: the subset of warnings that says a whole data source
	// failed (not one symbol). The bundle repeats these at the top level so a
	// consumer reading only watchlist_quotes + warnings sees why every row
	// lost its after-hours price or went approx.
	sourceWarnings []string
	err            error
}

// snapshot fetches the 5m and daily series concurrently (two independent
// yfinance subprocesses). Each one degrades on its own:
//   - daily failed → closes fall back to the 5m approximation (basis approx);
//   - 5m failed    → official closes survive, only the after-hours price is
//     missing (after_hours_price null). Closes never depended on 5m bars, so
//     losing them must not throw the daily series away.
//
// Only when both fail is there nothing to report (snap.err).
func (s *Service) snapshot(ctx context.Context, symbols []string, inWL map[string]bool, now time.Time) sessionSnapshot {
	var (
		wg       sync.WaitGroup
		bars     map[string][]model.OHLCV
		daily    map[string][]marketdata.DailyBar
		barsErr  error
		dailyErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		bars, barsErr = s.src.PostcloseBars(ctx, symbols, marketDays)
	}()
	go func() {
		defer wg.Done()
		daily, dailyErr = s.src.DailyBars(ctx, symbols)
	}()
	wg.Wait()
	if barsErr != nil && dailyErr != nil {
		return sessionSnapshot{err: fmt.Errorf("5m bars: %v; daily bars: %v", barsErr, dailyErr)}
	}
	var snap sessionSnapshot
	// Guard the data, not just the error: a failed fetch must not leave a
	// half-filled map behind for BuildSessionQuotes to trust.
	if dailyErr != nil {
		daily = nil
		snap.sourceWarnings = append(snap.sourceWarnings, "官方日线获取失败，收盘价降级为 5m bar 推导: "+dailyErr.Error())
	}
	if barsErr != nil {
		bars = nil
		snap.sourceWarnings = append(snap.sourceWarnings, "5m bar 获取失败，盘后价缺席（收盘价仍取官方日线）: "+barsErr.Error())
	}
	for _, w := range snap.sourceWarnings {
		snap.warnings = append(snap.warnings, "movers: "+w)
	}
	quotes, warnings := BuildSessionQuotes(daily, bars, inWL, now)
	snap.quotes = quotes
	if barsErr != nil {
		// One source-level warning already says after-hours is gone; do not
		// repeat it once per symbol.
		warnings = dropAfterHoursAbsentWarnings(warnings)
	}
	snap.warnings = append(snap.warnings, warnings...)
	return snap
}

func dropAfterHoursAbsentWarnings(in []string) []string {
	out := in[:0:0]
	for _, w := range in {
		if !strings.HasSuffix(w, afterHoursAbsentWarning) {
			out = append(out, w)
		}
	}
	return out
}

func (s *Service) Movers(ctx context.Context, watchlist []string) (MoversDTO, error) {
	now := s.now()
	symbols, inWL := Universe(watchlist)
	return s.moversFromSnapshot(s.snapshot(ctx, symbols, inWL, now), now), nil
}

func (s *Service) moversFromSnapshot(snap sessionSnapshot, now time.Time) MoversDTO {
	out := MoversDTO{
		AsOf:         now.UTC(),
		UniverseNote: "自选股 + 内置精选集；排名依据常规盘+盘后合并变化；收盘价取官方日线",
		Gainers:      []Mover{},
		Losers:       []Mover{},
	}
	if snap.err != nil {
		out.Warnings = append(out.Warnings, "movers: "+snap.err.Error())
		return out
	}
	out.Warnings = append(out.Warnings, snap.warnings...)
	out.Gainers, out.Losers = rankPostcloseMovers(snap.quotes)
	if out.Gainers == nil {
		out.Gainers = []Mover{}
	}
	if out.Losers == nil {
		out.Losers = []Mover{}
	}
	if len(out.Gainers) == 0 && len(out.Losers) == 0 {
		out.Warnings = append(out.Warnings, "movers: 收盘后 bar 不足")
	}
	return out
}

func (s *Service) ReadAcross(ctx context.Context, watchlist []string) (ReadAcrossDTO, error) {
	movers, _ := s.Movers(ctx, watchlist)
	return s.readAcrossFromMovers(movers, true), nil
}

func (s *Service) readAcrossFromMovers(movers MoversDTO, includeMoverWarnings bool) ReadAcrossDTO {
	out := ReadAcrossDTO{
		AsOf:         s.now().UTC(),
		SectorSource: s.sectorSource,
		Edges:        []ReadAcrossEdge{},
	}
	all := append(append([]Mover{}, movers.Gainers...), movers.Losers...)
	if includeMoverWarnings {
		out.Warnings = append(out.Warnings, movers.Warnings...)
	}
	out.Edges = BuildReadAcrossEdges(all, s.sectors)
	if len(out.Edges) == 0 {
		out.Warnings = append(out.Warnings, "read_across: 未触发同板块传导边")
	}
	return out
}

func (s *Service) Timeline(ctx context.Context, watchlist []string) (TimelineDTO, error) {
	out := TimelineDTO{AsOf: s.now().UTC(), Events: []TimelineEvent{}}
	earnings, _ := s.Earnings(ctx, watchlist)
	movers, _ := s.Movers(ctx, watchlist)
	readAcross := s.readAcrossFromMovers(movers, false)
	out.Warnings = append(out.Warnings, earnings.Warnings...)
	out.Warnings = append(out.Warnings, movers.Warnings...)
	out.Warnings = append(out.Warnings, readAcross.Warnings...)
	allMoves := append(append([]Mover{}, movers.Gainers...), movers.Losers...)
	out.Events = BuildTimeline(s.now().UTC(), earnings.Reports, allMoves, readAcross.Edges)
	if len(out.Events) == 0 {
		out.Warnings = append(out.Warnings, "timeline: 暂无结构化收盘后事件")
	}
	return out, nil
}

// Bundle returns the default bundle (BundleOptions zero value).
func (s *Service) Bundle(ctx context.Context, watchlist []string) (BundleDTO, error) {
	return s.BundleWith(ctx, watchlist, BundleOptions{})
}

// BundleWith builds every postclose card from ONE round of market data.
// Earnings, the bar snapshot and (when requested) listing metadata are
// independent yfinance round trips, so they run concurrently; each card still
// degrades on its own.
func (s *Service) BundleWith(ctx context.Context, watchlist []string, opts BundleOptions) (BundleDTO, error) {
	now := s.now()
	symbols, inWL := Universe(watchlist)
	wlSymbols := watchlistOrder(watchlist)

	var (
		wg       sync.WaitGroup
		earnings EarningsDTO
		snap     sessionSnapshot
		meta     map[string]marketdata.SymbolMeta
		metaErr  error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		earnings = s.earnings(ctx, watchlist, opts, now)
	}()
	go func() {
		defer wg.Done()
		snap = s.snapshot(ctx, symbols, inWL, now)
	}()
	if opts.AllWatchlist && len(wlSymbols) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			meta, metaErr = s.src.SymbolMeta(ctx, wlSymbols)
		}()
	}
	wg.Wait()

	movers := s.moversFromSnapshot(snap, now)
	readAcross := s.readAcrossFromMovers(movers, true)
	timeline := TimelineDTO{AsOf: now.UTC(), Events: []TimelineEvent{}}
	allMoves := append(append([]Mover{}, movers.Gainers...), movers.Losers...)
	timeline.Events = BuildTimeline(now.UTC(), earnings.Reports, allMoves, readAcross.Edges)
	timeline.Warnings = append(timeline.Warnings, earnings.Warnings...)
	timeline.Warnings = append(timeline.Warnings, movers.Warnings...)
	timeline.Warnings = append(timeline.Warnings, readAcross.Warnings...)
	if len(timeline.Events) == 0 {
		timeline.Warnings = append(timeline.Warnings, "timeline: 暂无结构化收盘后事件")
	}
	out := BundleDTO{
		Calendar:   intelshared.CalendarAt(now),
		Earnings:   earnings,
		Timeline:   timeline,
		ReadAcross: readAcross,
		Movers:     movers,
	}
	if w := justClosedWarning(now); w != "" {
		out.Warnings = append(out.Warnings, w)
	}
	if opts.AllWatchlist {
		if metaErr != nil {
			meta = nil
			out.Warnings = append(out.Warnings, "watchlist_quotes: 标的元数据获取失败（market/exchange/is_adr 缺席）: "+metaErr.Error())
		}
		out.WatchlistQuotes, out.WatchlistMissing = BuildWatchlistQuotes(wlSymbols, snap.quotes, meta)
		out.WatchlistNote = watchlistNote
		if snap.err != nil {
			out.Warnings = append(out.Warnings, "watchlist_quotes: "+snap.err.Error())
		}
		for _, w := range snap.sourceWarnings {
			out.Warnings = append(out.Warnings, "watchlist_quotes: "+w)
		}
	}
	return out, nil
}

// settleWindow：收盘钟响后这段时间内，日线的「收盘价」可能还是集合竞价前的最后
// 成交、当日成交量也未含收盘竞价。未经实盘验证，属保守提示；16:30 对账检查点
// 不受影响。
const settleWindow = 15 * time.Minute

func justClosedWarning(now time.Time) string {
	if !intelshared.IsTradingDay(now) {
		return ""
	}
	closeAt := intelshared.SessionClose(now)
	if now.Before(closeAt) || !now.Before(closeAt.Add(settleWindow)) {
		return ""
	}
	return fmt.Sprintf("收盘后 %d 分钟内：日线收盘价/成交量可能尚未包含收盘集合竞价，建议 %s ET 后重取",
		int(settleWindow.Minutes()), closeAt.Add(settleWindow).In(nyLoc).Format("15:04"))
}

// watchlistOrder normalizes and de-duplicates the watchlist, keeping its order.
func watchlistOrder(watchlist []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(watchlist))
	for _, s := range watchlist {
		sym := intelshared.NormalizeSymbol(s)
		if sym == "" || seen[sym] {
			continue
		}
		seen[sym] = true
		out = append(out, sym)
	}
	return out
}

// BuildWatchlistQuotes emits one row per watchlist symbol, in watchlist order.
// A symbol with no quote goes to missing instead — every input symbol lands in
// exactly one of the two results. quotes is always non-nil.
func BuildWatchlistQuotes(watchlist []string, quotes []Mover, meta map[string]marketdata.SymbolMeta) (out []WatchlistQuote, missing []string) {
	bySymbol := make(map[string]Mover, len(quotes))
	for _, q := range quotes {
		bySymbol[q.Symbol] = q
	}
	out = []WatchlistQuote{}
	for _, sym := range watchlist {
		q, ok := bySymbol[sym]
		if !ok {
			missing = append(missing, sym)
			continue
		}
		row := WatchlistQuote{Mover: q}
		if m, has := meta[sym]; has {
			row.Name, row.Market, row.Exchange, row.Country = m.Name, m.Market, m.Exchange, m.Country
			row.IsADR = likelyADR(m)
		}
		out = append(out, row)
	}
	return out, missing
}

// likelyADR is a heuristic — yfinance exposes no authoritative ADR flag.
// A US-listed equity counts as an ADR-style foreign listing when its issuer
// country is not the United States AND its reporting currency is not USD
// (the second test keeps USD-reporting foreign direct listings out). Returns
// nil when the fields needed to decide are missing.
func likelyADR(m marketdata.SymbolMeta) *bool {
	if m.QuoteType == "" {
		return nil
	}
	if m.QuoteType != "EQUITY" {
		v := false
		return &v
	}
	if m.Country == "" || m.FinancialCurrency == "" {
		return nil
	}
	v := m.Country != "United States" && m.FinancialCurrency != "USD" &&
		(m.Market == "" || m.Market == "us_market")
	return &v
}
