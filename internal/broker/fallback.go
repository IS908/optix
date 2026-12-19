package broker

import (
	"context"
	"fmt"
	"log"

	"github.com/IS908/optix/pkg/model"
)

// FallbackBroker wraps a primary and fallback Broker implementation.
// On Connect(), it tries the primary; if that fails, all subsequent calls
// in this instance's lifetime go through the fallback.
//
// This gives per-request fallback semantics: each caller creates a new
// FallbackBroker, and the decision is made once at Connect() time. "Fails"
// includes a primary that connects but then answers nothing (#226): when the
// primary implements ReadinessProber it is probed right after it connects,
// and a silent primary is released in favour of the fallback. A primary that
// goes silent later, after passing the probe, is NOT switched mid-session —
// its requests return ErrUnresponsive, so one command never mixes sources
// under a single source label.
type FallbackBroker struct {
	primary       Broker
	fallback      Broker
	active        Broker // whichever connected successfully
	usingFallback bool
}

// NewFallbackBroker creates a broker that tries primary first, then fallback.
func NewFallbackBroker(primary, fallback Broker) *FallbackBroker {
	return &FallbackBroker{
		primary:  primary,
		fallback: fallback,
	}
}

// Connect tries the primary broker; on failure, switches to fallback for this session.
// Explicitly disconnects the primary after failure to release any partial TCP connection
// that may have been established before the handshake timed out.
func (fb *FallbackBroker) Connect(ctx context.Context) error {
	err := fb.primary.Connect(ctx)
	if err == nil {
		// Connected is not the same as usable: IB Gateway can accept the
		// socket and finish the handshake while answering no request at all.
		if prober, ok := fb.primary.(ReadinessProber); ok {
			err = prober.Probe(ctx)
		}
	}
	if err == nil {
		fb.active = fb.primary
		fb.usingFallback = false
		return nil
	}

	// Ensure any partial IBKR TCP connection is released before falling back.
	// Connect() already calls Disconnect() internally on timeout/cancel, but we
	// call it again here defensively in case the ibapi library left state behind.
	// After a failed probe this is the only disconnect: the primary is fully
	// connected and would otherwise keep holding its clientID on the Gateway.
	_ = fb.primary.Disconnect()

	// If the ctx was cancelled (user Ctrl-C, parent timeout fired), respect
	// the cancellation rather than silently degrading to yfinance. yfinance's
	// Connect is a no-op and would happily "succeed" on a dead ctx — pre-fix
	// the user's abort was reinterpreted as "please use delayed data." See #41.
	if ctx.Err() != nil {
		return ctx.Err()
	}

	log.Printf("⚠️  IBKR unavailable (%v), falling back to Yahoo Finance (delayed data)", err)

	if fbErr := fb.fallback.Connect(ctx); fbErr != nil {
		return fmt.Errorf("both IBKR and Yahoo Finance unavailable: ibkr=%w, yfinance=%v", err, fbErr)
	}

	fb.active = fb.fallback
	fb.usingFallback = true
	return nil
}

// Disconnect closes the active broker connection.
func (fb *FallbackBroker) Disconnect() error {
	if fb.active != nil {
		return fb.active.Disconnect()
	}
	return nil
}

// IsConnected returns true if the active broker is connected.
func (fb *FallbackBroker) IsConnected() bool {
	if fb.active != nil {
		return fb.active.IsConnected()
	}
	return false
}

// UsingFallback returns true if this broker is using the yfinance fallback.
func (fb *FallbackBroker) UsingFallback() bool {
	return fb.usingFallback
}

// SourceName returns a display-friendly data source identifier.
func (fb *FallbackBroker) SourceName() string {
	if fb.usingFallback {
		return "Yahoo Finance"
	}
	return "IBKR"
}

// SourceBanner returns a one-line status banner showing data source and delay info.
// Suitable for printing after Connect().
func (fb *FallbackBroker) SourceBanner() string {
	if fb.usingFallback {
		return "📡 Data source: Yahoo Finance (delayed ~15 min)"
	}
	return "📡 Data source: IBKR (real-time)"
}

// Ping delegates to the active broker if it implements Pinger, otherwise
// returns nil (yfinance is stateless and always "connected").
func (fb *FallbackBroker) Ping(ctx context.Context) error {
	if fb.active == nil {
		return fmt.Errorf("broker: not connected")
	}
	if p, ok := fb.active.(Pinger); ok {
		return p.Ping(ctx)
	}
	return nil // fallback (yfinance) is always available
}

// GetQuote delegates to the active broker.
func (fb *FallbackBroker) GetQuote(ctx context.Context, symbol string) (*model.StockQuote, error) {
	return fb.active.GetQuote(ctx, symbol)
}

