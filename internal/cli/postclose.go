package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/IS908/optix/internal/datastore/sqlite"
	"github.com/IS908/optix/internal/intel"
	"github.com/IS908/optix/internal/intelshared"
	"github.com/IS908/optix/internal/marketdata"
	"github.com/IS908/optix/internal/postclose"
	"github.com/spf13/cobra"
)

// postcloseOutput is the `optix postclose --format json` contract: the service
// bundle, flattened, plus the optional cards that live outside the postclose
// plane (#222 P1-5 — one command for a full close brief).
type postcloseOutput struct {
	postclose.BundleDTO
	// Pulse: postclose-view market pulse (--with-pulse). Same schema as
	// `optix pulse --view postclose --format json`.
	Pulse *intel.PulseDTO `json:"pulse,omitempty"`
	// Sectors: 11 SPDR sector ETFs for the last completed session
	// (--with-sectors) — the same array shape as pulse's sectors[]. ETFs that
	// could not be priced are in SectorsMissing; sector warnings join Warnings.
	// omitzero: absent when not requested, [] when requested but nothing priced.
	Sectors        []marketdata.SectorQuote `json:"sectors,omitzero"`
	SectorsMissing []string                 `json:"sectors_missing,omitempty"`
	// Charts: PNGs written by --render-charts.
	Charts *postclose.ChartsDTO `json:"charts,omitempty"`
}

type postcloseFlags struct {
	format       string
	allWatchlist bool
	freshOnly    bool
	upcomingDays int
	withPulse    bool
	withSectors  bool
	chartsDir    string
}

// normalize validates the flags and applies the implications between them.
func (f *postcloseFlags) normalize() error {
	if err := validateOutputFormat(f.format); err != nil {
		return err
	}
	if f.upcomingDays < 0 || f.upcomingDays > postclose.MaxUpcomingDays {
		return fmt.Errorf("invalid --upcoming-days %d: must be between 0 and %d (0 = default %d)",
			f.upcomingDays, postclose.MaxUpcomingDays, postclose.DefaultUpcomingDays)
	}
	// Charts plot the sector and watchlist series, so asking for charts asks
	// for that data too.
	if f.chartsDir != "" {
		f.allWatchlist, f.withSectors = true, true
	}
	return nil
}

// pulseLiveWarning flags the one moment the pulse block and the rest of the
// brief describe different things: during the regular session the quotes,
// movers and sectors are the PREVIOUS session's closes while pulse is the
// market right now — and the postclose view still labels its indices
// basis "frozen", so the block cannot say so itself.
func pulseLiveWarning(now time.Time) string {
	if intel.PhaseAt(now) != intel.PhaseIntraday {
		return ""
	}
	return "pulse: 当前为盘中，pulse 块是此刻行情（指数 basis 标注为 frozen 但并未收盘），" +
		"而 watchlist_quotes / movers / sectors 为上一交易日收盘；收盘后重跑可得同一交易日数据"
}

func (f postcloseFlags) bundleOptions() postclose.BundleOptions {
	return postclose.BundleOptions{AllWatchlist: f.allWatchlist, FreshOnly: f.freshOnly, UpcomingDays: f.upcomingDays}
}

