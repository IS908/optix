"""#222: official previous close, daily bars, symbol meta, revenue enrichment,
and the postclose chart renderer. All yfinance access is faked — no network."""
import importlib.util
import json
import subprocess
import sys
import types
from pathlib import Path

import pandas as pd
import pytest

REPO = Path(__file__).resolve().parents[2]
FETCHER = REPO / "internal" / "broker" / "yfinance" / "fetcher.py"
RENDERER = REPO / "internal" / "postclose" / "render_charts.py"


def load_fetcher():
    spec = importlib.util.spec_from_file_location("optix_yfinance_fetcher_222", FETCHER)
    module = importlib.util.module_from_spec(spec)
    assert spec.loader is not None
    spec.loader.exec_module(module)
    return module


def fake_yf(monkeypatch, **attrs):
    monkeypatch.setitem(sys.modules, "yfinance", types.SimpleNamespace(**attrs))


# ---- batch_quotes: change is measured against the OFFICIAL previous close ----

def test_batch_quotes_uses_regular_market_previous_close(monkeypatch):
    fetcher = load_fetcher()
    # MU on 2026-12-18: fast_info.previous_close is the prior day's last
    # after-hours print (793.31); the official previous close is 859.81.
    fi = types.SimpleNamespace(last_price=806.37, previous_close=793.309,
                               regular_market_previous_close=859.81)
    fake_yf(monkeypatch, Ticker=lambda sym: types.SimpleNamespace(fast_info=fi))

    out = fetcher.fetch_batch_quotes(["MU"])

    assert out["MU"]["price"] == 806.37
    assert out["MU"]["change"] == pytest.approx(-53.44, abs=1e-4)
    assert out["MU"]["change_pct"] == pytest.approx(-6.2153, abs=1e-4)


def test_batch_quotes_falls_back_to_previous_close(monkeypatch):
    fetcher = load_fetcher()

    class NoRegular:
        last_price = 110.0
        previous_close = 100.0

        @property
        def regular_market_previous_close(self):
            raise KeyError("no daily history")

    fake_yf(monkeypatch, Ticker=lambda sym: types.SimpleNamespace(fast_info=NoRegular()))
    assert fetcher.fetch_batch_quotes(["X"])["X"]["change_pct"] == pytest.approx(10.0)

    nan_regular = types.SimpleNamespace(last_price=110.0, previous_close=100.0,
                                        regular_market_previous_close=float("nan"))
    fake_yf(monkeypatch, Ticker=lambda sym: types.SimpleNamespace(fast_info=nan_regular))
    assert fetcher.fetch_batch_quotes(["X"])["X"]["change_pct"] == pytest.approx(10.0)


# ---- daily_bars -------------------------------------------------------------

def _daily_frame(symbols):
    idx = pd.DatetimeIndex(["2026-12-17", "2026-12-18"], name="Date")
    cols = pd.MultiIndex.from_product([symbols, ["Open", "High", "Low", "Close", "Volume"]])
    rows = [[816.65, 877.0, 811.67, 859.81, 52451600] * len(symbols),
            [797.88, 812.74, 764.38, 806.37, 69951600] * len(symbols)]
    return pd.DataFrame(rows, index=idx, columns=cols)


def test_daily_bars_requests_unadjusted_daily_series(monkeypatch):
    fetcher = load_fetcher()
    captured = {}

    def download(tickers, **kwargs):
        captured["tickers"] = tickers
        captured.update(kwargs)
        return _daily_frame(["MU", "XLK"])

    fake_yf(monkeypatch, download=download)
    out = fetcher.fetch_daily_bars(["MU", "XLK", "GONE"], "1mo")

    # Unadjusted on purpose: the day change is quoted against the unadjusted
    # previous close, not a dividend-adjusted series.
    assert captured["auto_adjust"] is False
    assert captured["interval"] == "1d" and captured["period"] == "1mo"
    assert "GONE" not in out  # failed symbols are absent, not errors
    assert out["MU"][-1] == {"date": "2026-12-18", "open": 797.88, "high": 812.74,
                             "low": 764.38, "close": 806.37, "volume": 69951600}
    assert [r["date"] for r in out["XLK"]] == ["2026-12-17", "2026-12-18"]


def test_daily_bars_skips_rows_without_a_close(monkeypatch):
    fetcher = load_fetcher()
    frame = _daily_frame(["MU"])
    frame.loc[frame.index[1], ("MU", "Close")] = float("nan")  # today's bar not printed yet
    fake_yf(monkeypatch, download=lambda tickers, **kw: frame)

    out = fetcher.fetch_daily_bars(["MU"])
    assert [r["date"] for r in out["MU"]] == ["2026-12-17"]


# ---- symbol_meta ------------------------------------------------------------

