package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	analysisv1 "github.com/IS908/optix/gen/go/optix/analysis/v1"
	marketdatav1 "github.com/IS908/optix/gen/go/optix/marketdata/v1"
	"github.com/IS908/optix/internal/broker"
	"github.com/IS908/optix/pkg/model"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// FetchOptions configure optional behavior of FetchSymbolData.
type FetchOptions struct {
	// WithOI fetches per-contract Open Interest for the nearest expiration.
	// Requires an IBKR connection; non-fatal if the active broker is yfinance.
	WithOI bool

	// Expiry, when non-empty, requests options data for a specific
	// expiration (YYYYMMDD format). Empty means "nearest available".
	Expiry string
}

// FetchSymbolDataOpt fetches quote + historical bars + option chain (optionally
// enriched with OI) and packs everything into a SingleStockData proto.
// FetchSymbolData is the OI-disabled convenience wrapper for backward compat.
func FetchSymbolDataOpt(
	ctx context.Context,
	symbol string,
	svc *MarketDataService,
	opts FetchOptions,
) (*analysisv1.SingleStockData, error) {
	return fetchSymbolDataInternal(ctx, symbol, svc, opts)
}

// FetchSymbolData fetches quote + historical bars + option chain for a single symbol
// and packs everything into a SingleStockData proto (ready for the analysis engine).
// It is shared by the CLI commands (analyze, dashboard) and the web UI.
func FetchSymbolData(
	ctx context.Context,
	symbol string,
	svc *MarketDataService,
) (*analysisv1.SingleStockData, error) {
	return fetchSymbolDataInternal(ctx, symbol, svc, FetchOptions{})
}

func fetchSymbolDataInternal(
	ctx context.Context,
	symbol string,
	svc *MarketDataService,
	opts FetchOptions,
) (*analysisv1.SingleStockData, error) {
	// 1. Current quote
	quote, err := svc.GetQuote(ctx, symbol)
	if err != nil {
		return nil, fmt.Errorf("get quote: %w", err)
	}

	// 2. Historical bars (~1 year daily) via service (caches to ohlcv_bars).
	bars, err := svc.GetHistoricalBars(ctx, symbol, "1 day", 365)
	if err != nil {
		return nil, fmt.Errorf("get historical bars: %w", err)
	}
	if len(bars) < 20 {
		return nil, fmt.Errorf("insufficient historical data: %d bars (need ≥ 20)", len(bars))
	}

	// 3. Option chain — non-fatal (structure-only from IB without live subscription).
	// Fetched via service for consistency; saves snapshot_time to option_quotes.
	var chain *model.OptionChain
	var chainErr error
	if opts.WithOI {
		chain, chainErr = svc.GetOptionChainWithOI(ctx, symbol, opts.Expiry)
		if chainErr != nil {
			// Bad-expiry errors are user-input issues — propagate so the CLI can
			// render a closest-first suggestion. Other chain errors (no OPRA
			// subscription, transient broker faults, etc.) are non-fatal: fall
			// back to the plain chain so technical analysis can still run.
			var miss *broker.ErrExpiryNotAvailable
			if errors.As(chainErr, &miss) {
				return nil, chainErr
			}
			// A broker that stopped answering will not answer the plain chain
			// request either: skip the retry and its second reply window.
			if errors.Is(chainErr, broker.ErrUnresponsive) {
				return nil, fmt.Errorf("get option chain for %s: %w", symbol, chainErr)
			}
			fmt.Fprintf(os.Stderr, "warning: OI fetch failed (%v) — using structure-only chain\n", chainErr)
			chain, chainErr = svc.GetOptionChain(ctx, symbol, opts.Expiry)
		}
	} else {
		chain, chainErr = svc.GetOptionChain(ctx, symbol, opts.Expiry)
	}
	if chainErr != nil {
		// Same discrimination for the no-OI path.
		var miss *broker.ErrExpiryNotAvailable
		if errors.As(chainErr, &miss) {
			return nil, chainErr
		}
		// A broker that stopped answering is not "this symbol has no chain":
		// callers stop using the connection on it, so it must not be degraded
		// to an empty chain here (#226).
		if errors.Is(chainErr, broker.ErrUnresponsive) {
			return nil, fmt.Errorf("get option chain for %s: %w", symbol, chainErr)
		}
		chain = &model.OptionChain{Underlying: symbol}
	}

	return &analysisv1.SingleStockData{
		Symbol:         symbol,
		Quote:          modelQuoteToProto(quote),
		HistoricalBars: modelBarsToProto(bars),
		OptionChain:    modelChainToProto(chain),
	}, nil
}

