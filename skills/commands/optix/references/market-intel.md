# Market Intel views — pulse, premarket, postclose, event, shock

Commands are run as `bash bin/optix.sh <command> …` (prefix omitted below).
`pulse`, `premarket`, `postclose` and `event` need **neither IBKR nor the Python
gRPC engine**: they use free delayed sources (yfinance, bundled in the skill
venv) plus local SQLite. `shock` is IBKR-preferred but runs without it.

Shared conventions:

- Each asset/row carries a `basis` label (`delayed` / `approx` / `frozen`).
- A failed asset is listed in `missing[]`; it does not fail the command.
  Degraded data is flagged in `warnings[]`.
- Absent or `null` means "not available", never zero.

| Checkpoint (ET) | Read |
|---|---|
| 08:00 剧本 | `pulse --format json` (multi-asset board) + `premarket --format json` (four-card read) |
| 16:30 对账 / 收盘后 | `postclose --format json` |
| Scheduled FOMC / CPI | `event --format json` (interpretation layer) + `pulse --view event --format json` (board) |
| Abnormal cross-asset move | `shock --format json` (trigger / fingerprint / liquidity) + `pulse --view shock --format json` (board) |

## pulse — market snapshot (市场快照 / 盘前看盘)

Multi-asset snapshot: indices, futures proxies, FX, yields, vol family.

```
pulse [--view premarket|intraday|postclose|event|shock] [--with-sparkline] [--with-sectors] --format json
```

- **View**: defaults to clock inference (premarket / intraday / postclose,
  America/New_York). Off-hours (隔夜 / 周末 / NYSE 假日) map to `postclose` —
  the last session's frozen snapshot, using a built-in NYSE 2026–2028 calendar.
  `event` and `shock` are reached only with an explicit `--view`.
- **Exit codes**: `0` success, even with warnings · `1` with `--strict` when
  there is no data · `3` SQLite error.
- **Assets**: the cash-session views (`intraday` / `postclose`) carry the three
  headline indices `SPX`, `DJI` and `IXIC` (Nasdaq Composite; `NDX` is the
  Nasdaq-100). Every view carries `GOLD` (`GC=F` front-month future,
  basis-labeled). The `premarket` view is futures-based and has no `IXIC`: pass
  `--view postclose` when the cash indices are needed before the open.
- **`change` / `change_pct`** are measured against the previous **official
  regular-session close**, not the previous day's last after-hours print.
- **`calendar`** (always present, top level): `today_et`, `is_trading_day`,
  `is_early_close`, `early_close_et`, `holiday_name`, `last_trading_day`,
  `next_trading_day`.
  - **Check `is_trading_day` before writing "today's close"**: on a weekend or
    holiday the snapshot is the frozen `last_trading_day` session.
  - `holiday_name` is also set on early-close days (e.g. "Christmas Eve") while
    `is_trading_day` stays true — decide whether the market opened from
    `is_trading_day`, not from `holiday_name`.
  - `last_trading_day` is the most recent session whose regular close has
    already happened: today once the bell has rung, otherwise the previous
    trading day.
- **`--with-sectors`** adds `sectors[]`: the 11 SPDR sector ETFs (XLK XLY XLC
  XLE XLF XLI XLV XLP XLU XLRE XLB) with `price`, `prev_close`, `change_pct`,
  `session_date` and `basis` (`frozen` = that session's close, `delayed` = the
  session is still open). A sector that fails to fetch is listed in `missing[]`.

