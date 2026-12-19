# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

Optix is a **US stock & options strategy analysis tool** that helps identify sell-side opportunities for upcoming expirations. It combines real-time market data from Interactive Brokers (IBKR) with quantitative analysis powered by a Python gRPC engine.

**Architecture**: Hybrid Go + Python system
- **Go backend**: CLI tools, web server, IBKR integration, SQLite caching, gRPC orchestration
- **Python engine**: Technical analysis, options pricing (Black-Scholes), Greeks calculations, strategy recommendations

**Data flow**: IBKR TWS/Gateway → Go broker client → SQLite cache → Web UI or CLI → Python analysis engine (via gRPC) → Results

## Essential Commands

### First-Time Setup
```bash
# 1. Install Python dependencies (REQUIRED before first run)
python3 -m venv python/.venv  # requires Python 3.11+
python/.venv/bin/pip install -e python/

# 2. Build Go binaries
make build
```

### Running the Application

**Start the web UI** (recommended for most users):
```bash
# Start backend server (default: http://127.0.0.1:8080)
./bin/optix-server --web-addr 127.0.0.1:8080

# OR use make
make run-server
```

**Start Python analysis engine** (required for analysis features):
```bash
# Terminal 1: Python gRPC server
make py-server

# OR directly
python/.venv/bin/python -m optix_engine.grpc_server.server --addr=localhost:50052
```

**CLI usage examples**:
```bash
# Get stock quote
go run ./cmd/optix-cli quote AAPL

# View option chain
go run ./cmd/optix-cli chain AAPL --expiry 2024-03-15

# Run full analysis
go run ./cmd/optix-cli analyze TSLA

# Launch dashboard
go run ./cmd/optix-cli dashboard

# Manage watchlist
go run ./cmd/optix-cli watch add NVDA
go run ./cmd/optix-cli watch list
```

### Development

**Run tests**:
```bash
# Go unit tests
go test ./...

# Python unit tests
python/.venv/bin/python -m pytest python/tests/ -v

# Integration tests (starts Python server, runs Go tests, stops server)
make test-integration

# Single test
go test -v -run TestAnalysisClient ./internal/analysis/
```

**Regenerate protobuf code** (after editing `.proto` files):
```bash
make proto
# OR
./scripts/proto-gen.sh
```

**Clean build artifacts**:
```bash
make clean  # Removes bin/ and data/optix.db
```

### IBKR Configuration

- Default connection: `127.0.0.1:4001` (IB Gateway live)
- `--ib-port` accepts aliases: `gateway` (4001), `tws` (7496), or a numeric port
- Override host with `--ib-host`
- Paper trading ports: `7497` (TWS) or `4002` (Gateway)

## Code Architecture

### Go Structure (`internal/`)

**`broker/`**: Abstraction layer for market data sources
- `broker.go`: Interface definition (`Connect`, `GetQuote`, `GetHistoricalBars`, `GetOptionChain`)
- `ibkr/`: Interactive Brokers implementation using `github.com/scmhub/ibapi`

**`analysis/`**: gRPC client to Python engine
- `client.go`: Go wrapper for `AnalysisService` (PriceOption, GetMaxPain, AnalyzeStock, BatchQuickAnalysis)
- Integration tests require Python server running

