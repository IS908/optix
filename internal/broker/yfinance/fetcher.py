#!/usr/bin/env python3
"""Yahoo Finance data fetcher — called by Go broker via subprocess.

Usage:
    python fetcher.py quote AAPL
    python fetcher.py bars AAPL 1d 365
    python fetcher.py option_chain AAPL [YYYYMMDD]
    python fetcher.py earnings_dates AAPL,NVDA [LIMIT]
    python fetcher.py daily_bars AAPL,NVDA [PERIOD]
    python fetcher.py symbol_meta AAPL,NVDA

Outputs JSON to stdout. Errors go to stderr with non-zero exit code.
"""

import json
import math
import sys
from datetime import datetime, timedelta, timezone


def _safe_float(v) -> float:
    """Coerce to finite float; treat None/NaN/inf as 0.0."""
    try:
        f = float(v) if v is not None else 0.0
    except (TypeError, ValueError):
        return 0.0
    if not math.isfinite(f):
        return 0.0
    return f


def _safe_int(v) -> int:
    """Coerce to int; treat None/NaN/inf/non-numeric as 0. yfinance sometimes
    returns NaN for volume/openInterest on illiquid contracts."""
    return int(_safe_float(v))


def _optional_float(v):
    """Coerce finite numeric values; preserve missing/NaN as None."""
    try:
        f = float(v) if v is not None else None
    except (TypeError, ValueError):
        return None
    if f is None or not math.isfinite(f):
        return None
    return f


def _ensure_yfinance():
    try:
        import yfinance  # noqa: F401
    except ImportError:
        import subprocess
        subprocess.check_call(
            [sys.executable, "-m", "pip", "install", "--quiet", "yfinance"],
            stdout=sys.stderr,
        )


def fetch_quote(symbol: str) -> dict:
    import yfinance as yf

    ticker = yf.Ticker(symbol)
    info = ticker.info

    # yfinance info dict keys vary; use .get() with defaults
    last = info.get("currentPrice") or info.get("regularMarketPrice") or 0.0
    prev_close = info.get("previousClose") or info.get("regularMarketPreviousClose") or 0.0
    change = last - prev_close if last and prev_close else 0.0
    change_pct = (change / prev_close * 100) if prev_close else 0.0

    return {
        "symbol": symbol,
        "last": float(last),
        "bid": float(info.get("bid", 0) or 0),
        "ask": float(info.get("ask", 0) or 0),
        "volume": int(info.get("volume", 0) or 0),
        "change": round(change, 4),
        "changePct": round(change_pct, 4),
        "high": float(info.get("dayHigh", 0) or 0),
        "low": float(info.get("dayLow", 0) or 0),
        "open": float(info.get("open") or info.get("regularMarketOpen", 0) or 0),
        "close": float(prev_close),
        "high52w": float(info.get("fiftyTwoWeekHigh", 0) or 0),
        "low52w": float(info.get("fiftyTwoWeekLow", 0) or 0),
        "avgVolume": float(info.get("averageVolume", 0) or 0),
        "timestamp": datetime.now(timezone.utc).isoformat(),
    }


def fetch_bars(symbol: str, timeframe: str, days: int) -> list:
    import yfinance as yf

    # Map timeframe to yfinance interval
    interval_map = {
        "1 day": "1d",
        "1d": "1d",
        "1 hour": "1h",
        "1h": "1h",
        "5 mins": "5m",
        "5m": "5m",
        "1 min": "1m",
        "1m": "1m",
    }
    interval = interval_map.get(timeframe, "1d")

    # yfinance period based on days. days<=1 must map to "1d" (not fall into
    # the 5d bucket) so a sub-day intraday lookback (e.g. optix's 8h movers
    # window, #191) doesn't over-request history for 5m/1m bars, which
    # yfinance caps at ~60 days and silently returns empty past that.
    if days <= 1:
        period = "1d"
    elif days <= 5:
        period = "5d"
    elif days <= 30:
        period = "1mo"
    elif days <= 90:
        period = "3mo"
    elif days <= 180:
        period = "6mo"
    elif days <= 365:
        period = "1y"
    else:
        period = "2y"

    ticker = yf.Ticker(symbol)
    df = ticker.history(period=period, interval=interval)

    if df.empty:
        return []

    bars = []
    for ts, row in df.iterrows():
        bars.append({
            "timestamp": ts.isoformat(),
            "open": round(float(row["Open"]), 4),
            "high": round(float(row["High"]), 4),
            "low": round(float(row["Low"]), 4),
            "close": round(float(row["Close"]), 4),
            "volume": _safe_int(row["Volume"]),
        })
    return bars


