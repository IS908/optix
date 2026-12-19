# Account data — trade journal and portfolio risk

Commands are run as `bash bin/optix.sh <command> …` (prefix omitted below).
`positions` and `trades` are documented in `SKILL.md`.

## Trade journal (交易日记 / 复盘)

Persists IBKR executions to a local SQLite database, working around IBKR's
7-day history limit. Every journal command supports `--format json`.

**Decision flow:**

1. Run `journal status --format json` first when the user asks for a
   retrospective or for older trade history. It is always offline-safe (no
   IBKR) and tells you whether a sync is needed.
2. If the journal is stale and IBKR is available, run
   `journal sync --format json` (requires IBKR) so the latest executions are
   captured.
3. Then `journal review` for summary metrics, `journal trips` for round-trip
   P&L, `journal list` for the persisted executions.

```
journal status --format json                                   # does NOT require IBKR
journal sync --format json                                     # pull recent executions (requires IBKR)
journal list --symbol AAPL --since 2026-05-01 --format json
journal list --type opt --side SLD --limit 50 --no-sync --format json
journal trips --status closed --format json                    # round-trip P&L
journal trips --symbol AAPL --since 2026-05-01 --until 2026-05-31 --no-sync --format json
journal review --since 2026-05-01 [--until 2026-05-31] [--no-sync] --format json   # retrospective summary
```

- `journal list`, `journal trips` and `journal review` auto-sync best-effort
  with IBKR before reading SQLite. Pass `--no-sync` to skip that round-trip and
  read SQLite only — when IBKR is unavailable but SQLite already has data, or
  right after a sync. `journal status` has no `--no-sync` flag.
- Exit codes: `0` success · `1` generic error · `2` IBKR unreachable · `3`
  SQLite error.

## Portfolio risk (持仓风险 / 组合 Greeks)

Account-level risk views across all holdings. **Requires IBKR** — there is no
Yahoo Finance fallback. `--json <file>` writes JSON to a file, `--json -` to
stdout.

### Concentration (集中度：单名 / 板块权重 + 阈值旗标)

```
portfolio concentration --net-liq-usd <NLV> [--json /tmp/conc.json | --json -]
portfolio concentration --net-liq-usd <NLV> --net-liq-sgd <NLV_SGD> --fx-usd-sgd <FX>
portfolio concentration --threshold-warn 8 --threshold-red 18 --top-n 15
```

Per-underlying and per-sector weights, Top-N, HHI diversification bucket, and
threshold flags (default 10% yellow, 20% red). Non-USD holdings and closed-out
residuals are excluded with a warning. `--sectors-file` overrides the
ticker-to-sector map; `--portfolio-config` overrides the risk YAML config.

### Greeks (组合 Δ / Γ / Vega / Θ 聚合)

```
portfolio greeks --by underlying --net-liq-usd <NLV>
portfolio greeks --by sector [--json /tmp/greeks.json | --json -]
portfolio greeks --risk-free-rate 0.043 --sectors-file configs/sectors.json
```

- Net Δ = delta-adjusted shares; Dollar Δ = USD exposure per +1% spot;
  Vega (/1%) and Θ/day are in USD.
- IV comes from the option chain and falls back to inverting the mark. Legs
  with no resolvable IV are skipped and listed.
- Needs the Python analysis engine (auto-started by the skill).
- `--portfolio-config` can supply the default risk-free rate and sector map.

### Stress test (场景压力测试)

```
portfolio stress --net-liq-usd <NLV>
portfolio stress --portfolio-config configs/portfolio.yaml [--json /tmp/stress.json | --json -]
portfolio stress --risk-free-rate 0.043 --sectors-file configs/sectors.json
```

Scenario P&L using the same Greeks snapshot as `portfolio greeks`. Default
scenarios are config-driven: SPY −3 / −5 / −10%, IV +5 points, QQQ −5%, and a
tech-correlated SPY/IV shock. Text output shows total P&L, % NLV, and the worst
position per scenario; JSON is stable for cron / agent consumers.