def test_symbol_meta_maps_fields_and_drops_failures(monkeypatch):
    fetcher = load_fetcher()
    infos = {
        "SKHY": {"longName": "SK hynix Inc.", "quoteType": "EQUITY", "market": "us_market",
                 "fullExchangeName": "NasdaqGS", "exchange": "NMS", "country": "South Korea",
                 "currency": "USD", "financialCurrency": "KRW"},
        "EMPTY": {},
    }

    def ticker(sym):
        if sym == "BOOM":
            raise RuntimeError("404")
        return types.SimpleNamespace(info=infos[sym])

    fake_yf(monkeypatch, Ticker=ticker)
    out = fetcher.fetch_symbol_meta(["SKHY", "EMPTY", "BOOM"])

    assert set(out) == {"SKHY"}
    assert out["SKHY"] == {"symbol": "SKHY", "name": "SK hynix Inc.", "quote_type": "EQUITY",
                           "market": "us_market", "exchange": "NasdaqGS", "country": "South Korea",
                           "currency": "USD", "financial_currency": "KRW"}


# ---- earnings revenue enrichment -------------------------------------------

class FakeEarningsTicker:
    def __init__(self, dates, calendar=None, stmt=None, calendar_error=False, info=None):
        self._dates, self._calendar, self._stmt = dates, calendar, stmt
        self._calendar_error = calendar_error
        self._info = info
        self.calendar_reads = 0
        self.stmt_reads = 0
        self.info_reads = 0

    @property
    def info(self):
        self.info_reads += 1
        if self._info is None:
            raise RuntimeError("quoteSummary unavailable")
        return self._info

    def get_earnings_dates(self, limit):
        return self._dates

    @property
    def calendar(self):
        self.calendar_reads += 1
        if self._calendar_error:
            raise RuntimeError("calendar unavailable")
        return self._calendar

    @property
    def quarterly_income_stmt(self):
        self.stmt_reads += 1
        return self._stmt


def _earnings_frame(rows):
    idx = pd.DatetimeIndex([r[0] for r in rows], tz="America/New_York", name="Earnings Date")
    return pd.DataFrame({"EPS Estimate": [r[1] for r in rows], "Reported EPS": [r[2] for r in rows],
                         "Surprise(%)": [r[3] for r in rows]}, index=idx)


def _now_et():
    return pd.Timestamp.now(tz="America/New_York").floor("D")


def test_earnings_attaches_revenue_estimate_to_upcoming_row(monkeypatch):
    fetcher = load_fetcher()
    upcoming = _now_et() + pd.Timedelta(days=10, hours=16)
    past = _now_et() - pd.Timedelta(days=80, hours=-16)
    frame = _earnings_frame([(upcoming, 0.5, float("nan"), float("nan")), (past, 0.4, 0.5, 25.0)])
    tk = FakeEarningsTicker(frame, calendar={"Earnings Date": [(upcoming + pd.Timedelta(days=1)).date()],
                                             "Revenue Average": 29089947860},
                            info={"financialCurrency": "usd"})
    fake_yf(monkeypatch, Ticker=lambda sym: tk)

    rows = fetcher.fetch_earnings_dates(["TSLA"])["TSLA"]

    assert rows[0]["eps_reported"] is None and rows[0]["timing"] == "postmarket"
    assert rows[0]["revenue_estimate"] == 29089947860.0 and rows[0]["revenue_reported"] is None
    assert rows[0]["revenue_currency"] == "USD"
    # The 80-day-old report is outside the lookup window: no statement fetch,
    # no revenue, EPS fields intact.
    assert rows[1]["eps_reported"] == 0.5 and rows[1]["revenue_reported"] is None
    assert rows[1]["revenue_currency"] is None  # no figure → no currency label
    assert tk.stmt_reads == 0


def test_earnings_attaches_reported_revenue_from_matching_quarter(monkeypatch):
    fetcher = load_fetcher()
    reported = _now_et() - pd.Timedelta(days=2, hours=-16)
    frame = _earnings_frame([(reported, 1.0, 1.2, 20.0)])
    quarter_end = (reported - pd.Timedelta(days=40)).normalize().tz_localize(None)
    older = quarter_end - pd.Timedelta(days=91)
    stmt = pd.DataFrame({quarter_end: [5.4e10], older: [4.1e10]}, index=["Operating Revenue"])
    tk = FakeEarningsTicker(frame, stmt=stmt, info={"financialCurrency": "KRW"})
    fake_yf(monkeypatch, Ticker=lambda sym: tk)

    row = fetcher.fetch_earnings_dates(["SKHY"])["SKHY"][0]

    assert row["revenue_reported"] == 5.4e10 and row["revenue_estimate"] is None
    # ADR revenue is in the issuer's reporting currency, and says so.
    assert row["revenue_currency"] == "KRW"
    assert tk.calendar_reads == 0  # no upcoming row → no calendar round trip