**`marketdata/`**: Multi-asset market snapshot layer (indices/futures/yields/vol/FX)
- Business-ID `AssetRef` + `Source`/`Router` abstraction routes by `AssetClass` to pluggable sources (currently all via yfinance; zero IBKR dependency)
- `PulseService` with 60s in-memory TTL + SQLite `market_pulse_bars` two-tier cache (migration 005, 2-day rolling prune)
- `earnings.go`, `option_chain.go`, `raw_bars.go`, `daily_bars.go`: yfinance subprocess helpers for Market Intel views (earnings dates incl. best-effort revenue, Put/Call ratios, raw-ticker pre/post bars, official unadjusted daily bars + listing metadata)
- `sectors.go`: the 11 SPDR sector ETF card priced from official daily bars with a `missing[]` degrade — `SectorsLatest` for `pulse --with-sectors` (live bar while the session is open), `SectorsCompleted` for `postclose --with-sectors` (last finished session only)
- **Close/pct rule (#222)**: anything presented as a close or a change-vs-previous-close should come from daily bars (`RawDailyBars`) or `regular_market_previous_close` — not from 5m bars (Yahoo labels bars by start time, so the 16:00 bar is after-hours) and not from `fast_info.previous_close` (an extended-hours print). `postclose`, `pulse` and the sector card follow it; `premarket/movers.go` (`priorRegularCloseBefore`) still derives the prior close from 5m bars and has not been migrated

**`intel/`**: Market Intel scheduling plane (pure functions, zero LLM; zero-IBKR itself, but `handlers.go` wires in the IBKR-preferred `intraday` and `shockintel` planes below — so the *handlers* package as a whole is not IBKR-free, only its own phase/journal logic is)
- `phase.go`: four-phase market clock `PhaseAt`/`NextTransition`/`ViewFor` (premarket/intraday/postclose/closed)
- `calendar.go`: thin wrappers over the NYSE calendar in `intelshared` plus `CalendarDTO`/`CalendarAt` (the `calendar` block in pulse/postclose JSON)
- `checkpoints.go`/`journal.go`/`scorer.go`: judgment-journal domain — daily checkpoint schedule (剧本/首验/定调/对账), `IntelJournal` service (narrative + falsifiable-judgment writes via CLI, price capture, reconciliation, hit-rate), append-only over migration 006 tables
- `handlers.go`: `GET /api/intel/state` (phase + next transition), `/api/intel/pulse` (same **schema** as `optix pulse --format json`, but auto-view inference is **asymmetric**: HTTP auto-promotes to `event`/`shock` via `resolveAutoView` on FOMC/CPI days and shock regimes; the CLI never returns `event`/`shock` from `view_inferred=true` and requires `--view event|shock` to reach those views. So a snapshot's `view` field is not portable across the two surfaces when `view_inferred=true`. See `internal/intel/view_resolver.go` and cross-referenced comments in `cli/pulse.go` / `intel/handlers.go` `handlePulse`.), `/api/intel/journal` (read-only journal snapshot for the SPA narrative panel), `/api/intel/intraday/{movers,sector-heatmap}` (IBKR-preferred intraday cards — see `intraday/` below), `/api/intel/premarket/{overnight,gaps,movers,sentiment}` (M4 premarket cards), `/api/intel/postclose/{earnings,timeline,read-across,movers}` (M5 postclose cards), `/api/intel/event/{rates,diff,patterns,sensitivity}` (M6 event cards), and `/api/intel/shock/{regime,fingerprint,analogs,liquidity}` (M7 shock cards)

**`intraday/`**: Market Intel intraday analysis plane (pure compute over a broker-sourced snapshot; **IBKR-preferred**, not zero-IBKR — `NewIBKRPreferredSource` connects to IBKR when reachable and falls back to yfinance otherwise)
- `adapter.go`: `BrokerSource`/`BrokerConnector` — connects per-call, normalizes source name and bar-volume units
- `service.go`: `Service.Movers`/`SectorHeatmap` — per-symbol pct-from-open + volume ranking, sector aggregation; both cards share one (quotes, bars) snapshot cached for `SnapshotTTL` (25s default, added v0.15.1) so the two independently-polled SPA cards reuse a single broker round trip instead of two
- `dto.go`: `MoversDTO`/`SectorHeatmapDTO` wire types
- `universe.go`: watchlist ∪ curated liquid symbol universe

**`intelshared/`**: Small helpers shared across the Market Intel planes (`intel`, `intraday`, `premarket`, `postclose`, `eventintel`, `shockintel`)
- `helpers.go`: `NY()` America/New_York `*time.Location`, `NormalizeSymbol()` ticker canonicalization
- `calendar.go`: built-in NYSE 2026-2028 holiday/early-close table (with names), `IsTradingDay`/`SessionClose`/`LastCompletedSession`/`NextTradingDay`/`TradingDaysAhead`, and `CalendarAt` → `CalendarDTO`

**`premarket/`**: Market Intel premarket analysis plane (pure compute, zero IBKR/gRPC)
- `overnight.go`: descriptive overnight transmission chain (N225→TSMC→SX5E→ES)
- `gaps.go`: SPX implied open + historical gap-fill distribution (migration 007 cache, lazy TTL)
- `movers.go`: watchlist ∪ curated liquid tickers, premarket move and volume-ratio ranking
- `sentiment.go`: Put/Call + VIX3M/VIX term premium, degraded regime label
- `service.go`: `PremarketService` bundle and per-card failure isolation for CLI/HTTP

**`postclose/`**: Market Intel postclose analysis plane (pure compute, zero IBKR/gRPC)
- `earnings.go`: yfinance earnings dates filtered into EPS surprise reports (free/degraded consensus)
- `movers.go`: last-completed-session quotes — official daily closes (`prev_close`/`regular_close`, `change_vs_prev_close_pct`, `intraday_open_to_close_pct`, `vol_ratio`) plus the after-hours price from 5m prepost bars; 5m-derived `approx` fallback when daily bars are missing
- `charts.go` + embedded `render_charts.py`: best-effort `--render-charts` PNGs via the local Python's matplotlib
- `read_across.go`: same-sector read-across edges via the embedded sector map
- `timeline.go`: deterministic structured postclose event timeline
- `service.go`: `PostcloseService` bundle (`BundleWith`: `--all-watchlist` → `watchlist_quotes[]`, `--fresh-only`, `upcoming_earnings[]`, top-level `calendar`) and per-card failure isolation for CLI/HTTP

**`eventintel/`**: Market Intel event-day analysis plane (pure compute, zero IBKR/gRPC)
- `rates.go`: US2Y/US10Y/DXY/GOLD/SPX/NDX/VIX pre-event baseline vs current quote repricing
- `diff.go`: deterministic FOMC statement sentence diff plus hawkish/dovish keyword scoring
- `patterns.go`: built-in FOMC/CPI calendar windows with T-1/T/T+1 historical pattern aggregation
- `sensitivity.go`: signed risk-on/rates-up/dollar-up sensitivity matrix from event-window returns
- `source.go`/`service.go`: yfinance adapter plus Fed.gov FOMC and BLS CPI official-source fetchers with local fixture fallback; degraded sources return warnings with non-nil DTO slices

**`shockintel/`**: Market Intel shock analysis plane (pure compute, IBKR-preferred by contract)
- `regime.go`: VIX-sigma plus cross-asset/liquidity confirmation into normal/watch/shock/critical trigger state
- `fingerprint.go`: supply/demand/liquidity/policy shock fingerprint scoring
- `analogs.go`: local historical shock-template similarity matching
- `liquidity.go`: ETF spread/depth liquidity state for SPY/QQQ/IWM/TLT/HYG/LQD
- `source.go`/`service.go`: broker-backed top-of-book quote adapter overlays IBKR/Yahoo ETF bid/ask data on yfinance macro sensors; IBKR SMART depth and broker/yfinance option-chain stress metrics populate where available, with explicit warnings when sources degrade

**`scanjournal/`**: Sell-put scan journal — falsifiable scan → outcome closed loop (v0.15.0), backing `optix scan-journal register|reconcile|stats`
- `register.go`: atomic batch registration of scan candidates, deterministic `candidate_id` (`{date}:{symbol}:{expiry}:{strike}`)
- `reconcile.go`: settles expired candidates (hit = expiry close > strike, P&L = bid − max(0, strike − close)); 7-calendar-day grace window before a still-unpriceable candidate is voided
- `stats.go`: score-tercile/rank/DTE banded hit-rate statistics
- Write path is CLI-only (M3 guardrail — see `docs/superpowers/specs/2026-07-29-sellput-scan-journal-design.md`); schema is migration 008 (`scan_candidates`/`scan_reconciliations`, append-only)

**`datastore/sqlite/`**: SQLite persistence layer
- Caches stock quotes, option chains, analysis results, watchlists
- Schema in `migrations/001_initial.sql`
- Uses WAL mode for concurrent reads

**`webui/`**: Lightweight HTML/Go template server
- `server.go`: HTTP handlers for dashboard, watchlist, analyze pages
- `static/templates/`: HTML templates with Tailwind CSS (dual-zone layout: ticker + analysis)
- `cache.go`: In-memory result caching with freshness tracking
- `live.go`: Live refresh logic (`?refresh=true` bypasses cache, hits IBKR+Python)
- `quotes.go`: Lightweight `/api/quotes` and `/api/quote/{symbol}` endpoints with TTL cache (10s)

**`server/`**: gRPC server exposing market data to external clients
- `grpc.go`: Server setup
- `marketdata_svc.go`: Implements `MarketDataService` proto

**`web/`** (repo root, not under `internal/`): Market Intel SPA (Vite + React + TS + Tailwind)
- `go:embed all:dist` into `optix-server`, served at `/intel/`; a committed placeholder `dist/index.html` keeps pure-Go builds working without node
- `make web` / `make build-full` build the SPA; build artifacts (`dist/assets`, `node_modules`) are gitignored

**`cli/`**: Cobra command definitions
- `root.go`: Shared flags (`--db`, `--ib-host`, `--ib-port`)
- `server.go`: Web UI launch command (also wires the `/api/intel/*` handlers + `/intel/` SPA)
- `quote.go`, `chain.go`, `option_quote.go`, `analyze.go`, `dashboard.go`, `watch.go`, `positions.go`, `trades.go`, `journal.go`, `scan_journal.go`, `maxpain.go`, `portfolio.go`, `greeks.go`, `stress.go`, `stress_beta.go`, `pulse.go`, `intel.go`, `premarket.go`, `postclose.go`, `event.go`, `shock.go`: CLI subcommands
- `chain_window.go`: `optix chain` strike trimming (default ±15% of spot; `--moneyness` / `--strikes` / `--all-strikes` / `--right`). It lives at the CLI layer on purpose — `broker.GetOptionChain` keeps returning full chains for its other callers (portfolio Greeks, shock stress metrics, the gRPC market-data service)

### Python Structure (`python/src/optix_engine/`)

**`grpc_server/`**: gRPC service implementation
- `server.py`: Entry point, starts gRPC server on `localhost:50052`
- `analysis_servicer.py`: Implements `AnalysisService` RPCs

**`options/`**: Options pricing and Greeks
- Black-Scholes model, implied volatility calculations

**`technical/`**: Technical analysis indicators
- Custom implementations (SMA, EMA, RSI, MACD, Bollinger Bands, ATR) to avoid `pandas-ta` numba incompatibility with Python >= 3.13

**`strategy/`**: Strategy recommendation logic
- Evaluates covered calls, cash-secured puts, credit spreads based on technical signals, IV rank, support/resistance

**`sentiment/`**: Sentiment analysis (future expansion)

**`report/`**: Report generation utilities

### Protobuf Definitions (`proto/optix/`)

- **`marketdata/v1/`**: Shared types (OptionChain, Greeks, OHLCV bars)
- **`analysis/v1/`**: Analysis service contract (PriceOption, GetMaxPain, AnalyzeStock, RecommendStrategies)

Generated Go code: `gen/go/optix/{marketdata,analysis}/v1/`
Generated Python code: `python/src/optix_engine/gen/optix/{marketdata,analysis}/v1/`

## Important Patterns

### Three-Tier Refresh Model (Web UI)

The web UI uses a dual-zone layout (upper ticker zone + lower analysis zone) with three data tiers:

1. **Ticker zone** (`/api/quotes`, `/api/quote/{symbol}`): Lightweight broker-only quotes with 10s TTL cache. Polled every 30s by frontend JS. Response time: <1ms (cached) / ~4ms (cold).
2. **Cached analysis** (default): Serves dashboard and analyze pages from SQLite cache.
3. **Live refresh** (`?refresh=true`): Full broker + Python pipeline, updates cache.

During **extended hours** (pre-market/post-market), the ticker zone shows real-time prices, but strategy calculations use the previous close for reliability (adaptive strategy mode).

Check `internal/webui/quotes.go` for ticker data, `live.go` for full analysis orchestration.

### Integration Testing

Integration tests (`-tags=integration`) **require the Python gRPC server running**. The `make test-integration` target handles this automatically:

```go
// +build integration

func TestAnalysisClient(t *testing.T) {
    client, _ := analysis.NewClient("localhost:50052")
    // ...
}
```

Run manually:
```bash
# Terminal 1
make py-server

# Terminal 2
go test -tags=integration -v ./internal/analysis/
```

### Python Virtualenv Path

All Python commands **must** use `python/.venv/bin/python` or activate the venv. The Makefile hardcodes this via `PYTHON := python/.venv/bin/python`.

### Database Location

Database priority: `--db` → `OPTIX_DB_PATH` → YAML `database.path` → platform user data directory (macOS Application Support, Linux/XDG data home). Legacy runtime/CWD databases block silent default selection. Use `optix data status` and explicit `data migrate`; see `docs/storage-and-upgrades.md`. Tests must use isolated `--db` paths.

### Agent Skill Install Pattern

`skills/commands/optix/install.sh` installs the canonical skill at `~/.agents/skills/optix/`.
Default installs prepare independent versioned runtimes under `.runtimes/` and atomically switch `.runtime`.
Each runtime owns its Python venv. Explicit `--dev` links a built source checkout; `--rollback` selects the previous compatible standalone runtime.
Persistent databases live outside runtime directories. Old data and incompatible rollback targets are guarded; consult `docs/storage-and-upgrades.md` before changing installation behavior.
The wrapper resolves `$OPTIX_HOME` → `<skill>/.runtime` → `command -v optix`.

The skill text is split to keep the always-loaded part small: `SKILL.md` is the core (routing table, everyday commands, and the rules that are easy to get wrong), and `references/*.md` hold per-topic detail the agent reads on demand (`market-intel.md`, `intel-journal.md`, `account.md`, `setup.md`). `install.sh` and `scripts/build-release.sh` ship `references/` alongside `SKILL.md` and refuse a bundle where `SKILL.md` points to a missing file. A caveat that must hold even when the agent skips the reference file belongs in `SKILL.md`.

When changing skill behavior, edit `skills/commands/optix/SKILL.md` (core descriptor) or the matching `references/*.md`, and `optix.sh` (orchestration: Python server lifecycle, IBKR probe, port resolution). The skill wrapper itself (`skill-wrapper.sh`) should rarely change — it's just a thin redirector.

## Common Gotchas

- **Python module not found**: Run `python/.venv/bin/pip install -e python/` to install `optix-engine` package
- **Integration tests fail**: Ensure Python server is running on `localhost:50052`
- **IBKR connection errors**: Verify TWS/Gateway is running and API connections are enabled in settings
- **IBKR connected but silent**: IB Gateway can accept the socket and finish the API handshake while answering no request (seen around its nightly reset). `FallbackBroker.Connect` probes the primary once (`broker.ReadinessProber`, one contract lookup, 5s) and falls back to Yahoo when it stays silent; direct `ibkr.New` users (`option-quote`, `max-pain --source ibkr`) are not probed. The single-reply waits in `internal/broker/ibkr` — contract lookup, option parameters, historical bars (all through `awaitReply`) and ping — give up with `broker.ErrUnresponsive` after 10s (30s for historical bars). The three `awaitReply` requests and the probe also register for strict error routing (`registerStrictError`), so an IB rejection such as 200 for an unknown symbol ends the wait as that error instead of being dropped, and they stop with `errConnectionLost` when the session closes. A new single-reply request should go through `awaitReply`; any other new wait needs its own timer — the CLI passes `context.Background()`, so `ctx.Done()` alone never fires — and a decision on strict vs tolerant routing (#226)
- **Protobuf changes not reflected**: Run `make proto` to regenerate Go/Python code
- **Port aliases**: `--ib-port=gateway` (4001, default), `--ib-port=tws` (7496), or use numeric port directly (e.g., `--ib-port=7497` for paper TWS)
- **Web UI shows stale data**: Use `?refresh=true` to bypass cache, or check `last_refreshed_at` timestamps in SQLite

## Dependencies

**Go** (go.mod):
- `github.com/scmhub/ibapi` – Interactive Brokers API client
- `github.com/spf13/cobra` – CLI framework
- `google.golang.org/grpc` – gRPC client
- `modernc.org/sqlite` – Pure-Go SQLite driver

**Python** (pyproject.toml):
- `grpcio` + `grpcio-tools` – gRPC server and protobuf codegen
- `numpy`, `scipy`, `pandas` – Numerical analysis
- `matplotlib` – Plotting (future feature)
- Dev: `pytest`, `ruff`, `mypy`, `py_vollib`

## Entry Points

- `cmd/optix-cli/main.go` – Full CLI with subcommands
- `cmd/optix-server/main.go` – Shortcut binary (defaults to `server` subcommand)
- `cmd/ibtest/main.go` – IBKR connection testing utility
- `python/src/optix_engine/grpc_server/server.py` – Python gRPC analysis engine