func newPostcloseCmd() *cobra.Command {
	var f postcloseFlags
	cmd := &cobra.Command{
		Use:   "postclose",
		Short: "Postclose cockpit — earnings, timeline, read-across, after-hours movers (no IBKR)",
		Long: `Postclose view data bundle for the Market Intel cockpit:
earnings quick read vs free yfinance EPS consensus (plus upcoming_earnings for
the next few trading days), structured event timeline, same-sector read-across
edges, and combined regular-session plus after-hours movers for watchlist ∪ a
built-in liquid set. A top-level calendar says whether today (ET) was a trading
day, so a brief built on a weekend or holiday does not report a stale close as
today's.

Prices describe the LAST COMPLETED regular session. regular_close / prev_close
come from official unadjusted daily bars; change_vs_prev_close_pct is close vs
previous close, intraday_open_to_close_pct is close vs the same day's open, and
after_hours_pct is the after-hours print vs the regular close.

One command for a full close brief:
  optix postclose --all-watchlist --with-pulse --with-sectors --fresh-only --format json

Agents read this at the 16:30 对账 / 收盘后 checkpoint. No IBKR and no Python
gRPC engine required (yfinance subprocess only; --render-charts additionally
uses the local Python's matplotlib).`,
		Example: `  optix postclose
  optix postclose --all-watchlist --format json
  optix postclose --fresh-only --format json
  optix postclose --all-watchlist --with-pulse --with-sectors --format json
  optix postclose --render-charts ./charts --format json`,
		RunE: func(_ *cobra.Command, _ []string) error {
			if err := f.normalize(); err != nil {
				return err
			}
			store, err := sqlite.New(dbPath)
			if err != nil {
				return cliExit(fmt.Errorf("open database: %w", err), exitSQLiteErr)
			}
			RegisterCleanup(store)
			defer store.Close()

			svc, err := postclose.NewDefaultService(pythonBin)
			if err != nil {
				return cliExit(fmt.Errorf("postclose service: %w", err), exitGenericErr)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			watchlist, _ := store.GetWatchlist(ctx)
			now := time.Now()

			// The bundle, the pulse and the sector card are independent yfinance
			// round trips; run them side by side so the aggregated brief costs
			// about as much wall-clock as the slowest one.
			var (
				wg         sync.WaitGroup
				out        postcloseOutput
				bundleErr  error
				pulseSnap  *marketdata.PulseSnapshot
				pulseErr   error
				sectorSnap marketdata.SectorSnapshot
			)
			wg.Add(1)
			go func() {
				defer wg.Done()
				out.BundleDTO, bundleErr = svc.BundleWith(ctx, watchlistSymbols(watchlist), f.bundleOptions())
			}()
			if f.withPulse {
				wg.Add(1)
				go func() {
					defer wg.Done()
					pulseSvc := marketdata.NewPulseService(marketdata.NewYFinanceRouter(pythonBin), store)
					pulseSnap, pulseErr = pulseSvc.Snapshot(ctx, marketdata.ViewPostclose, false)
				}()
			}
			if f.withSectors {
				wg.Add(1)
				go func() {
					defer wg.Done()
					// Completed-session mode: even when run mid-session the sector
					// card describes the same finished session as the quotes.
					sectorSnap = marketdata.FetchSectorSnapshot(ctx, pythonBin, now, marketdata.SectorsCompleted)
				}()
			}
			wg.Wait()
			if bundleErr != nil {
				return cliExit(fmt.Errorf("postclose: %w", bundleErr), exitGenericErr)
			}
			// Everything below runs after the goroutines finished: merging into
			// out.Warnings here (not inside them) keeps the writes race-free.
			if f.withSectors {
				out.Sectors = sectorSnap.Sectors
				if out.Sectors == nil {
					out.Sectors = []marketdata.SectorQuote{}
				}
				out.SectorsMissing = sectorSnap.Missing
				out.Warnings = append(out.Warnings, sectorSnap.Warnings...)
			}
			if f.withPulse {
				if pulseErr != nil || pulseSnap == nil {
					// Only a programming error reaches here (unknown view); keep
					// the rest of the brief and say what is missing.
					out.Warnings = append(out.Warnings, fmt.Sprintf("pulse: %v", pulseErr))
				} else {
					dto := intel.ToPulseDTO(pulseSnap, false, now)
					out.Pulse = &dto
					if w := pulseLiveWarning(now); w != "" {
						out.Warnings = append(out.Warnings, w)
					}
				}
			}
			if f.chartsDir != "" {
				charts := postclose.RenderCharts(ctx, pythonBin, f.chartsDir, out.Sectors, out.WatchlistQuotes)
				out.Charts = &charts
			}

			if strings.ToLower(f.format) == "json" {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(out)
			}
			renderPostclose(out, pulseSnap)
			return nil
		},
	}
	cmd.Flags().StringVar(&f.format, "format", "text", "Output format: text | json")
	cmd.Flags().BoolVar(&f.allWatchlist, "all-watchlist", false, "Add watchlist_quotes[]: every watchlist symbol with prev_close / regular_close / after_hours_price, explicit pct fields, vol_ratio and market/exchange/is_adr")
	cmd.Flags().BoolVar(&f.freshOnly, "fresh-only", false, "Drop stale earnings reports (older than 14 days) from earnings.reports and from the timeline built on them")
	cmd.Flags().IntVar(&f.upcomingDays, "upcoming-days", 0, fmt.Sprintf("upcoming_earnings window in trading days (default %d, max %d)", postclose.DefaultUpcomingDays, postclose.MaxUpcomingDays))
	cmd.Flags().BoolVar(&f.withPulse, "with-pulse", false, "Add pulse: the postclose-view market pulse (indices incl. IXIC, VIX, 10Y, DXY, WTI, gold)")
	cmd.Flags().BoolVar(&f.withSectors, "with-sectors", false, "Add sectors[]: the 11 SPDR sector ETFs, last completed session close and change vs previous close (failures in sectors_missing[])")
	cmd.Flags().StringVar(&f.chartsDir, "render-charts", "", "Write sectors_overview.png and watchlist_movers.png into this directory (local Python + matplotlib; implies --all-watchlist --with-sectors)")
	return cmd
}

func renderPostclose(b postcloseOutput, pulseSnap *marketdata.PulseSnapshot) {
	fmt.Println("═══ POSTCLOSE ═══")
	cal := b.Calendar
	if cal.IsTradingDay {
		fmt.Printf("交易日历: 今日(ET) %s 交易日%s · 最近收盘 %s · 下一交易日 %s\n",
			cal.TodayET, earlyCloseMark(cal), cal.LastTradingDay, cal.NextTradingDay)
	} else {
		holiday := ""
		if cal.HolidayName != nil {
			holiday = "（" + *cal.HolidayName + "）"
		}
		fmt.Printf("⚠ 今日(ET) %s 非交易日%s — 以下为 %s 收盘数据 · 下一交易日 %s\n",
			cal.TodayET, holiday, cal.LastTradingDay, cal.NextTradingDay)
	}

	if b.Pulse != nil && pulseSnap != nil {
		fmt.Println()
		renderPulseText(pulseSnap, false)
	}
	if b.Sectors != nil {
		fmt.Println()
		renderSectorsText(marketdata.SectorSnapshot{Sectors: b.Sectors, Missing: b.SectorsMissing})
	}

	fmt.Println("\n财报速递:")
	for _, r := range topReports(b.Earnings.Reports, 5) {
		fmt.Printf("  %-6s %-9s %s%s\n", r.Symbol, r.SurpriseLabel, r.EventTime.In(intel.NY()).Format("2006-01-02 15:04 ET"), staleMark(r.Stale))
	}
	if len(b.Earnings.Reports) == 0 {
		fmt.Println("  暂无近期财报行")
	}
	if b.Earnings.StaleDropped > 0 {
		fmt.Printf("  (--fresh-only 已剔除 %d 条 stale)\n", b.Earnings.StaleDropped)
	}
	fmt.Printf("\n即将财报 (%s):\n", b.Earnings.UpcomingWindow)
	for _, u := range b.Earnings.Upcoming {
		fmt.Printf("  %-6s %s %-10s T+%d%s\n", u.Symbol, u.EventDateET, u.Timing, u.TradingDaysAway, wlMark(u.Watchlist))
	}
	if len(b.Earnings.Upcoming) == 0 {
		fmt.Println("  窗口内无已排期财报")
	}

	fmt.Println("\n盘后异动:")
	for _, m := range topPostcloseMovers(b.Movers.Gainers, 5) {
		fmt.Printf("  ↑ %-6s 合并%+.2f%% 对前收%+.2f%% 盘后%+.2f%%%s\n", m.Symbol, m.CombinedPct, m.ChangeVsPrevClosePct, m.AfterHoursPct, wlMark(m.Watchlist))
	}
	for _, m := range topPostcloseMovers(b.Movers.Losers, 5) {
		fmt.Printf("  ↓ %-6s 合并%+.2f%% 对前收%+.2f%% 盘后%+.2f%%%s\n", m.Symbol, m.CombinedPct, m.ChangeVsPrevClosePct, m.AfterHoursPct, wlMark(m.Watchlist))
	}

	if b.WatchlistNote != "" {
		fmt.Printf("\n自选全量 (%d):\n", len(b.WatchlistQuotes))
		fmt.Printf("  %-6s %10s %10s %10s %9s %9s %9s %7s  %s\n", "代码", "前收", "收盘", "盘后价", "对前收%", "开→收%", "盘后%", "量比", "交易所")
		for _, q := range b.WatchlistQuotes {
			fmt.Printf("  %-6s %10.2f %10.2f %10s %+8.2f%% %9s %+8.2f%% %7s  %s%s\n",
				q.Symbol, q.PrevClose, q.RegularClose, optFloat(q.AfterHoursPrice, "%.2f"), q.ChangeVsPrevClosePct,
				optFloat(q.IntradayOpenToClosePct, "%+.2f%%"), q.AfterHoursPct, optFloat(q.VolRatio, "%.2fx"), q.Exchange, adrMark(q.IsADR))
		}
		if len(b.WatchlistMissing) > 0 {
			fmt.Printf("  缺数据: %s\n", strings.Join(b.WatchlistMissing, ", "))
		}
	}

	fmt.Printf("\nRead-across: %d edges\n", len(b.ReadAcross.Edges))
	for _, e := range topEdges(b.ReadAcross.Edges, 5) {
		fmt.Printf("  %s → %s · %s · strength %.0f%%\n", e.Driver, e.Peer, e.Direction, e.SignalStrength*100)
	}

	fmt.Printf("\n时间轴: %d events\n", len(b.Timeline.Events))

	if b.Charts != nil {
		fmt.Printf("\n图表输出 (%s):\n", b.Charts.OutputDir)
		for _, f := range b.Charts.Files {
			fmt.Printf("  %s\n", f)
		}
		for _, w := range b.Charts.Warnings {
			fmt.Printf("  ⚠ %s\n", w)
		}
	}
	for _, w := range b.Warnings {
		fmt.Printf("⚠ %s\n", w)
	}
}

// renderSectorsText prints the sector ETF card (shared by pulse and postclose).
func renderSectorsText(s marketdata.SectorSnapshot) {
	fmt.Println("行业 ETF (SPDR):")
	for _, q := range s.Sectors {
		fmt.Printf("  %-5s %-24s %9.2f %+7.2f%%   %-8s %s\n", q.Symbol, q.Name, q.Price, q.ChangePct, q.Basis, q.SessionDate)
	}
	for _, sym := range s.Missing {
		fmt.Printf("  %-5s %-24s %9s %8s   %-8s\n", sym, "", "—", "—", "missing")
	}
	for _, w := range s.Warnings {
		fmt.Printf("  ⚠ %s\n", w)
	}
}

func earlyCloseMark(cal intelshared.CalendarDTO) string {
	if cal.IsEarlyClose && cal.EarlyCloseET != nil {
		return "（半日，" + *cal.EarlyCloseET + " ET 收盘）"
	}
	return ""
}

func staleMark(stale bool) string {
	if stale {
		return " · stale"
	}
	return ""
}

func adrMark(isADR *bool) string {
	if isADR != nil && *isADR {
		return " · ADR*"
	}
	return ""
}

func optFloat(v *float64, format string) string {
	if v == nil {
		return "—"
	}
	return fmt.Sprintf(format, *v)
}

func topReports(in []postclose.EarningsReport, n int) []postclose.EarningsReport {
	if len(in) > n {
		return in[:n]
	}
	return in
}

func topPostcloseMovers(in []postclose.Mover, n int) []postclose.Mover {
	if len(in) > n {
		return in[:n]
	}
	return in
}

func topEdges(in []postclose.ReadAcrossEdge, n int) []postclose.ReadAcrossEdge {
	if len(in) > n {
		return in[:n]
	}
	return in
}
