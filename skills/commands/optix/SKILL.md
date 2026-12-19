---
name: optix
description: "Use when the user asks about US stock quotes, option chains, single-contract option quote validation, options strategies, Max Pain, watchlists, Optix dashboard summaries, IBKR positions, executions, trade journal review, portfolio concentration, Greeks, stress tests, risk exposure, market pulse, premarket/postclose/event-day/shock views, FOMC/CPI event analysis, macro-event sensitivity, regime triggers, shock fingerprints, or market liquidity state. Also use for Chinese requests about 美股行情、期权分析、单合约期权报价校验、自选股、持仓、成交记录、复盘、风险敞口、市场快照、盘前看盘、收盘后复盘、FOMC/CPI 事件日、突发冲击、流动性状态、隔夜行情。"
---

# Optix — 美股期权分析 / US Stock & Options Analysis

> ⚠️ **Read-only scope / 只读范围**: this skill only **reads** market data,
> account holdings and execution history from IBKR. It **cannot place, modify,
> replace or cancel orders** of any kind (market, limit, options) — all trading
> is done by the user in the IBKR client (TWS / Gateway). 本 skill 仅支持通过
> IBKR **读取**行情、账户持仓与成交记录，**不支持**下单、挂单、撤单等任何交易
> 操作，请用户自行在 IBKR 客户端（TWS / Gateway）中操作。

## Invoking

Every command is `bash bin/optix.sh <command> …` — `bin/optix.sh` is the entry
point bundled with this skill. The blocks below omit that prefix. Replace
`<SYMBOL>` with the ticker; `[…]` marks optional flags.

- Add `--format json` (`portfolio …`: `--json -`) whenever the output will be
  parsed. In JSON mode diagnostics go to stderr.
- The Python analysis engine starts and stops by itself (port 50053).
- **If any command reports a legacy-data warning: never work
  around it by deleting the database.** Stop and read `references/setup.md`
  (`data status`, explicit `data migrate`). Agents and schedulers should pass
  an absolute `--db` / `OPTIX_DB_PATH`.
- Detail files live in `references/` next to this file. **Read the one named in
  the table below before running that command group** — they hold the field
  meanings and caveats that are easy to get wrong.

| User asks about / 用户意图 (example phrasings) | Command | IBKR | Read first |
|---|---|---|---|
| 股价、行情、报价 / stock quote — "AAPL 现在多少钱?", "查一下特斯拉股价", "get me a quote for TSLA" | `quote` | optional¹ | — |
| 期权分析、策略推荐 / options analysis, strategy ideas — "分析一下 NVDA", "有什么期权机会?", "analyze AAPL" | `analyze` | optional¹ | — |
| 期权链 / option chain | `chain` | optional¹ | — (below) |
| 单合约报价校验 / validate one contract quote | `option-quote` | **required** | — (below) |
| Max Pain、指定到期日 — "GOOGL 5/22 的 max pain 是多少?", "本周五的 max pain", "max pain for AAPL this Friday", "用 yfinance 算 max pain" | `max-pain` | optional (`--source`) | — (below) |
| 看板、总览 / dashboard, overview — "看看大盘", "打开看板", "show dashboard", "how are my stocks doing?" | `dashboard` | optional¹ | — |
| 自选股、关注列表 / watchlist — "把 META 加入自选", "看看自选股", "删掉 COIN", "add to watchlist" | `watch …` | no | — |
| 账户持仓、P&L、市值 / positions, holdings — "看看我的持仓", "我现在持有什么", "盈亏怎么样", "show my positions", "what do I hold?" | `positions` | **required** | — (below) |
| 交易记录、近期成交 / recent executions — "最近的交易", "近 7 天成交记录", "show recent trades", "trade history" | `trades` | **required** | — (below) |
| 交易日记、复盘、长期成交记录 / journal, retrospective, long-term history — "复盘最近一周的交易", "我这个月的胜率", "show my journal", "trade retrospective" | `journal …` | sync only | `references/account.md` |
| 集中度、组合 Greeks、压力测试、风险敞口 / portfolio risk | `portfolio …` | **required** | `references/account.md` |
| 市场快照、盘前看盘、隔夜行情、多资产总览 / market pulse — "现在大盘怎么样?", "盘前看盘", "隔夜期货", "market pulse", "premarket snapshot", "overnight futures" | `pulse` | no | `references/market-intel.md` |
| 隔夜传导、跳空回补、盘前异动、情绪定位 / overnight chain, gap fill, premarket movers, sentiment positioning | `premarket` | no | `references/market-intel.md` |
| 收盘后复盘、财报速读、全自选收盘价 / postclose brief | `postclose` | no | `references/market-intel.md` |
| 事件日看盘、FOMC/CPI、利率路径、声明 diff、敏感度矩阵 / event-day view, rate-path repricing, statement diff, sensitivity matrix | `event` | no | `references/market-intel.md` |
| 突发冲击、regime 触发、冲击指纹、流动性状态 / shock view, regime trigger, shock fingerprints, liquidity state | `shock` | preferred | `references/market-intel.md` |
| 写剧本/复盘/对账、登记判断、检查点叙事、命中率 / judgment journal | `intel …` | no | `references/intel-journal.md` |
| 安装、数据库路径、迁移、IBKR 端口 / setup, storage | `data status` | no | `references/setup.md` |

