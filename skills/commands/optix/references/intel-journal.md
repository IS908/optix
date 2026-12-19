# Market Intel — judgment journal (判断日记检查点工作流)

Commands are run as `bash bin/optix.sh <command> …` (prefix omitted below).

A closed judgment loop: at daily checkpoints an agent writes narrative prose and
registers **falsifiable directional judgments**; optix captures the registration
price, settles expired judgments against price history, and tracks hit-rate.

**No IBKR and no Python gRPC engine required**: `judge` uses the skill venv's
yfinance to capture the registration price; everything else is pure SQLite.

Triggers: 写剧本 / 复盘 / 对账、登记判断、检查点叙事、命中率, "write the playbook",
"register a judgment", "reconcile", "checkpoint narrative", "hit rate".

## Checkpoints (America/New_York)

| Checkpoint | ET | 含义 | Action |
|---|---|---|---|
| `script` | 08:00 | 剧本 | premarket playbook narrative |
| `first_check` | 10:30 | 首验 | first read of the open; register judgments |
| `set_tone` | 15:00 | 定调 | late-session tone; register / supersede judgments |
| `reconcile` | 16:30 | 对账 | settlement step — run `intel reconcile` |
| `interrupt` | ad-hoc | 突发 | unscheduled narrative on a shock |

## Fill-slot flow at each checkpoint

```
# 1. orient: where we are in the day + today's hit-rate so far
intel status --format json

# 2. read the market (zero IBKR/gRPC; delayed sources)
pulse --format json
premarket --format json

# 3. write the checkpoint narrative (append-only; body truncated to 8KB)
intel narrative --kind script --body "..." --format json

# 4. register a falsifiable judgment — optix captures the price
intel judge --asset SPX --direction up --threshold 0.5 --confidence 75 --expiry reconcile --rationale "..." --format json

# 5. at 16:30 (对账): settle every expired judgment against price history
intel reconcile --format json

# review a trading day's full timeline (narratives + judgments + reconciliation)
intel read --date 2026-06-12 --format json
```

## Judgment discipline (guards against unfalsifiable claims)

- `judge` requires a **structured, falsifiable assertion**:
  - `--asset` — a registered AssetRef such as SPX / ES / VIX;
  - `--direction` — `up|down|flat`;
  - `--threshold` — percent;
  - `--confidence` — 0–100;
  - `--expiry` — a checkpoint (`first_check|set_tone|reconcile`) that is
    **later than now** on the same trading day.

  Subjective color ("情绪谨慎") belongs in the narrative, never in a judgment.
- optix **captures the registration price** at `judge` time and **owns the
  verdict** at `reconcile`; the agent supplies neither. If the asset price
  cannot be captured, the judgment is **rejected and not written** (exit code 1)
  — never register a judgment that cannot be settled.
- To revise a call, register a new judgment with `--supersedes <judgment_id>`.
  Supersede **does not erase** the original: both stay in the append-only
  record; the superseded judgment is greyed in the panel and still counts toward
  the audit trail.
- M3 settles **same-day** expiries only. A judgment registered at `reconcile`
  has no later checkpoint to expire into and is rejected — 16:30 is the
  settlement step, not a registration step.

## Reading it back

The stored journal renders read-only at `http://127.0.0.1:8080/intel/`
(intraday 叙事流 panel) via `GET /api/intel/journal`. Writes go only through the
CLI; the server reads; cross-process concurrency uses SQLite WAL.