// ── Model → Proto conversions ─────────────────────────────────────────────────

func modelBarsToProto(bars []model.OHLCV) []*marketdatav1.OHLCV {
	out := make([]*marketdatav1.OHLCV, 0, len(bars))
	for _, b := range bars {
		out = append(out, &marketdatav1.OHLCV{
			Timestamp: timestamppb.New(b.Timestamp),
			Open:      b.Open,
			High:      b.High,
			Low:       b.Low,
			Close:     b.Close,
			Volume:    b.Volume,
		})
	}
	return out
}

func modelChainToProto(chain *model.OptionChain) []*marketdatav1.OptionChainExpiry {
	if chain == nil {
		return nil
	}
	out := make([]*marketdatav1.OptionChainExpiry, 0, len(chain.Expirations))
	now := time.Now().UTC()
	for _, exp := range chain.Expirations {
		dte := 0
		if t, err := time.ParseInLocation("20060102", exp.Expiration, time.UTC); err == nil {
			dte = int(t.Sub(now).Hours() / 24)
			if dte < 0 {
				dte = 0
			}
		}
		displayExp := formatIBExpiry(exp.Expiration)

		calls := make([]*marketdatav1.OptionQuote, 0, len(exp.Calls))
		for _, c := range exp.Calls {
			calls = append(calls, &marketdatav1.OptionQuote{
				Underlying:        chain.Underlying,
				Expiration:        displayExp,
				Strike:            c.Strike,
				OptionType:        marketdatav1.OptionType_OPTION_TYPE_CALL,
				OpenInterest:      c.OpenInterest,
				ImpliedVolatility: c.ImpliedVolatility,
			})
		}
		puts := make([]*marketdatav1.OptionQuote, 0, len(exp.Puts))
		for _, p := range exp.Puts {
			puts = append(puts, &marketdatav1.OptionQuote{
				Underlying:        chain.Underlying,
				Expiration:        displayExp,
				Strike:            p.Strike,
				OptionType:        marketdatav1.OptionType_OPTION_TYPE_PUT,
				OpenInterest:      p.OpenInterest,
				ImpliedVolatility: p.ImpliedVolatility,
			})
		}
		out = append(out, &marketdatav1.OptionChainExpiry{
			Expiration:   displayExp,
			DaysToExpiry: int32(dte),
			Calls:        calls,
			Puts:         puts,
		})
	}
	return out
}

func modelQuoteToProto(q *model.StockQuote) *marketdatav1.StockQuote {
	if q == nil {
		return nil
	}
	return &marketdatav1.StockQuote{
		Symbol:        q.Symbol,
		Last:          q.Last,
		Bid:           q.Bid,
		Ask:           q.Ask,
		Volume:        q.Volume,
		Change:        q.Change,
		ChangePct:     q.ChangePct,
		High:          q.High,
		Low:           q.Low,
		Open:          q.Open,
		Close:         q.Close,
		High_52W:      q.High52W,
		Low_52W:       q.Low52W,
		AvgVolume:     q.AvgVolume,
		Timestamp:     timestamppb.New(q.Timestamp),
		MarketSession: ModelSessionToProto(q.MarketSession),
	}
}

// ModelSessionToProto converts a model.MarketSession to its protobuf enum.
func ModelSessionToProto(s model.MarketSession) marketdatav1.MarketSession {
	switch s {
	case model.SessionPreMarket:
		return marketdatav1.MarketSession_MARKET_SESSION_PRE_MARKET
	case model.SessionRegular:
		return marketdatav1.MarketSession_MARKET_SESSION_REGULAR
	case model.SessionPostMarket:
		return marketdatav1.MarketSession_MARKET_SESSION_POST_MARKET
	case model.SessionClosed:
		return marketdatav1.MarketSession_MARKET_SESSION_CLOSED
	default:
		return marketdatav1.MarketSession_MARKET_SESSION_UNSPECIFIED
	}
}

// formatIBExpiry converts "20250315" → "2025-03-15".
func formatIBExpiry(s string) string {
	if len(s) == 8 {
		return s[:4] + "-" + s[4:6] + "-" + s[6:8]
	}
	return s
}