¹ Falls back to delayed Yahoo Finance data when IBKR is unreachable, or is
connected but not answering requests (checked once on connect; a silent
Gateway costs about 5s before the fallback, a healthy one about 0.1s).

`pulse` / `premarket` / `postclose` / `event` / `intel` need neither IBKR nor the
Python engine.

## Quotes, analysis, watchlist

```
quote <SYMBOL> [--format json]
analyze <SYMBOL> [--weeks 4 --capital 100000 --risk conservative] [--format json]
analyze --watchlist [--capital 100000] [--format json]
analyze <SYMBOL> --with-oi [--expiry 2026-05-22]     # per-contract Open Interest → enables Max Pain
dashboard [--sort iv-rank --top 5 --capital 100000] [--format json]
watch list
watch add <SYMBOL> [<SYMBOL> …]
watch remove <SYMBOL>
```

- `analyze` = technicals + options + strategy recommendations; `dashboard` = all
  watchlist stocks with analysis.
- `analyze --with-oi` reads Open Interest from IBKR market-data ticks and needs
  a matching subscription (e.g. OPRA Top of Book). Its Max Pain line always
  shows the expiry used (e.g. `(expiry 2026-05-20)`), so the default-nearest
  pick is transparent; `--expiry YYYY-MM-DD` overrides it.
- A bad `--expiry` (here and in `max-pain`) prints a closest-first "Did you
  mean" list that can be copy-pasted.

## Option chain

```
chain <SYMBOL> [--expiry 2026-05-22] [--format json]
chain <SYMBOL> --expiry 2026-05-22 --right P --moneyness 10 --format json   # sell-put screening
chain <SYMBOL> --expiry 2026-05-22 --strikes 8 --format json                # N strikes each side
chain <SYMBOL> --expiry 2026-05-22 --all-strikes --format json              # full chain (rarely needed)
```

**The chain is trimmed by default** to strikes within ±15% of the underlying
price (a full chain is hundreds of far-from-the-money strikes per expiry).
**A strike outside the window is trimmed, not missing.** Check the JSON
(`strike_window`, `strikes_total` vs `strikes_returned`) before concluding a
strike "does not exist", and re-run with a wider `--moneyness` or
`--all-strikes`.

- Window: ONE of `--moneyness <pct>` (default 15), `--strikes <N>` (the N
  strikes at or below spot plus the N above), `--all-strikes`; combining them is
  an error. `--right P|C` keeps one side (the other is `[]`) and combines with
  any of them.
- JSON records what was done:
  - `strike_window`: `mode` (`moneyness`/`strikes`/`all`), `applied`, `spot`,
    `spot_basis` (`last`/`close`/`chain`), `pct` + `low` + `high` (moneyness) or
    `strikes_per_side` (strikes), `right` when one side was requested.
  - `strikes_total` / `strikes_returned`: distinct strikes before/after the
    window, summed at the top level and per expiration.
  - `warnings[]`. No underlying price → the window is **not applied**: every
    strike is returned, `applied` is false, `spot` is null (a window is never
    guessed). An expiry with no strike inside a moneyness window (very tight
    `--moneyness`, sparse chain, spot beyond the listed strikes) → the single
    strike nearest spot is kept for that expiry and a warning names it; that
    strike is **outside** `low`–`high`.