The same phase clock and pulse contract power the embedded Market Intel cockpit:
launch `optix-server` and open `http://127.0.0.1:8080/intel/` for the Pulse bar
plus the phase-following view. Its intraday movers / sector-heatmap cards are
real IBKR-preferred data (#184), not a placeholder, alongside the M4–M7
premarket / postclose / event / shock cards. It ships inside the server binary —
no separate build.

## premarket — four cards (盘前四卡 / M4)

```
premarket [--format json]
```

Pure-compute cards: overnight transmission chain; implied open plus historical
SPX gap-fill statistics (distributions cached in local SQLite); premarket movers
plus volume ratio; sentiment positioning (Put/Call + VIX term premium).

Read it at the 08:00 剧本 checkpoint before writing the playbook narrative.

## postclose — four cards (收盘后四卡 / M5)

```
postclose [--format json]
postclose --all-watchlist --with-pulse --with-sectors --fresh-only --format json   # full close brief
postclose --render-charts /abs/path/charts --format json                           # optional PNGs
```

Pure-compute cards: earnings quick read vs the free yfinance EPS consensus;
structured postclose timeline; same-sector read-across edges (embedded sector
map); combined regular-session plus after-hours movers.

**Which session.** Quotes, movers and the sector card describe the **last
completed regular session** (`session_date`; compare with
`calendar.last_trading_day`). Run mid-session, the bundle still reports the
previous finished session, sector card included.

**Where closes come from.** Official unadjusted daily bars.

- `basis: "approx"` plus a warning = the degraded case where closes had to be
  derived from 5m bars.
- If only the 5m fetch fails, official closes are still returned and just
  `after_hours_price` is null.
- With `--all-watchlist`, either source failing is also reported in the
  top-level `warnings[]`.
- Within 15 minutes of the bell a top-level warning notes that the daily close
  may not include the closing auction yet; the 16:30 checkpoint is unaffected.

**Percent fields — four different bases, do not mix them:**

| Field | Meaning |
|---|---|
| `change_vs_prev_close_pct` | regular close vs the **previous** regular close — the headline day change (`regular_pct` is the same number under its legacy name) |
| `intraday_open_to_close_pct` | regular close vs the same day's regular open |
| `after_hours_pct` | after-hours price vs the regular close |
| `combined_pct` | after-hours price vs the previous regular close (movers are ranked by this) |

**Flags and fields:**

- `--all-watchlist` → `watchlist_quotes[]`: **every** watchlist symbol (movers
  keep only the top / bottom 8). Fields: `prev_close`, `regular_open`,
  `regular_close`, `after_hours_price`, the pct fields above, `volume`,
  `vol_ratio`, `name` / `market` / `exchange` / `country` / `is_adr`.
  - `after_hours_price` is null when there is no after-hours bar;
    `regular_open` is null (never 0) when the source has no open.
  - `vol_ratio` is vs the mean of the prior 20 sessions; null with fewer than 20.
  - `is_adr` is a **heuristic** (US-listed equity, non-US issuer country,
    non-USD reporting currency) — yfinance has no authoritative ADR flag; null
    means undecidable.
  - Symbols without data go to `watchlist_missing[]`.
- `--fresh-only` drops `stale: true` earnings (older than 14 days) from
  `earnings.reports`, and therefore from the `timeline` events built on them;
  `earnings.stale_dropped` says how many.
- `earnings.upcoming_earnings[]` (always present): scheduled reports in the next
  5 trading days for watchlist ∪ the curated set, with `timing`
  (premarket / postmarket / unknown) and `trading_days_away` (0 = later today;
  an event dated on a weekend or holiday counts as the next trading day).
  `--upcoming-days N` changes the window; it accepts 0–20 and anything else is
  an error.
- `revenue_estimate` / `revenue_reported` are best-effort and usually absent:
  yfinance only has a revenue consensus for the *next* report, and reported
  revenue only after its quarterly income statement catches up.
  **They are in `revenue_currency` — the issuer's reporting currency (TWD for
  TSM, KRW for SK hynix, CNY for BABA), not necessarily USD.** Always quote the
  currency; `"unknown"` means Yahoo did not say, so do not assume dollars.
- `eps_estimate` / `eps_reported` carry **no currency label**: Yahoo does not
  state one and it varies by issuer (some ADRs report per-share figures in the
  home currency). Do not write an ADR's EPS as dollars. `surprise_label` and
  `eps_surprise_pct` are ratios and safe to quote either way.
- `--with-pulse` → `pulse` (the postclose-view pulse, same schema as
  `pulse --view postclose --format json`). **This block is always the market as
  of now**, not the last completed session: run mid-session it shows live index
  levels next to the previous session's closes, and a top-level warning says so.
  Inside it, `basis: "frozen"` on an index is assigned by the postclose view and
  `as_of` is the fetch time — neither proves the market has closed. Decide from
  `calendar` (`today_et` vs `last_trading_day`) and that warning.
- `--with-sectors` → `sectors[]` (same row shape as pulse's `sectors[]`, but
  always the last completed session) plus `sectors_missing[]` for ETFs that
  could not be priced.
- `--render-charts <dir>` (implies `--all-watchlist --with-sectors`; needs the
  local Python's matplotlib) writes `sectors_overview.png` and
  `watchlist_movers.png` and reports them under `charts.files` as absolute
  paths. Each chart is captioned with the session its own data describes.
  Rendering problems are `charts.warnings`, never a command failure.
  **Pass an absolute directory**: the wrapper runs from the optix runtime
  directory, so a relative path lands inside the runtime, not in your working
  directory.
- `calendar` is always present at the top level (same shape as in `pulse`).

Read `postclose --format json` at the 16:30 对账 / 收盘后 checkpoint. It
complements `intel reconcile`: `postclose` supplies structured market facts; the
agent writes narrative and judgments through `optix intel` (`narrative` /
`judge`), reads them with `intel read`, and settles them with `intel reconcile`
(see `references/intel-journal.md`).

## event — four cards (事件日四卡 / M6)

```
event [--format json]
```

Pure-compute cards: rate / yield proxy repricing; deterministic FOMC statement
wording diff; historical FOMC / CPI event-day patterns; a signed cross-asset
sensitivity matrix.

Sources: yfinance for market rows, plus Fed.gov FOMC calendar / statement and
BLS CPI schedule fetchers with a local deterministic fallback. Each row carries
explicit source / basis / as_of, and warnings when degraded. **It is not
trading-grade live Fed Funds futures pricing.**

## shock — four cards (突发冲击四卡 / M7)

```
shock [--format json]
```

Pure-compute cards: regime trigger scoring; supply / demand / liquidity / policy
shock fingerprints; local historical analog matching; ETF liquidity state.

**IBKR-preferred by contract** for realtime L1, bid/ask spread, market depth,
tick-by-tick, and option IV / Greeks / OI / volume. v1 overlays broker-backed
ETF top-of-book bid/ask data when IBKR is available and stays runnable without
IBKR through the yfinance quote fallback. Follow-up patches added an IBKR SMART
market-depth adapter for core ETFs and option-stress metrics from
broker / yfinance option chains. Missing subscriptions or source failures still
degrade explicitly with warnings.
