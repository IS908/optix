# Setup, storage and IBKR connection

Commands are run as `bash bin/optix.sh <command> …`.

## Runtime resolution

`bin/optix.sh` is a thin entry point bundled with the skill. It resolves the
runtime (Go binary + Python engine) in this order:

1. `$OPTIX_HOME` — developer override; points to a source checkout.
2. `<skill_dir>/.runtime/` — release-mode install, populated by `install.sh`.
3. `optix` on `$PATH` — system install, e.g. via Homebrew.

## Storage and installation (v0.16+)

- Default installs use independent versioned runtimes; linking a source
  checkout requires `install.sh --dev`. Persistent data lives outside the
  runtime.
- Database priority: `--db` > `OPTIX_DB_PATH` > YAML `database.path` > platform
  user data directory. Use absolute overrides for agents and schedulers.
- `data status` diagnoses version, mode, runtime, database path and retained
  legacy data.
- If legacy data is detected: stop writers, then explicitly run
  `data migrate --from /old.db --to /new.db`, and verify the records before
  selecting the new path. Migration never changes configuration and never
  removes the old database.
- **Never work around a legacy-data warning by deleting the database.**
- Upgrades and rollback retain external data. `install.sh --rollback` only
  supports compatible standalone runtimes.

## IBKR connection

- IBKR TWS/Gateway is **optional** for `quote` / `analyze` / `dashboard` /
  `chain`: they fall back to delayed Yahoo Finance data when it is unreachable —
  or connected but silent: IB Gateway can accept connections while answering no
  request (seen around its nightly reset). A readiness probe on connect catches
  that after about 5s; stderr then says "connected but did not answer a
  readiness probe". A Gateway that goes silent mid-command makes each pending
  request fail with "connected but did not answer …" after its own window
  (10s; 30s for historical bars; a quote can take 15s) — there is no switch to
  Yahoo mid-command, and `analyze --watchlist` stops at the first such symbol.
  An unknown symbol is a different case: IB rejects it with error 200, which
  `chain` reports at once and `quote` / `analyze` after their 5s wait for a
  live quote.
- `positions`, `trades` and `option-quote` **require IBKR**: account data and
  single-contract quotes have no Yahoo fallback; the commands print a clear
  error and exit non-zero when TWS/Gateway is not running. `portfolio …` and
  `journal sync` require it too.
- Override the connection with `OPTIX_IB_HOST` and `OPTIX_IB_PORT`:
  `4001` live Gateway (default) · `4002` paper Gateway · `7496` live TWS ·
  `7497` paper TWS.
- The connection pool (8 slots, ClientIDs 30–37) is managed automatically; a
  TWS restart is handled gracefully.
- The Python gRPC analysis engine auto-starts and stops on port 50053.
