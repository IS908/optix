package broker

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/IS908/optix/pkg/model"
)

// fakeBroker is a minimal broker.Broker for testing FallbackBroker's lifecycle.
// connectErr seeds the error returned from Connect; connectCalls / disconnectCalls
// let tests assert behavioral invariants ("fallback was/was-not attempted").
type fakeBroker struct {
	name            string
	connectErr      error
	connectCalls    int
	disconnectCalls int
	connected       bool
}

func (f *fakeBroker) Connect(context.Context) error {
	f.connectCalls++
	if f.connectErr != nil {
		return f.connectErr
	}
	f.connected = true
	return nil
}

func (f *fakeBroker) Disconnect() error {
	f.disconnectCalls++
	f.connected = false
	return nil
}

func (f *fakeBroker) IsConnected() bool { return f.connected }

func (f *fakeBroker) GetQuote(context.Context, string) (*model.StockQuote, error) {
	return nil, nil
}

func (f *fakeBroker) GetHistoricalBars(context.Context, string, string, string, string) ([]model.OHLCV, error) {
	return nil, nil
}

func (f *fakeBroker) GetOptionChain(context.Context, string, string) (*model.OptionChain, error) {
	return nil, nil
}

// TestFallbackBroker_HonorsCtxCancelBeforeFallback pins the contract for #41:
// when the context is cancelled and the primary fails (because ctx is dead),
// FallbackBroker.Connect must propagate the cancellation rather than silently
// degrading to the fallback broker.
//
// Pre-fix: any primary error triggered fallback. yfinance.Connect is a no-op,
// so a cancelled ctx ended up "successfully" connected on yfinance — the
// user's Ctrl-C was silently re-interpreted as "use delayed data."
func TestFallbackBroker_HonorsCtxCancelBeforeFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // dead on arrival

	primary := &fakeBroker{name: "primary", connectErr: context.Canceled}
	fb := &fakeBroker{name: "fallback"} // never errors

	wrapper := NewFallbackBroker(primary, fb)
	err := wrapper.Connect(ctx)
	if err == nil {
		t.Fatal("expected Connect to fail (ctx cancelled); got nil")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected ctx.Canceled, got %v", err)
	}
	if wrapper.UsingFallback() {
		t.Errorf("UsingFallback()=true; fallback must NOT have been used when ctx was cancelled")
	}
	if fb.connectCalls != 0 {
		t.Errorf("fallback.Connect was called %d times; should be 0 (ctx cancelled)", fb.connectCalls)
	}
}

// TestFallbackBroker_PrimarySuccessNoFallback locks the happy path — primary
// connects, fallback is never touched.
func TestFallbackBroker_PrimarySuccessNoFallback(t *testing.T) {
	primary := &fakeBroker{name: "primary"} // Connect succeeds
	fb := &fakeBroker{name: "fallback"}

	wrapper := NewFallbackBroker(primary, fb)
	if err := wrapper.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if wrapper.UsingFallback() {
		t.Errorf("UsingFallback()=true; primary should be active")
	}
	if fb.connectCalls != 0 {
		t.Errorf("fallback.Connect was called %d times; should be 0 (primary succeeded)", fb.connectCalls)
	}
	if wrapper.SourceName() != "IBKR" {
		t.Errorf("SourceName()=%q, want IBKR", wrapper.SourceName())
	}
}

// TestFallbackBroker_PrimaryFailsFallbackSucceeds locks the documented
// fallback path: primary fails for a non-ctx reason, fallback is engaged,
// UsingFallback() reflects reality.
func TestFallbackBroker_PrimaryFailsFallbackSucceeds(t *testing.T) {
	primary := &fakeBroker{name: "primary", connectErr: errors.New("IBKR unreachable")}
	fb := &fakeBroker{name: "fallback"}

	wrapper := NewFallbackBroker(primary, fb)
	if err := wrapper.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !wrapper.UsingFallback() {
		t.Errorf("UsingFallback()=false; fallback should be active after primary failed")
	}
	if fb.connectCalls != 1 {
		t.Errorf("fallback.Connect was called %d times; want 1", fb.connectCalls)
	}
	if wrapper.SourceName() != "Yahoo Finance" {
		t.Errorf("SourceName()=%q, want Yahoo Finance", wrapper.SourceName())
	}
	// Primary should have been explicitly disconnected even though its Connect failed —
	// the comment in fallback.go cites this as defense against partial TCP state.
	if primary.disconnectCalls < 1 {
		t.Errorf("primary.Disconnect was called %d times after Connect failure; want ≥1", primary.disconnectCalls)
	}
}

