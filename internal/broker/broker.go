package broker

import (
	"context"
	"errors"
	"fmt"

	"github.com/IS908/optix/pkg/model"
)

// Pinger is an optional interface for brokers that support lightweight
// connectivity probes. If a broker implements Pinger, the connection pool
// uses it for active health checks instead of relying solely on IsConnected().
type Pinger interface {
	Ping(ctx context.Context) error
}

// OIFetcher is an optional interface for brokers that can populate
// per-contract Open Interest on top of the structure-only chain returned
// by GetOptionChain. Both IBKR and yfinance implement this; brokers that
// cannot supply per-contract OI return ErrOINotSupported.
type OIFetcher interface {
	// GetOptionChainWithOI returns the option chain enriched with OpenInterest
	// values. Implementations may limit to the nearest expiration and a strike
	// window around the current price for performance.
	GetOptionChainWithOI(ctx context.Context, underlying string, expiration string) (*model.OptionChain, error)
}

// MarketDepthFetcher is an optional interface for brokers that can return a
// bounded top-of-book market depth snapshot.
type MarketDepthFetcher interface {
	GetMarketDepth(ctx context.Context, symbol string, levels int) (*model.MarketDepth, error)
}

// ErrUnresponsive is returned when a broker is connected at the transport
// level — the socket is open and the API handshake completed — but does not
// answer a request within its reply window. IB Gateway does this while it is
// up but cut off from IB's servers (observed around its nightly reset): every
// request is accepted and none is answered. It means "this connection is no
// longer worth using": FallbackBroker falls back on it at connect time, the
// web UI pool reconnects a slot that reported it, and a watchlist run stops
// instead of waiting out the same window for every remaining symbol (#226).
var ErrUnresponsive = errors.New("broker is connected but not answering requests")

// ReadinessProber is implemented by brokers that can check, right after
// Connect, that requests are actually being answered. FallbackBroker uses it
// to decide once, at connect time, whether the primary is usable.
//
// Probe returns nil when the broker answered (or when it could not judge
// within the caller's remaining ctx budget), an error wrapping ErrUnresponsive
// when it stayed silent, and ctx.Err() when the caller cancelled.
type ReadinessProber interface {
	Probe(ctx context.Context) error
}

// ErrOINotSupported is returned by brokers that cannot provide per-contract
// Open Interest.
var ErrOINotSupported = errors.New("broker does not support per-contract Open Interest")

// ErrMarketDepthNotSupported is returned by brokers that cannot provide
// top-of-book market depth.
var ErrMarketDepthNotSupported = errors.New("broker does not support market depth")

// ErrMarketDepthLimit indicates a temporarily exhausted Gateway subscription quota.
var ErrMarketDepthLimit = errors.New("market depth subscription limit")

// ErrExpiryNotAvailable is returned by GetOptionChainWithOI when the caller
// requested a specific expiration that the broker does not offer for this
// underlying. Available contains the full unsorted list of expirations the
// broker returned (caller is responsible for sorting/distance ranking).
type ErrExpiryNotAvailable struct {
	Underlying string   // e.g. "GOOGL"
	Requested  string   // YYYYMMDD as supplied to GetOptionChainWithOI
	Available  []string // YYYYMMDD, unsorted
}

func (e *ErrExpiryNotAvailable) Error() string {
	return fmt.Sprintf("expiry %s not available for %s (%d alternatives)",
		e.Requested, e.Underlying, len(e.Available))
}

// AccountReader is an optional interface for brokers that can read account
// holdings and execution history. IBKR implements it; yfinance does not.
type AccountReader interface {
	GetPositions(ctx context.Context) ([]model.Position, error)
	GetExecutions(ctx context.Context, filter model.ExecutionFilter) ([]model.Execution, error)
}

// OptionQuoter is an optional interface for brokers that can return a single
// option contract's mark price. Used by AccountService to mark option positions.
type OptionQuoter interface {
	GetOptionQuote(ctx context.Context, underlying, expiration, right string, strike float64) (float64, error)
}

// DetailedOptionQuoter is an optional interface for brokers that can return a
// single option contract's validation quote, including bid/ask/last, IV/Greeks
// when available, and structured warnings for missing fields.
type DetailedOptionQuoter interface {
	GetOptionQuoteDetails(ctx context.Context, underlying, expiration, right string, strike float64) (*model.OptionQuote, error)
}

// ErrAccountNotSupported is returned by brokers that cannot provide account
// data (e.g., the yfinance fallback).
var ErrAccountNotSupported = errors.New("broker does not support account data (requires IBKR)")

// ErrMarketDataNotSupported is returned by brokers that cannot provide the
// detailed single-contract option market data used to validate a specific
// contract (bid/ask/mark/IV/Greeks). This is a market-data capability, not
// an account/position capability — see #193 finding 6(b): the fallback
// previously returned ErrAccountNotSupported here, whose "does not support
// account data" wording was misleading for a pure market-data request.
var ErrMarketDataNotSupported = errors.New("broker does not support single-contract option market data (requires IBKR)")

// Broker defines the interface for interacting with a brokerage.
type Broker interface {
	// Connect establishes a connection to the broker.
	Connect(ctx context.Context) error

	// Disconnect closes the connection.
	Disconnect() error

	// IsConnected returns true if connected.
	IsConnected() bool

	// GetQuote retrieves the latest quote for a symbol.
	GetQuote(ctx context.Context, symbol string) (*model.StockQuote, error)

	// GetHistoricalBars retrieves historical OHLCV data.
	GetHistoricalBars(ctx context.Context, symbol, timeframe, startDate, endDate string) ([]model.OHLCV, error)

	// GetOptionChain retrieves the option chain for an underlying.
	GetOptionChain(ctx context.Context, underlying string, expiration string) (*model.OptionChain, error)
}

// OISpotFetcher samples only the nearest call and put (at most two contract
// streams) using a recent externally sourced spot hint.
type OISpotFetcher interface {
	// CanSampleOptionStress reflects the active backend of a fallback broker.
	CanSampleOptionStress() bool
	GetOptionChainWithSpot(ctx context.Context, underlying, expiration string, spot float64, source string) (*model.OptionChain, error)
}
