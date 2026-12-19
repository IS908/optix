package marketdata

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/IS908/optix/internal/broker/yfinance"
)

// DailyBar is one official (unadjusted) daily session bar. Date is the
// America/New_York session date (YYYY-MM-DD) exactly as Yahoo labels it.
type DailyBar struct {
	Date   string
	Open   float64
	High   float64
	Low    float64
	Close  float64
	Volume int64
}

// DailyBarsPeriod is the default lookback: ~63 sessions, comfortably more than
// the 20 prior sessions the volume-ratio baseline needs.
const DailyBarsPeriod = "3mo"

// RawDailyBars fetches official unadjusted daily bars for raw Yahoo tickers
// (fetcher.py daily_bars, auto_adjust=False). Symbols that fail are absent.
//
// Use this — not 5m bars — whenever a number is presented as a close or a
// change versus the previous close: the last 5m bar is not the official
// closing print, and Yahoo labels bars by START time, so a 16:00 bar is
// already after-hours (#222).
func RawDailyBars(ctx context.Context, pythonBin string, symbols []string, period string) (map[string][]DailyBar, error) {
	clean := cleanSymbols(symbols)
	if len(clean) == 0 {
		return map[string][]DailyBar{}, nil
	}
	if period == "" {
		period = DailyBarsPeriod
	}
	raw, err := yfinance.RunFetcher(ctx, pythonBin, "daily_bars", strings.Join(clean, ","), period)
	if err != nil {
		return nil, fmt.Errorf("daily_bars: %w", err)
	}
	return parseDailyBars(raw)
}

type rawDailyBar struct {
	Date   string  `json:"date"`
	Open   float64 `json:"open"`
	High   float64 `json:"high"`
	Low    float64 `json:"low"`
	Close  float64 `json:"close"`
	Volume int64   `json:"volume"`
}

func parseDailyBars(raw []byte) (map[string][]DailyBar, error) {
	var bySymbol map[string][]rawDailyBar
	if err := json.Unmarshal(raw, &bySymbol); err != nil {
		return nil, fmt.Errorf("parse daily_bars payload: %w", err)
	}
	out := make(map[string][]DailyBar, len(bySymbol))
	for sym, rows := range bySymbol {
		bars := make([]DailyBar, 0, len(rows))
		for _, r := range rows {
			if len(r.Date) != len("2006-01-02") || r.Close <= 0 {
				continue // 单 bar 坏 → 跳过该 bar，不毁整组
			}
			bars = append(bars, DailyBar{Date: r.Date, Open: r.Open, High: r.High, Low: r.Low, Close: r.Close, Volume: r.Volume})
		}
		if len(bars) == 0 {
			continue
		}
		sort.Slice(bars, func(i, j int) bool { return bars[i].Date < bars[j].Date })
		out[strings.ToUpper(strings.TrimSpace(sym))] = bars
	}
	return out, nil
}

// SymbolMeta is listing metadata from Yahoo's quote summary. Every field is
// optional — Yahoo omits them freely, especially for ETFs and fresh listings.
type SymbolMeta struct {
	Symbol            string
	Name              string
	QuoteType         string // EQUITY | ETF | INDEX | ...
	Market            string // e.g. us_market
	Exchange          string // e.g. NasdaqGS, NYSE, NYSEArca
	Country           string // issuer country
	Currency          string // trading currency
	FinancialCurrency string // reporting currency
}

// RawSymbolMeta fetches listing metadata for raw Yahoo tickers (fetcher.py
// symbol_meta). Symbols that fail are absent.
func RawSymbolMeta(ctx context.Context, pythonBin string, symbols []string) (map[string]SymbolMeta, error) {
	clean := cleanSymbols(symbols)
	if len(clean) == 0 {
		return map[string]SymbolMeta{}, nil
	}
	raw, err := yfinance.RunFetcher(ctx, pythonBin, "symbol_meta", strings.Join(clean, ","))
	if err != nil {
		return nil, fmt.Errorf("symbol_meta: %w", err)
	}
	return parseSymbolMeta(raw)
}

type rawSymbolMeta struct {
	Symbol            string `json:"symbol"`
	Name              string `json:"name"`
	QuoteType         string `json:"quote_type"`
	Market            string `json:"market"`
	Exchange          string `json:"exchange"`
	Country           string `json:"country"`
	Currency          string `json:"currency"`
	FinancialCurrency string `json:"financial_currency"`
}

func parseSymbolMeta(raw []byte) (map[string]SymbolMeta, error) {
	var bySymbol map[string]rawSymbolMeta
	if err := json.Unmarshal(raw, &bySymbol); err != nil {
		return nil, fmt.Errorf("parse symbol_meta payload: %w", err)
	}
	out := make(map[string]SymbolMeta, len(bySymbol))
	for sym, m := range bySymbol {
		key := strings.ToUpper(strings.TrimSpace(sym))
		out[key] = SymbolMeta{
			Symbol: key, Name: m.Name, QuoteType: m.QuoteType, Market: m.Market,
			Exchange: m.Exchange, Country: m.Country, Currency: m.Currency,
			FinancialCurrency: m.FinancialCurrency,
		}
	}
	return out, nil
}

func cleanSymbols(symbols []string) []string {
	clean := make([]string, 0, len(symbols))
	for _, s := range symbols {
		if t := strings.ToUpper(strings.TrimSpace(s)); t != "" {
			clean = append(clean, t)
		}
	}
	return clean
}