- The window is centred on the broker's quote: on IBKR the mark / latest price
  including extended hours (the previous close without a live subscription); on
  the Yahoo fallback the regular-market price. `spot_basis` is `last` for all
  of these.
- Trimming shortens the output only — the whole chain is still fetched. A
  window costs one extra quote fetched alongside it: about 5s on IBKR, about
  0.5s on Yahoo. `--all-strikes` needs no quote and skips it.

## Single-contract quote (IBKR only)

```
option-quote AAPL --expiry 2026-07-17 --right P --strike 290 --format json
```

For final candidate validation after free-source chain screening. JSON: bid,
ask, mid, mark, last, volume, open_interest, implied_volatility, Greeks when
IBKR supplies them, source, timestamp, market_data_type, warnings. With no
usable option price data it still emits structured JSON warnings and exits
non-zero. No Yahoo fallback: without TWS/Gateway it prints a clear error and
exits non-zero.

## Max Pain

```
max-pain GOOGL [--expiry 2026-05-22] [--source ibkr|yfinance|auto] [--format json]
```

Standalone Max Pain for one expiration (reuses the engine's `GetMaxPain` RPC).

- `--source` defaults to `auto`: IBKR first, then Yahoo Finance. `yfinance`
  needs no IBKR and no OPRA subscription (Open Interest comes inline; quotes are
  delayed and may differ slightly from IBKR's real-time chain).
- `--expiry` defaults to the broker's nearest expiration. A bad expiry gives the
  closest-first suggestion list; in JSON a structured `expiry_not_available`
  envelope with sorted `available` and `suggestion` fields.
- `max_pain_offset_pct` = `(max_pain − spot) / spot × 100`: positive = Max Pain
  above spot, negative = below — directional bias at a glance.
- Exit codes: `0` success · `1` generic error or bad flags · `2` broker
  unreachable · `3` SQLite error.

## Positions and recent executions (IBKR required)

```
positions [--type stk|opt] [--format json]
trades [--symbol <SYMBOL>] [--side BOT|SLD] [--since 2026-05-10] [--format json]
```

- Account data has no Yahoo fallback: without TWS/Gateway these print a clear
  error and exit non-zero.
- `positions`: stocks + options with P&L. Option mark prices need an OPRA
  market-data subscription; without it Mark / MktValue / UnrealPnL degrade to
  `—` (identity and cost columns still render).
- `trades` filters: `--symbol` by symbol, `--side BOT` only buys / `SLD` only
  sells, `--since` only on/after that date.
- `trades` covers only the last ~7 days (IBKR's `ReqExecutions` window); an
  older `--since` is clamped with a warning. For anything older or for
  retrospectives use `journal` (`references/account.md`).

## Market Intel — rules that are easy to get wrong

Full field reference: `references/market-intel.md`. Keep these in mind even for
a quick answer:

- **`pulse` / `postclose` carry a `calendar` block. Check
  `calendar.is_trading_day` before writing "today's close"** — on a weekend or
  holiday the data is the frozen `last_trading_day` session.
- **`postclose` quotes, movers and the sector card describe the last
  *completed* regular session** (`session_date`), even when run mid-session.
  The `--with-pulse` block is different: it is always the market *as of now*.
- **Four percent fields on three different bases** — `change_vs_prev_close_pct`
  (the headline day change), `intraday_open_to_close_pct`, `after_hours_pct`,
  `combined_pct`. Do not mix them.
- **Earnings revenue is in `revenue_currency`** — the issuer's reporting
  currency (TWD for TSM, KRW for SK hynix, CNY for BABA), not necessarily USD;
  `"unknown"` means do not assume dollars. **EPS has no currency label** and may
  be in the home currency for ADRs.
- In `pulse`, each asset carries a `basis` label (`delayed` / `approx` /
  `frozen`) and failed assets are listed in `missing[]` without failing the
  command. In `postclose`, an absent revenue figure or a null `regular_open`
  means "not available", never zero.
- `event` is **not trading-grade live Fed Funds futures pricing**: rows carry
  explicit source / basis / as_of, and warnings when degraded.
- One command for a full close brief (watchlist + indices + sectors + earnings):
  `postclose --all-watchlist --with-pulse --with-sectors --fresh-only --format json`