// TestFallbackBroker_HandshakeTimeoutWithLiveDeadlineFallsBack pins #192:
// once ibkr.Client stops retrying wedged-gateway handshake timeouts (fix b),
// a primary failure with that shape completes well within the web UI broker
// pool's reconnectTimeout (15s) budget, leaving ctx.Err()==nil. This test
// locks the FallbackBroker side of that contract directly: a primary error
// shaped like a wedged-gateway handshake timeout, under a ctx that mirrors
// the pool's reconnectTimeout and hasn't expired, must still fall through to
// yfinance — the #41 guardrail only blocks fallback when ctx itself is dead,
// never merely because the primary failed.
func TestFallbackBroker_HandshakeTimeoutWithLiveDeadlineFallsBack(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second) // mirrors broker_pool.reconnectTimeout
	defer cancel()

	primary := &fakeBroker{
		name: "primary",
		connectErr: errors.New(
			"IB Gateway/TWS handshake failed for clientID 30: timeout waiting for NextValidID (TCP connected but handshake did not complete)",
		),
	}
	fb := &fakeBroker{name: "fallback"}

	wrapper := NewFallbackBroker(primary, fb)
	if err := wrapper.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !wrapper.UsingFallback() {
		t.Fatal("UsingFallback()=false; want true (wedged-gateway primary failure with a live ctx deadline must fall back)")
	}
	if fb.connectCalls != 1 {
		t.Errorf("fallback.Connect was called %d times; want 1", fb.connectCalls)
	}
	if ctx.Err() != nil {
		t.Fatalf("ctx.Err() = %v, want nil (fallback must have run while ctx was still live)", ctx.Err())
	}
}

func TestFallbackBroker_MarketDepthDelegatesToActiveBroker(t *testing.T) {
	primary := &fakeDepthBroker{
		fakeBroker: fakeBroker{name: "primary"},
		depth: &model.MarketDepth{
			Symbol: "SPY",
			Levels: []model.MarketDepthLevel{
				{Side: "bid", Position: 0, Price: 499.9, Size: 1000},
				{Side: "ask", Position: 0, Price: 500.1, Size: 900},
			},
		},
	}
	fb := &fakeBroker{name: "fallback"}

	wrapper := NewFallbackBroker(primary, fb)
	if err := wrapper.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	depth, err := wrapper.GetMarketDepth(context.Background(), "SPY", 5)
	if err != nil {
		t.Fatalf("GetMarketDepth: %v", err)
	}
	if depth.Symbol != "SPY" || len(depth.Levels) != 2 {
		t.Fatalf("depth = %#v, want SPY two-level book", depth)
	}
	if primary.depthCalls != 1 {
		t.Fatalf("primary.depthCalls = %d, want 1", primary.depthCalls)
	}
}

// TestFallbackBroker_OptionQuoteDetailsUnsupportedUsesMarketDataError pins
// #193 finding 6(b): GetOptionQuoteDetails is single-contract *market* data
// (bid/ask/mark/IV/Greeks), not account data, so the "unsupported" error it
// returns when the active broker lacks DetailedOptionQuoter must say so —
// not the account-data wording used by GetPositions/GetExecutions/
// GetOptionQuote.
func TestFallbackBroker_OptionQuoteDetailsUnsupportedUsesMarketDataError(t *testing.T) {
	primary := &fakeBroker{name: "primary"}
	fb := &fakeBroker{name: "fallback"}

	wrapper := NewFallbackBroker(primary, fb)
	if err := wrapper.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	_, err := wrapper.GetOptionQuoteDetails(context.Background(), "AAPL", "20260717", "P", 290)
	if !errors.Is(err, ErrMarketDataNotSupported) {
		t.Fatalf("GetOptionQuoteDetails error = %v, want ErrMarketDataNotSupported", err)
	}
	if errors.Is(err, ErrAccountNotSupported) {
		t.Fatalf("GetOptionQuoteDetails error = %v, must NOT be ErrAccountNotSupported (market data, not account data)", err)
	}
}

func TestFallbackBroker_MarketDepthUnsupportedWhenActiveBrokerCannotProvideIt(t *testing.T) {
	primary := &fakeBroker{name: "primary"}
	fb := &fakeBroker{name: "fallback"}

	wrapper := NewFallbackBroker(primary, fb)
	if err := wrapper.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if _, err := wrapper.GetMarketDepth(context.Background(), "SPY", 5); !errors.Is(err, ErrMarketDepthNotSupported) {
		t.Fatalf("GetMarketDepth error = %v, want ErrMarketDepthNotSupported", err)
	}
}

type fakeDepthBroker struct {
	fakeBroker
	depth      *model.MarketDepth
	depthCalls int
}