def test_earnings_revenue_currency_is_none_when_yahoo_does_not_say(monkeypatch):
    """The figure is kept but the currency stays None (Go labels it "unknown");
    it must never default to USD."""
    fetcher = load_fetcher()
    reported = _now_et() - pd.Timedelta(days=2, hours=-16)
    frame = _earnings_frame([(reported, 1.0, 1.2, 20.0)])
    quarter_end = (reported - pd.Timedelta(days=40)).normalize().tz_localize(None)
    stmt = pd.DataFrame({quarter_end: [5.4e10]}, index=["Total Revenue"])
    fake_yf(monkeypatch, Ticker=lambda sym: FakeEarningsTicker(frame, stmt=stmt, info=None))

    row = fetcher.fetch_earnings_dates(["X"])["X"][0]
    assert row["revenue_reported"] == 5.4e10
    assert row["revenue_currency"] is None


def test_earnings_skips_currency_lookup_when_no_revenue_attached(monkeypatch):
    fetcher = load_fetcher()
    reported = _now_et() - pd.Timedelta(days=2, hours=-16)
    frame = _earnings_frame([(reported, 1.0, 1.2, 20.0)])
    tk = FakeEarningsTicker(frame, stmt=pd.DataFrame(), info={"financialCurrency": "USD"})
    fake_yf(monkeypatch, Ticker=lambda sym: tk)

    row = fetcher.fetch_earnings_dates(["X"])["X"][0]
    assert row["revenue_reported"] is None and row["revenue_currency"] is None
    assert tk.info_reads == 0  # no extra HTTP round trip for nothing


def test_earnings_never_attaches_a_stale_quarter(monkeypatch):
    """Right after a report the income statement still ends at the PREVIOUS
    quarter (>100 days before the event). Attaching it would present last
    quarter's revenue as this quarter's — leave the field null instead."""
    fetcher = load_fetcher()
    reported = _now_et() - pd.Timedelta(days=1, hours=-16)
    frame = _earnings_frame([(reported, 38.44, 39.93, 3.87)])
    stale_quarter = (reported - pd.Timedelta(days=108)).normalize().tz_localize(None)
    stmt = pd.DataFrame({stale_quarter: [5.4e10]}, index=["Operating Revenue"])
    fake_yf(monkeypatch, Ticker=lambda sym: FakeEarningsTicker(frame, stmt=stmt))

    row = fetcher.fetch_earnings_dates(["MU"])["MU"][0]
    assert row["revenue_reported"] is None
    assert row["eps_reported"] == 39.93


def test_earnings_rows_survive_revenue_lookup_failure(monkeypatch):
    fetcher = load_fetcher()
    upcoming = _now_et() + pd.Timedelta(days=5, hours=16)
    frame = _earnings_frame([(upcoming, 0.5, float("nan"), float("nan"))])
    fake_yf(monkeypatch, Ticker=lambda sym: FakeEarningsTicker(frame, calendar_error=True))

    rows = fetcher.fetch_earnings_dates(["TSLA"])["TSLA"]
    assert len(rows) == 1 and rows[0]["eps_estimate"] == 0.5
    assert rows[0]["revenue_estimate"] is None


# ---- chart renderer ---------------------------------------------------------

def _render(tmp_path, payload):
    return subprocess.run([sys.executable, str(RENDERER), str(tmp_path / "charts")],
                          input=json.dumps(payload), capture_output=True, text=True, timeout=120)


def test_render_charts_writes_both_pngs(tmp_path):
    pytest.importorskip("matplotlib")
    proc = _render(tmp_path, {
        "sectors_session": "2026-12-18", "watchlist_session": "2026-12-18",
        "sectors": [{"symbol": "XLK", "name": "Technology", "change_pct": 1.69},
                    {"symbol": "XLE", "name": "Energy", "change_pct": -0.4}],
        "watchlist": [{"symbol": "MU", "change_pct": -6.22}, {"symbol": "ASTS", "change_pct": 8.32}],
    })
    assert proc.returncode == 0, proc.stderr
    result = json.loads(proc.stdout)
    names = sorted(Path(f).name for f in result["files"])
    assert names == ["sectors_overview.png", "watchlist_movers.png"]
    for f in result["files"]:
        assert Path(f).is_absolute()
        assert Path(f).read_bytes()[:8] == b"\x89PNG\r\n\x1a\n"
    assert result["warnings"] == []


def test_render_charts_skips_empty_series_and_bad_rows(tmp_path):
    pytest.importorskip("matplotlib")
    proc = _render(tmp_path, {
        "watchlist_session": "mixed sessions, latest 2026-12-18",
        "sectors": [],
        "watchlist": [{"symbol": "MU", "change_pct": -6.22}, {"symbol": "BAD", "change_pct": None},
                      {"symbol": "NOKEY"}],
    })
    assert proc.returncode == 0, proc.stderr
    result = json.loads(proc.stdout)
    assert [Path(f).name for f in result["files"]] == ["watchlist_movers.png"]
    assert any("sectors_overview.png" in w for w in result["warnings"])