// GetHistoricalBars delegates to the active broker.
func (fb *FallbackBroker) GetHistoricalBars(ctx context.Context, symbol, timeframe, startDate, endDate string) ([]model.OHLCV, error) {
	return fb.active.GetHistoricalBars(ctx, symbol, timeframe, startDate, endDate)
}

// GetOptionChain delegates to the active broker. The yfinance fallback can
// return delayed option-chain data when IBKR is unavailable.
func (fb *FallbackBroker) GetOptionChain(ctx context.Context, underlying string, expiration string) (*model.OptionChain, error) {
	return fb.active.GetOptionChain(ctx, underlying, expiration)
}

// GetOptionChainWithOI delegates to the active broker if it implements OIFetcher.
// Returns ErrOINotSupported if the active broker is the yfinance fallback or
// any other broker that cannot fetch per-contract Open Interest.
func (fb *FallbackBroker) GetOptionChainWithOI(ctx context.Context, underlying string, expiration string) (*model.OptionChain, error) {
	if fb.active == nil {
		return nil, fmt.Errorf("broker: not connected")
	}
	if f, ok := fb.active.(OIFetcher); ok {
		return f.GetOptionChainWithOI(ctx, underlying, expiration)
	}
	return nil, ErrOINotSupported
}

// GetMarketDepth delegates to the active broker if it implements
// MarketDepthFetcher. Returns ErrMarketDepthNotSupported when running on a
// fallback or broker that cannot supply order-book depth.
func (fb *FallbackBroker) GetMarketDepth(ctx context.Context, symbol string, levels int) (*model.MarketDepth, error) {
	if fb.active == nil {
		return nil, fmt.Errorf("broker: not connected")
	}
	if f, ok := fb.active.(MarketDepthFetcher); ok {
		return f.GetMarketDepth(ctx, symbol, levels)
	}
	return nil, ErrMarketDepthNotSupported
}

// GetPositions delegates to the active broker if it implements AccountReader.
// Returns ErrAccountNotSupported when the active broker is the yfinance
// fallback (which has no account concept).
func (fb *FallbackBroker) GetPositions(ctx context.Context) ([]model.Position, error) {
	if fb.active == nil {
		return nil, fmt.Errorf("broker: not connected")
	}
	if ar, ok := fb.active.(AccountReader); ok {
		return ar.GetPositions(ctx)
	}
	return nil, ErrAccountNotSupported
}

// GetExecutions delegates to the active broker if it implements AccountReader.
// Returns ErrAccountNotSupported when running on the yfinance fallback.
func (fb *FallbackBroker) GetExecutions(ctx context.Context, filter model.ExecutionFilter) ([]model.Execution, error) {
	if fb.active == nil {
		return nil, fmt.Errorf("broker: not connected")
	}
	if ar, ok := fb.active.(AccountReader); ok {
		return ar.GetExecutions(ctx, filter)
	}
	return nil, ErrAccountNotSupported
}

// GetOptionQuote delegates to the active broker if it implements OptionQuoter.
// Returns ErrAccountNotSupported when running on the yfinance fallback.
func (fb *FallbackBroker) GetOptionQuote(ctx context.Context, underlying, expiration, right string, strike float64) (float64, error) {
	if fb.active == nil {
		return 0, fmt.Errorf("broker: not connected")
	}
	if oq, ok := fb.active.(OptionQuoter); ok {
		return oq.GetOptionQuote(ctx, underlying, expiration, right, strike)
	}
	return 0, ErrAccountNotSupported
}

// GetOptionQuoteDetails delegates to the active broker if it implements
// DetailedOptionQuoter. Returns ErrMarketDataNotSupported when running on
// the yfinance fallback — this is single-contract option market data, not
// account data, so it must not be confused with the account-capability
// error returned by GetPositions/GetExecutions/GetOptionQuote (#193 finding
// 6(b)).
func (fb *FallbackBroker) GetOptionQuoteDetails(ctx context.Context, underlying, expiration, right string, strike float64) (*model.OptionQuote, error) {
	if fb.active == nil {
		return nil, fmt.Errorf("broker: not connected")
	}
	if oq, ok := fb.active.(DetailedOptionQuoter); ok {
		return oq.GetOptionQuoteDetails(ctx, underlying, expiration, right, strike)
	}
	return nil, ErrMarketDataNotSupported
}

func (fb *FallbackBroker) GetOptionChainWithSpot(ctx context.Context, underlying, expiration string, spot float64, source string) (*model.OptionChain, error) {
	if f, ok := fb.active.(OISpotFetcher); ok {
		return f.GetOptionChainWithSpot(ctx, underlying, expiration, spot, source)
	}
	return nil, ErrOINotSupported
}

func (fb *FallbackBroker) CanSampleOptionStress() bool {
	f, ok := fb.active.(OISpotFetcher)
	return ok && f.CanSampleOptionStress()
}