func (f *fakeDepthBroker) GetMarketDepth(context.Context, string, int) (*model.MarketDepth, error) {
	f.depthCalls++
	return f.depth, nil
}

// probingBroker is a fakeBroker that also implements ReadinessProber.
type probingBroker struct {
	fakeBroker
	probeErr   error
	probeCalls int
	// probeHook runs inside Probe, e.g. to cancel the caller's ctx.
	probeHook func()
}

func (p *probingBroker) Probe(context.Context) error {
	p.probeCalls++
	if p.probeHook != nil {
		p.probeHook()
	}
	return p.probeErr
}

// #226: a primary that connects but then answers nothing must not become the
// active broker. The decision is still made once, at Connect time.
func TestFallbackBroker_UnresponsivePrimaryFallsBack(t *testing.T) {
	primary := &probingBroker{
		fakeBroker: fakeBroker{name: "ibkr"},
		probeErr:   fmt.Errorf("probe: %w", ErrUnresponsive),
	}
	fallback := &fakeBroker{name: "yfinance"}
	fb := NewFallbackBroker(primary, fallback)

	if err := fb.Connect(context.Background()); err != nil {
		t.Fatalf("Connect = %v, want nil (fallback should take over)", err)
	}
	if primary.probeCalls != 1 {
		t.Fatalf("probe calls = %d, want 1", primary.probeCalls)
	}
	if !fb.UsingFallback() || fb.SourceName() != "Yahoo Finance" {
		t.Fatalf("UsingFallback=%v SourceName=%q, want the fallback", fb.UsingFallback(), fb.SourceName())
	}
	// The connected-but-silent primary must be released, or it keeps holding
	// its clientID on the Gateway.
	if primary.disconnectCalls == 0 || primary.connected {
		t.Fatalf("primary not disconnected: calls=%d connected=%v", primary.disconnectCalls, primary.connected)
	}
	if fallback.connectCalls != 1 || !fb.IsConnected() {
		t.Fatalf("fallback connectCalls=%d IsConnected=%v", fallback.connectCalls, fb.IsConnected())
	}
}

func TestFallbackBroker_ResponsivePrimaryStaysActive(t *testing.T) {
	primary := &probingBroker{fakeBroker: fakeBroker{name: "ibkr"}}
	fallback := &fakeBroker{name: "yfinance"}
	fb := NewFallbackBroker(primary, fallback)

	if err := fb.Connect(context.Background()); err != nil {
		t.Fatalf("Connect = %v", err)
	}
	if primary.probeCalls != 1 {
		t.Fatalf("probe calls = %d, want 1", primary.probeCalls)
	}
	if fb.UsingFallback() || fb.SourceName() != "IBKR" {
		t.Fatalf("UsingFallback=%v SourceName=%q, want the primary", fb.UsingFallback(), fb.SourceName())
	}
	if primary.disconnectCalls != 0 || fallback.connectCalls != 0 {
		t.Fatalf("primary disconnects=%d fallback connects=%d, want 0/0", primary.disconnectCalls, fallback.connectCalls)
	}
}

// A failed primary Connect is never probed.
func TestFallbackBroker_ProbeSkippedWhenPrimaryConnectFails(t *testing.T) {
	primary := &probingBroker{fakeBroker: fakeBroker{name: "ibkr", connectErr: errors.New("connection refused")}}
	fb := NewFallbackBroker(primary, &fakeBroker{name: "yfinance"})

	if err := fb.Connect(context.Background()); err != nil {
		t.Fatalf("Connect = %v", err)
	}
	if primary.probeCalls != 0 {
		t.Fatalf("probe calls = %d, want 0", primary.probeCalls)
	}
	if !fb.UsingFallback() {
		t.Fatal("expected fallback")
	}
}

// #41 still holds through the probe: a caller who cancels while the probe is
// waiting gets the cancellation back, not a silent downgrade to delayed data.
func TestFallbackBroker_CtxCancelDuringProbeIsNotAFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	primary := &probingBroker{fakeBroker: fakeBroker{name: "ibkr"}}
	primary.probeHook = cancel
	primary.probeErr = context.Canceled
	fallback := &fakeBroker{name: "yfinance"}
	fb := NewFallbackBroker(primary, fallback)

	err := fb.Connect(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Connect = %v, want context.Canceled", err)
	}
	if fallback.connectCalls != 0 {
		t.Fatalf("fallback was connected after cancellation (%d calls)", fallback.connectCalls)
	}
	if primary.disconnectCalls == 0 {
		t.Fatal("primary must be released when Connect gives up")
	}
	if fb.IsConnected() {
		t.Fatal("broker reports connected after a cancelled Connect")
	}
}
