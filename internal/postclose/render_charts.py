#!/usr/bin/env python3
"""Lightweight postclose chart renderer — called by Go via subprocess.

Usage:
    python render_charts.py <output_dir>   (JSON payload on stdin)

Payload:
    {"sectors_session": "YYYY-MM-DD", "watchlist_session": "YYYY-MM-DD",
     "sectors":   [{"symbol", "name", "change_pct"}, ...],
     "watchlist": [{"symbol", "change_pct"}, ...]}

Each chart is captioned with ITS OWN session label: the two series are fetched
separately and must not be assumed to describe the same day.

Writes sectors_overview.png / watchlist_movers.png (each only when its series
is non-empty) and prints {"files": [...], "warnings": [...]} to stdout.
Exit code 3 means matplotlib is not installed; the Go side degrades to a
warning. No network access, no data fetching: it only draws what it is given.
"""

import json
import os
import sys

# Diverging job (which side of the previous close): two opposite hues around a
# neutral zero baseline. Text stays in ink colors, never the data color.
UP = "#257de0"
DOWN = "#ec4647"
INK = "#191919"
INK_SECONDARY = "#666666"
GRID = "#e7e7e7"
BASELINE = "#c2c2c2"
SURFACE = "#ffffff"


def _draw(plt, rows, title, subtitle, path):
    """Horizontal diverging bars, largest gain on top, one value label per bar."""
    rows = sorted(rows, key=lambda r: r["value"])  # barh draws bottom-up
    labels = [r["label"] for r in rows]
    values = [r["value"] for r in rows]
    lo, hi = min(min(values), 0.0), max(max(values), 0.0)
    span = max(hi - lo, 0.5)

    height = max(2.6, 0.42 * len(rows) + 1.5)
    fig, ax = plt.subplots(figsize=(8, height), dpi=150)
    fig.patch.set_facecolor(SURFACE)
    ax.set_facecolor(SURFACE)
    ax.barh(labels, values, height=0.5, color=[UP if v >= 0 else DOWN for v in values], zorder=2)
    ax.axvline(0, color=BASELINE, linewidth=1, zorder=3)

    pad = span * 0.012
    for i, v in enumerate(values):
        ax.text(v + (pad if v >= 0 else -pad), i, f"{v:+.2f}%", va="center",
                ha="left" if v >= 0 else "right", color=INK, fontsize=9, zorder=4)

    # The axis spans the data (always including zero) plus room for the value
    # label on each side that has bars; an all-up day does not waste half the
    # plot on an empty negative side.
    label_room, edge = span * 0.16, span * 0.03
    ax.set_xlim(lo - (label_room if lo < 0 else edge), hi + (label_room if hi > 0 else edge))
    ax.xaxis.set_major_formatter(lambda v, _pos: f"{v:+.1f}%" if v else "0%")
    ax.grid(axis="x", color=GRID, linewidth=0.8, zorder=0)
    ax.tick_params(axis="x", colors=INK_SECONDARY, labelsize=8, length=0)
    ax.tick_params(axis="y", colors=INK, labelsize=9, length=0)
    for side in ("top", "right", "left", "bottom"):
        ax.spines[side].set_visible(False)

    # Title block is placed in inches from the top so it keeps the same spacing
    # whether the chart has 3 bars or 30.
    fig.text(0.02, 1 - 0.14 / height, title, ha="left", va="top", color=INK, fontsize=12, fontweight="bold")
    fig.text(0.02, 1 - 0.42 / height, subtitle, ha="left", va="top", color=INK_SECONDARY, fontsize=9)
    fig.tight_layout(rect=(0, 0, 1, 1 - 0.68 / height))
    fig.savefig(path, facecolor=SURFACE)
    plt.close(fig)


def _rows(items, label_of):
    out = []
    for it in items or []:
        try:
            value = float(it["change_pct"])
        except (KeyError, TypeError, ValueError):
            continue
        if value != value or value in (float("inf"), float("-inf")):
            continue
        out.append({"label": label_of(it), "value": value})
    return out


def main():
    if len(sys.argv) < 2:
        print("Usage: render_charts.py <output_dir>  (JSON payload on stdin)", file=sys.stderr)
        sys.exit(1)
    try:
        import matplotlib
        matplotlib.use("Agg")
        import matplotlib.pyplot as plt
    except ImportError:
        print("matplotlib is not installed in this Python environment", file=sys.stderr)
        sys.exit(3)

    out_dir = os.path.abspath(sys.argv[1])
    payload = json.load(sys.stdin)
    os.makedirs(out_dir, exist_ok=True)
    def subtitle(key):
        session = payload.get(key) or "session date unknown"
        return f"Regular-session close vs previous close, {session} · yfinance daily bars"

    charts = [
        ("sectors_overview.png", "US sectors (SPDR sector ETFs)", subtitle("sectors_session"),
         _rows(payload.get("sectors"), lambda it: f'{it.get("name") or it["symbol"]} ({it["symbol"]})')),
        ("watchlist_movers.png", "Watchlist movers", subtitle("watchlist_session"),
         _rows(payload.get("watchlist"), lambda it: it["symbol"])),
    ]
    files, warnings = [], []
    for name, title, sub, rows in charts:
        if not rows:
            warnings.append(f"{name}: no data to plot, skipped")
            continue
        path = os.path.join(out_dir, name)
        try:
            _draw(plt, rows, title, sub, path)
            files.append(path)
        except Exception as e:  # one bad chart must not lose the other
            warnings.append(f"{name}: {e}")
    json.dump({"files": files, "warnings": warnings}, sys.stdout)


if __name__ == "__main__":
    main()