def fetch_option_chain(symbol: str, expiration: str = "") -> dict:
    """Fetch option chain for `symbol`.

    expiration: optional YYYYMMDD. If empty, returns the nearest expiry.
    Returns a dict matching model.OptionChain shape:
      {
        "underlying": "GOOGL",
        "expirations": [
          {
            "expiration": "20260522",
            "calls": [{"strike": ..., "bid": ..., "ask": ..., "last": ..., "volume": ..., "openInterest": ..., "iv": ...}],
            "puts":  [...],
          },
          ...
        ]
      }

    When expiration is specified but not in yfinance's available list, returns
    all available expirations as empty-contract entries (Go side will detect
    the missing requested expiry and produce ErrExpiryNotAvailable).
    """
    import yfinance as yf

    ticker = yf.Ticker(symbol)
    avail = list(ticker.options or [])  # yfinance returns YYYY-MM-DD strings
    if not avail:
        return {"underlying": symbol, "expirations": []}

    if expiration:
        # Caller passes YYYYMMDD; convert to YYYY-MM-DD for yfinance lookup.
        target = f"{expiration[:4]}-{expiration[4:6]}-{expiration[6:]}"
        if target not in avail:
            # Return the full available list so Go side can build
            # ErrExpiryNotAvailable. Expirations are emitted in YYYYMMDD.
            return {
                "underlying": symbol,
                "expirations": [
                    {"expiration": e.replace("-", ""), "calls": [], "puts": []}
                    for e in avail
                ],
            }
        targets = [target]
    else:
        # Without a request, surface nearest only (parity with IBKR's default).
        targets = [avail[0]]

    def row(r):
        return {
            "strike":       _safe_float(r.get("strike")),
            "bid":          _safe_float(r.get("bid")),
            "ask":          _safe_float(r.get("ask")),
            "last":         _safe_float(r.get("lastPrice")),
            "volume":       _safe_int(r.get("volume")),
            "openInterest": _safe_int(r.get("openInterest")),
            "iv":           _safe_float(r.get("impliedVolatility")),
        }

    expirations_out = []
    for tgt in targets:
        oc = ticker.option_chain(tgt)
        expirations_out.append({
            "expiration": tgt.replace("-", ""),
            "calls": [row(c) for c in oc.calls.to_dict("records")],
            "puts":  [row(p) for p in oc.puts.to_dict("records")],
        })

    return {"underlying": symbol, "expirations": expirations_out}


def _official_previous_close(fi) -> float:
    """Previous REGULAR-session close for change/change_pct.

    yfinance's fast_info.previous_close is built from 1h pre/post bars, so for
    anything that trades outside the regular session (stocks, ETFs, futures) it
    is the prior day's last extended-hours print, not the official close — the
    resulting change_pct disagrees with every exchange/vendor figure (#222:
    XLK showed +3.23% against an official +1.69%). regular_market_previous_close
    comes from daily bars and is the conventional reference; fall back to the
    extended-hours value only when the official one is unavailable.
    """
    try:
        prev = _safe_float(getattr(fi, "regular_market_previous_close", None))
    except Exception:
        prev = 0.0
    if prev > 0:
        return prev
    try:
        return _safe_float(getattr(fi, "previous_close", None))
    except Exception:
        return 0.0


def fetch_batch_quotes(symbols: list) -> dict:
    """One process, N symbols. Failures are ABSENT from the result (not errors),
    matching the Go side's missing-not-error contract."""
    import yfinance as yf
    out = {}
    for sym in symbols:
        try:
            fi = yf.Ticker(sym).fast_info
            price = _safe_float(getattr(fi, "last_price", None))
            prev = _official_previous_close(fi)
            if price <= 0:
                continue
            change = price - prev if prev > 0 else 0.0
            change_pct = (change / prev * 100.0) if prev > 0 else 0.0
            out[sym] = {"price": round(price, 4), "change": round(change, 4), "change_pct": round(change_pct, 4)}
        except Exception:
            continue
    return out


def fetch_batch_bars(symbols: list, interval: str, period: str) -> dict:
    """Multi-symbol intraday bars via one yf.download call.
    Returns {sym: [{ts, open, high, low, close, volume}, ...]}; failed symbols absent."""
    import yfinance as yf
    import pandas as pd
    df = yf.download(
        " ".join(symbols), interval=interval, period=period,
        group_by="ticker", progress=False, prepost=True, threads=True,
    )
    out = {}
    for sym in symbols:
        try:
            # Branch on the actual DataFrame shape, NOT symbol count: modern
            # yfinance builds MultiIndex (ticker, field) columns even for a
            # single symbol, so an arity-based branch silently yields zero
            # rows on the one-symbol path (the Go Bars() sparkline refill).
            sub = df[sym] if isinstance(df.columns, pd.MultiIndex) else df
            rows = []
            for ts, r in sub.iterrows():
                close = _safe_float(r.get("Close"))
                if close <= 0:
                    continue
                rows.append({
                    "ts": ts.isoformat(),
                    "open": _safe_float(r.get("Open")),
                    "high": _safe_float(r.get("High")),
                    "low": _safe_float(r.get("Low")),
                    "close": close,
                    "volume": _safe_int(r.get("Volume")),
                })
            if rows:
                out[sym] = rows
        except Exception:
            continue
    return out


def fetch_daily_bars(symbols: list, period: str = "3mo") -> dict:
    """Official (unadjusted) daily bars via one yf.download call.

    Returns {sym: [{date, open, high, low, close, volume}, ...]} oldest first;
    failed symbols are absent. auto_adjust=False on purpose: the change a
    reader expects is against the UNADJUSTED previous close (what exchanges
    and quote vendors print), not a dividend-adjusted series.
    """
    import yfinance as yf
    import pandas as pd
    df = yf.download(
        " ".join(symbols), interval="1d", period=period,
        group_by="ticker", progress=False, auto_adjust=False, threads=True,
    )
    out = {}
    for sym in symbols:
        try:
            sub = df[sym] if isinstance(df.columns, pd.MultiIndex) else df
            rows = []
            for ts, r in sub.iterrows():
                close = _safe_float(r.get("Close"))
                if close <= 0:
                    continue
                rows.append({
                    "date": ts.strftime("%Y-%m-%d"),
                    "open": _safe_float(r.get("Open")),
                    "high": _safe_float(r.get("High")),
                    "low": _safe_float(r.get("Low")),
                    "close": close,
                    "volume": _safe_int(r.get("Volume")),
                })
            if rows:
                out[sym] = rows
        except Exception:
            continue
    return out


def _symbol_meta(sym: str) -> dict:
    import yfinance as yf
    info = yf.Ticker(sym).info or {}

    def text(key):
        v = info.get(key)
        return v.strip() if isinstance(v, str) and v.strip() else None

    return {
        "symbol": sym,
        "name": text("longName") or text("shortName"),
        "quote_type": text("quoteType"),
        "market": text("market"),
        "exchange": text("fullExchangeName") or text("exchange"),
        "country": text("country"),
        "currency": text("currency"),
        "financial_currency": text("financialCurrency"),
    }


def fetch_symbol_meta(symbols: list) -> dict:
    """Listing metadata (name / exchange / market / issuer country) per symbol.

    Failed symbols are absent. Static-ish data, fetched concurrently because
    each Ticker.info is its own HTTP round trip.
    """
    from concurrent.futures import ThreadPoolExecutor

    def one(sym):
        try:
            return sym, _symbol_meta(sym)
        except Exception:
            return sym, None

    out = {}
    with ThreadPoolExecutor(max_workers=8) as pool:
        for sym, meta in pool.map(one, symbols):
            if meta and any(v for k, v in meta.items() if k != "symbol"):
                out[sym] = meta
    return out


# Only rows inside this window around "now" get the (extra HTTP) revenue
# lookups; older history rows are never shown by the postclose view.
_REVENUE_LOOKUP_WINDOW = timedelta(days=45)
_REVENUE_ROW_LABELS = ("Total Revenue", "Operating Revenue")


def _calendar_revenue_estimate(ticker):
    """(earnings_date, revenue_average) for the NEXT scheduled report, or None."""
    try:
        cal = ticker.calendar or {}
    except Exception:
        return None
    dates = cal.get("Earnings Date") or []
    avg = _optional_float(cal.get("Revenue Average"))
    if not dates or avg is None:
        return None
    return dates[0], avg


def _reported_revenues(ticker):
    """[(period_end_date, revenue), ...] newest first from the quarterly income
    statement, or [] when unavailable."""
    try:
        stmt = ticker.quarterly_income_stmt
    except Exception:
        return []
    if stmt is None or getattr(stmt, "empty", True):
        return []
    for label in _REVENUE_ROW_LABELS:
        if label in stmt.index:
            out = []
            for period_end, value in stmt.loc[label].items():
                rev = _optional_float(value)
                if rev is not None:
                    out.append((period_end.date(), rev))
            return sorted(out, reverse=True)
    return []


def _attach_revenue(ticker, rows: list, event_dates: list, now) -> None:
    """Best-effort revenue_estimate (upcoming) / revenue_reported (reported).

    yfinance exposes a revenue consensus only for the NEXT report and reported
    revenue only through the income statement, so a reported row never gets a
    revenue_estimate and an upcoming row never gets a revenue_reported. Each
    lookup is skipped unless a row inside the window needs it. Every attached
    figure also gets revenue_currency (the issuer's reporting currency).
    """
    upcoming = [i for i, r in enumerate(rows)
                if r["eps_reported"] is None and now <= event_dates[i] <= now + _REVENUE_LOOKUP_WINDOW]
    reported = [i for i, r in enumerate(rows)
                if r["eps_reported"] is not None and now - _REVENUE_LOOKUP_WINDOW <= event_dates[i] <= now]
    attached = []
    if upcoming:
        est = _calendar_revenue_estimate(ticker)
        if est is not None:
            cal_date, avg = est
            for i in upcoming:
                # The calendar date and the earnings_dates row describe the same
                # report when they are within a few days of each other.
                if abs((event_dates[i].date() - cal_date).days) <= 3:
                    rows[i]["revenue_estimate"] = avg
                    attached.append(i)
    if reported:
        revenues = _reported_revenues(ticker)
        for i in reported:
            event_day = event_dates[i].date()
            for period_end, rev in revenues:
                # The fiscal quarter a report covers ended shortly before it:
                # newest period end before the event, at most ~100 days back
                # (older means the statement has not caught up yet).
                gap = (event_day - period_end).days
                if 0 < gap <= 100:
                    rows[i]["revenue_reported"] = rev
                    attached.append(i)
                    break
    if attached:
        # Revenue is in the issuer's REPORTING currency (TWD for TSM, KRW for SK
        # hynix, CNY for BABA), not necessarily the USD the share price is
        # quoted in. Label it, or a reader takes 1.7e12 TWD for dollars. None =
        # Yahoo did not say; the Go side then labels it "unknown", never USD.
        # (EPS has no currency label from Yahoo and varies by issuer.)
        currency = _financial_currency(ticker)
        for i in attached:
            rows[i]["revenue_currency"] = currency


def _financial_currency(ticker):
    try:
        value = (ticker.info or {}).get("financialCurrency")
    except Exception:
        return None
    return value.strip().upper() if isinstance(value, str) and value.strip() else None


def fetch_earnings_dates(symbols: list, limit: int = 12) -> dict:
    """Fetch yfinance earnings-date rows for symbols.

    Returns {sym: [{symbol,event_time,timing,eps_estimate,eps_reported,
    eps_surprise_pct,revenue_estimate,revenue_reported,revenue_currency}, ...]}.
    Missing/unavailable symbols return an empty list. Revenue fields are
    best-effort (see _attach_revenue) and null when yfinance has no figure.
    """
    import yfinance as yf

    now = datetime.now(timezone.utc)
    out = {}
    for sym in symbols:
        rows = []
        try:
            ticker = yf.Ticker(sym)
            df = ticker.get_earnings_dates(limit=limit)
            if df is not None and not df.empty:
                event_dates = []
                for ts, r in df.iterrows():
                    event_dt = ts.to_pydatetime().astimezone(timezone.utc)
                    hour = ts.to_pydatetime().hour
                    timing = "postmarket" if hour >= 16 else "premarket" if hour < 9 else "unknown"
                    event_dates.append(event_dt)
                    rows.append({
                        "symbol": sym,
                        "event_time": event_dt.isoformat(),
                        "timing": timing,
                        "eps_estimate": _optional_float(r.get("EPS Estimate")),
                        "eps_reported": _optional_float(r.get("Reported EPS")),
                        "eps_surprise_pct": _optional_float(r.get("Surprise(%)")),
                        "revenue_estimate": None,
                        "revenue_reported": None,
                        "revenue_currency": None,
                    })
                try:
                    _attach_revenue(ticker, rows, event_dates, now)
                except Exception:
                    pass  # revenue is an enrichment; never lose the EPS rows over it
        except Exception:
            rows = []
        out[sym] = rows
    return out


def main():
    if len(sys.argv) < 3:
        print("Usage: fetcher.py <quote|bars|option_chain|batch_quotes|batch_bars|daily_bars|symbol_meta|earnings_dates> <SYMBOL[,SYMBOL...]> [args...]", file=sys.stderr)
        sys.exit(1)

    _ensure_yfinance()

    command = sys.argv[1]
    symbol = sys.argv[2].upper()

    try:
        if command == "quote":
            result = fetch_quote(symbol)
        elif command == "bars":
            timeframe = sys.argv[3] if len(sys.argv) > 3 else "1d"
            days = int(sys.argv[4]) if len(sys.argv) > 4 else 365
            result = fetch_bars(symbol, timeframe, days)
        elif command == "option_chain":
            expiration = sys.argv[3] if len(sys.argv) > 3 else ""
            result = fetch_option_chain(symbol, expiration)
        elif command == "batch_quotes":
            # argv[2] = comma-joined Yahoo symbols (upper-cased by the shared path)
            result = fetch_batch_quotes([s for s in symbol.split(",") if s])
        elif command == "batch_bars":
            interval = sys.argv[3] if len(sys.argv) > 3 else "5m"
            period = sys.argv[4] if len(sys.argv) > 4 else "1d"
            result = fetch_batch_bars([s for s in symbol.split(",") if s], interval, period)
        elif command == "daily_bars":
            period = sys.argv[3] if len(sys.argv) > 3 else "3mo"
            result = fetch_daily_bars([s for s in symbol.split(",") if s], period)
        elif command == "symbol_meta":
            result = fetch_symbol_meta([s for s in symbol.split(",") if s])
        elif command == "earnings_dates":
            limit = int(sys.argv[3]) if len(sys.argv) > 3 else 12
            result = fetch_earnings_dates([s for s in symbol.split(",") if s], limit)
        else:
            print(f"Unknown command: {command}", file=sys.stderr)
            sys.exit(1)

        json.dump(result, sys.stdout)
    except Exception as e:
        print(f"Error fetching {command} for {symbol}: {e}", file=sys.stderr)
        sys.exit(1)


if __name__ == "__main__":
    main()
