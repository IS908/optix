package webui

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IS908/optix/internal/broker"
	"github.com/IS908/optix/pkg/model"
)

// ─── mock broker ──────────────────────────────────────────────────────────────

// mockBroker implements broker.Broker for testing without touching the network.
type mockBroker struct {
	mu           sync.Mutex
	connected    bool
	connectErr   error
	connectCalls int32
	disconnCalls int32
}

func (m *mockBroker) Connect(_ context.Context) error {
	atomic.AddInt32(&m.connectCalls, 1)
	if m.connectErr != nil {
		return m.connectErr
	}
	m.mu.Lock()
	m.connected = true
	m.mu.Unlock()
	return nil
}

func (m *mockBroker) Disconnect() error {
	atomic.AddInt32(&m.disconnCalls, 1)
	m.mu.Lock()
	m.connected = false
	m.mu.Unlock()
	return nil
}

func (m *mockBroker) IsConnected() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connected
}

// drop simulates TWS silently dropping the TCP connection.
func (m *mockBroker) drop() {
	m.mu.Lock()
	m.connected = false
	m.mu.Unlock()
}

func (*mockBroker) GetQuote(_ context.Context, _ string) (*model.StockQuote, error) {
	return nil, nil
}
func (*mockBroker) GetHistoricalBars(_ context.Context, _, _, _, _ string) ([]model.OHLCV, error) {
	return nil, nil
}
func (*mockBroker) GetOptionChain(_ context.Context, _ string, _ string) (*model.OptionChain, error) {
	return nil, nil
}

// Ensure compile-time satisfaction of broker.Broker.
var _ broker.Broker = (*mockBroker)(nil)

// fallbackMock is a connected broker that reports it is running on the degraded
// (yfinance) fallback source, so it exercises the pool's IBKR switchback path
// without needing a real *broker.FallbackBroker.
type fallbackMock struct{ mockBroker }

func (*fallbackMock) UsingFallback() bool { return true }

var _ fallbackReporter = (*fallbackMock)(nil)

// liveMock is a connected broker that reports it is NOT on the fallback (i.e.
// live on IBKR), used to exercise the backoff-clearing branch.
type liveMock struct{ mockBroker }

func (*liveMock) UsingFallback() bool { return false }

// testClock is a race-free injectable clock. The pool's health-checker goroutine
// may read it concurrently with a test advancing it, so the time is held in an
// atomic rather than a plain field.
type testClock struct{ nanos atomic.Int64 }

func newTestClock(t time.Time) *testClock {
	c := &testClock{}
	c.nanos.Store(t.UnixNano())
	return c
}

func (c *testClock) now() time.Time          { return time.Unix(0, c.nanos.Load()) }
func (c *testClock) advance(d time.Duration) { c.nanos.Add(int64(d)) }

// ─── factory helpers ──────────────────────────────────────────────────────────

// alwaysConnectedFactory returns a brokerFactory that creates a new already-
// connected mockBroker on every call and increments *created.
func alwaysConnectedFactory(created *int32) brokerFactory {
	return func(_ context.Context, _ int64) (broker.Broker, error) {
		atomic.AddInt32(created, 1)
		return &mockBroker{connected: true}, nil
	}
}

// sequentialFactory returns a brokerFactory that hands out the provided mocks
// in order and calls Connect() on each one (mirroring the real factory).
func sequentialFactory(mocks []*mockBroker) brokerFactory {
	var idx int32
	return func(ctx context.Context, _ int64) (broker.Broker, error) {
		i := int(atomic.AddInt32(&idx, 1)) - 1
		if i >= len(mocks) {
			return nil, fmt.Errorf("sequentialFactory: exhausted (index %d)", i)
		}
		m := mocks[i]
		if err := m.Connect(ctx); err != nil {
			return nil, err
		}
		return m, nil
	}
}

// errorFactory returns a brokerFactory that always fails to connect.
func errorFactory() brokerFactory {
	return func(_ context.Context, _ int64) (broker.Broker, error) {
		return nil, fmt.Errorf("intentional connect failure")
	}
}

// ─── tests ────────────────────────────────────────────────────────────────────

// TestPoolConcurrentLimit verifies the semaphore: at most cap() goroutines can
// hold a slot simultaneously no matter how many callers compete.
func TestPoolConcurrentLimit(t *testing.T) {
	const poolSize = 3
	const goroutines = 12

	var created int32
	pool := newBrokerPool(poolSize, alwaysConnectedFactory(&created))
	defer pool.close()

	var (
		activeNow  int64
		peakActive int64
		peakMu     sync.Mutex
		wg         sync.WaitGroup
		barrier    sync.WaitGroup
	)
	barrier.Add(goroutines)

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			barrier.Done()
			barrier.Wait() // all goroutines release at the same instant

			conn, err := pool.acquire(context.Background())
			if err != nil {
				t.Errorf("acquire error: %v", err)
				return
			}
			cur := atomic.AddInt64(&activeNow, 1)
			peakMu.Lock()
			if cur > peakActive {
				peakActive = cur
			}
			peakMu.Unlock()

			time.Sleep(20 * time.Millisecond) // hold the slot briefly

			atomic.AddInt64(&activeNow, -1)
			pool.release(conn, true)
		}()
	}
	wg.Wait()

	if peakActive > int64(poolSize) {
		t.Errorf("peak concurrent holders = %d, exceeded pool size %d", peakActive, poolSize)
	}
}

// TestPoolClientIDsUnique verifies that all slots carry distinct ClientIDs in
// the range [poolClientIDBase, poolClientIDBase+size).
func TestPoolClientIDsUnique(t *testing.T) {
	const poolSize = 5
	var created int32
	pool := newBrokerPool(poolSize, alwaysConnectedFactory(&created))
	defer pool.close()

	ctx := context.Background()
	conns := make([]*pooledConn, poolSize)
	for i := range conns {
		c, err := pool.acquire(ctx)
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		conns[i] = c
	}

	seen := make(map[int64]bool, poolSize)
	for i, c := range conns {
		if seen[c.id] {
			t.Errorf("slot %d: duplicate ClientID %d", i, c.id)
		}
		seen[c.id] = true
		if c.id < poolClientIDBase || c.id >= int64(poolClientIDBase+poolSize) {
			t.Errorf("slot %d: ClientID %d out of range [%d, %d)",
				i, c.id, poolClientIDBase, poolClientIDBase+poolSize)
		}
		pool.release(c, true)
	}
}

// TestPoolContextCancelOnExhaustion verifies that acquire returns an error when
// the pool is full and the caller's context is cancelled.
func TestPoolContextCancelOnExhaustion(t *testing.T) {
	var created int32
	pool := newBrokerPool(1, alwaysConnectedFactory(&created))
	defer pool.close()

	// Exhaust the single slot.
	held, err := pool.acquire(context.Background())
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer pool.release(held, true)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err = pool.acquire(ctx)
	if err == nil {
		t.Fatal("expected error when pool exhausted and context timed out, got nil")
	}
}

// TestPoolReleaseUnhealthyTriggersReconnect verifies that releasing a slot with
// healthy=false causes an async reconnect (factory called again) before the
// slot re-enters the pool.
func TestPoolReleaseUnhealthyTriggersReconnect(t *testing.T) {
	var created int32
	pool := newBrokerPool(1, alwaysConnectedFactory(&created))
	defer pool.close()

	ctx := context.Background()

	// Acquire — factory creates broker #1.
	conn, err := pool.acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	firstID := conn.id

	// Release as unhealthy → async reconnect.
	pool.release(conn, false)

	// Wait for the slot to return to the pool.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if pool.available() == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pool.available() != 1 {
		t.Fatal("slot not returned to pool after async reconnect timeout")
	}

	// Re-acquire and confirm it's healthy with the same ClientID.
	conn2, err := pool.acquire(ctx)
	if err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	if !conn2.isConnected() {
		t.Error("slot not healthy after async reconnect")
	}
	if conn2.id != firstID {
		t.Errorf("ClientID changed after reconnect: was %d, now %d", firstID, conn2.id)
	}
	pool.release(conn2, true)

	// Factory must have been invoked at least twice.
	if atomic.LoadInt32(&created) < 2 {
		t.Errorf("factory called %d times, want ≥ 2 (lazy init + reconnect)", created)
	}
}

// TestPoolHealthCheckReconnectsDropped verifies that checkIdleConnections
// reconnects a slot whose broker has silently disconnected (TCP zombie / TWS restart).
func TestPoolHealthCheckReconnectsDropped(t *testing.T) {
	mock0 := &mockBroker{}
	mock1 := &mockBroker{}
	pool := newBrokerPool(1, sequentialFactory([]*mockBroker{mock0, mock1}))
	defer pool.close()

	ctx := context.Background()

	// Warm up: acquire so mock0 is created, then release back to the pool.
	conn, err := pool.acquire(ctx)
	if err != nil {
		t.Fatalf("initial acquire: %v", err)
	}
	pool.release(conn, true)

	// Simulate TWS dropping the connection silently (no callback to app layer).
	mock0.drop()
	if mock0.IsConnected() {
		t.Fatal("mock0 should be disconnected after drop()")
	}

	// Manually invoke the health checker (avoids waiting 30 s for the ticker).
	pool.checkIdleConnections()

	// checkIdleConnections calls reconnect synchronously in the test goroutine.
	// Give it a tiny moment for the goroutine-free path to complete.
	time.Sleep(20 * time.Millisecond)

	// The slot should now be healthy.
	conn2, err := pool.acquire(ctx)
	if err != nil {
		t.Fatalf("acquire after health check: %v", err)
	}
	if !conn2.isConnected() {
		t.Error("slot not healthy after checkIdleConnections")
	}
	pool.release(conn2, true)

	// mock1 was the replacement broker — it must have been connected.
	if atomic.LoadInt32(&mock1.connectCalls) == 0 {
		t.Error("mock1.connectCalls == 0: health check did not trigger reconnect via factory")
	}
}

// TestPoolSwitchbackBackoff verifies that when a slot is stuck on the yfinance
// fallback (IBKR unreachable), the health checker does NOT re-attempt the IBKR
// switchback on every cycle — it backs off exponentially. This prevents the
// reconnect storm that hammers TWS's 32-connection limit and repeatedly drives
// the racy ibapi connect/teardown path (see #171).
func TestPoolSwitchbackBackoff(t *testing.T) {
	var created int32
	// Factory always returns a broker that reports it's on the degraded fallback,
	// so every switchback attempt "fails" to reach IBKR and stays on fallback.
	factory := func(_ context.Context, _ int64) (broker.Broker, error) {
		atomic.AddInt32(&created, 1)
		return &fallbackMock{mockBroker{connected: true}}, nil
	}

	clock := newTestClock(time.Unix(1_700_000_000, 0))
	pool := newBrokerPoolWithClock(1, factory, clock.now)
	defer pool.close()

	// Warm up: acquire creates broker #1 (on fallback), release back to pool.
	conn, err := pool.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	pool.release(conn, true)
	base := atomic.LoadInt32(&created) // factory calls so far (lazy init)

	// First health cycle: nextRetry is unset → switchback attempt fires once,
	// then sets a backoff window of backoffFor(1) from now.
	pool.checkIdleConnections()
	if got := atomic.LoadInt32(&created) - base; got != 1 {
		t.Fatalf("first health cycle: switchback attempts = %d, want 1", got)
	}

	// Within the backoff window: no further attempts, no matter how many health
	// cycles run (this is the storm that #171 must prevent).
	clock.advance(backoffFor(1) - time.Second)
	for i := 0; i < 3; i++ {
		pool.checkIdleConnections()
	}
	if got := atomic.LoadInt32(&created) - base; got != 1 {
		t.Fatalf("during backoff window: switchback attempts = %d, want 1 (no storm)", got)
	}

	// Once the backoff window elapses, exactly one more attempt is allowed.
	clock.advance(2 * time.Second) // now past nextRetry
	pool.checkIdleConnections()
	if got := atomic.LoadInt32(&created) - base; got != 2 {
		t.Fatalf("after backoff elapsed: switchback attempts = %d, want 2", got)
	}
}

// TestBackoffFor verifies the exponential schedule and that it saturates at the
// cap rather than overflowing.
func TestBackoffFor(t *testing.T) {
	cases := []struct {
		failCount int
		want      time.Duration
	}{
		{-1, 0},
		{0, 0},
		{1, 2 * healthCheckInterval},  // 60s
		{2, 4 * healthCheckInterval},  // 120s
		{3, 8 * healthCheckInterval},  // 240s
		{4, 16 * healthCheckInterval}, // 480s
		{5, maxReconnectBackoff},      // 960s ≥ 900s cap → capped
		{6, maxReconnectBackoff},
		{100, maxReconnectBackoff}, // no overflow, stays capped
	}
	for _, c := range cases {
		if got := backoffFor(c.failCount); got != c.want {
			t.Errorf("backoffFor(%d) = %v, want %v", c.failCount, got, c.want)
		}
	}
}

// TestPoolSwitchbackRecoveryStampsConnectedSince verifies the recovery half of
// trackReconnectOutcome: once a slot reconnects live on IBKR (not on the
// fallback), its dwell timer starts so a subsequent stable health cycle can
// clear the backoff (#176). Note that backoff is NOT cleared on the immediate
// success; it requires dwellWindow of stable connection — see
// TestPoolBackoffClearsAfterDwell.
func TestPoolSwitchbackRecoveryStampsConnectedSince(t *testing.T) {
	// First reconnect lands on fallback; the second comes back live on IBKR.
	var calls int32
	factory := func(_ context.Context, _ int64) (broker.Broker, error) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			return &fallbackMock{mockBroker{connected: true}}, nil
		}
		return &liveMock{mockBroker{connected: true}}, nil
	}

	clock := newTestClock(time.Unix(1_700_000_000, 0))
	pool := newBrokerPoolWithClock(1, factory, clock.now)
	defer pool.close()

	conn, err := pool.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	pool.release(conn, true)

	pool.checkIdleConnections()
	// Switchback fired and produced a live mock. failCount was never grown (no
	// failure occurred), so it stays 0. connectedSince must now be stamped so
	// the dwell timer can run on subsequent cycles.
	if conn.connectedSince.IsZero() {
		t.Errorf("connectedSince not stamped after live-IBKR reconnect")
	}
}

// TestPoolBackoffClearsAfterDwell verifies that a slot's backoff state clears
// only after it has held a live IBKR connection for ≥ dwellWindow. A single
// brief success must NOT clear the backoff — that was the flapping-IBKR bug
// the dwell-time fix addresses (#176).
func TestPoolBackoffClearsAfterDwell(t *testing.T) {
	clock := newTestClock(time.Unix(1_700_000_000, 0))
	// Factory always returns a live IBKR mock; the test seeds backoff state
	// directly to skip the failure setup and focus on the dwell semantics.
	pool := newBrokerPoolWithClock(1, func(_ context.Context, _ int64) (broker.Broker, error) {
		return &liveMock{mockBroker{connected: true}}, nil
	}, clock.now)
	defer pool.close()

	// Warm up: acquire creates the broker.
	conn, err := pool.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	pool.release(conn, true)
	// Seed elevated backoff state — as if a prior failure storm had grown it.
	conn.failCount = 3
	conn.nextRetry = clock.now().Add(time.Minute)
	conn.connectedSince = time.Time{} // not yet observed live

	// First healthy cycle: stamps connectedSince. Backoff NOT yet cleared.
	pool.checkIdleConnections()
	if conn.connectedSince.IsZero() {
		t.Fatalf("first healthy cycle: connectedSince not stamped")
	}
	if conn.failCount != 3 || conn.nextRetry.IsZero() {
		t.Errorf("first cycle (no dwell yet): failCount=%d nextRetry=%v, want 3/non-zero",
			conn.failCount, conn.nextRetry)
	}

	// Advance by less than dwellWindow → no clear yet.
	clock.advance(dwellWindow - time.Second)
	pool.checkIdleConnections()
	if conn.failCount != 3 {
		t.Errorf("within dwell window: failCount=%d, want 3 (not cleared yet)", conn.failCount)
	}

	// Advance past dwellWindow → backoff clears.
	clock.advance(2 * time.Second)
	pool.checkIdleConnections()
	if conn.failCount != 0 || !conn.nextRetry.IsZero() {
		t.Errorf("after dwell elapsed: failCount=%d nextRetry=%v, want 0/zero",
			conn.failCount, conn.nextRetry)
	}
}

// TestPoolFlappingDoesNotClearBackoff verifies the load-bearing claim of #176:
// a flapping IBKR (handshake-then-drop) cannot use a single brief success to
// reset the backoff growth. The slot must stay stable for ≥ dwellWindow before
// the backoff relaxes.
func TestPoolFlappingDoesNotClearBackoff(t *testing.T) {
	clock := newTestClock(time.Unix(1_700_000_000, 0))
	pool := newBrokerPoolWithClock(1, func(_ context.Context, _ int64) (broker.Broker, error) {
		return &liveMock{mockBroker{connected: true}}, nil
	}, clock.now)
	defer pool.close()

	conn, err := pool.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	pool.release(conn, true)
	// Seed elevated backoff state.
	conn.failCount = 3
	conn.nextRetry = clock.now().Add(time.Minute)

	// Healthy cycle: stamps connectedSince (no clear yet — dwell not elapsed).
	pool.checkIdleConnections()

	// Simulate flap — the connection drops before dwell elapses. We mimic this
	// by zeroing connectedSince (what trackReconnectOutcome does after a failed
	// reconnect) without advancing the clock past dwellWindow.
	conn.connectedSince = time.Time{}

	// Subsequent healthy cycle (still within what would have been the dwell):
	// connectedSince is re-stamped fresh — the dwell timer restarts. Backoff
	// must NOT have cleared.
	clock.advance(dwellWindow / 2)
	pool.checkIdleConnections()
	if conn.failCount != 3 {
		t.Errorf("after flap reset: failCount=%d, want 3 (not cleared by brief success)", conn.failCount)
	}
}

// TestPoolUnhealthyReconnectGatedByBackoff verifies the second half of #176:
// the genuine-unhealthy reconnect path now respects the backoff schedule, so a
// repeatedly-failing ping doesn't drive a reconnect every 30s cycle.
func TestPoolUnhealthyReconnectGatedByBackoff(t *testing.T) {
	var created int32
	clock := newTestClock(time.Unix(1_700_000_000, 0))
	// Factory always succeeds with a live mock; the test forces the slot into
	// an unhealthy backoff state directly via field manipulation (avoiding the
	// release-async race a disconnected-from-factory setup would introduce).
	pool := newBrokerPoolWithClock(1, func(_ context.Context, _ int64) (broker.Broker, error) {
		atomic.AddInt32(&created, 1)
		return &liveMock{mockBroker{connected: true}}, nil
	}, clock.now)
	defer pool.close()

	// Acquire + release cleanly to lazy-init the slot (1 factory call).
	conn, err := pool.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	pool.release(conn, true)
	base := atomic.LoadInt32(&created)

	// Force the slot into a backoff window AND make it unhealthy by clearing
	// the broker's connected state directly. The slot owns its fields here
	// (it was just released back to avail; nothing else touches it because the
	// background ticker doesn't fire during this test).
	conn.failCount = 2
	conn.nextRetry = clock.now().Add(time.Hour)
	if mb, ok := conn.b.(*liveMock); ok {
		mb.drop()
	}

	// Run several health-checker cycles within the backoff window.
	for i := 0; i < 5; i++ {
		pool.checkIdleConnections()
		clock.advance(healthCheckInterval)
	}
	if got := atomic.LoadInt32(&created) - base; got != 0 {
		t.Errorf("within backoff window: %d unhealthy reconnects, want 0 (gate must block them)", got)
	}
}

// TestPoolHealthyIBKRNeverSwitchesBack verifies that a slot already live on IBKR
// (not on the fallback) is never reconnected by the health checker, no matter
// how many cycles run — the switchback short-circuits on UsingFallback()==false.
func TestPoolHealthyIBKRNeverSwitchesBack(t *testing.T) {
	var created int32
	factory := func(_ context.Context, _ int64) (broker.Broker, error) {
		atomic.AddInt32(&created, 1)
		return &liveMock{mockBroker{connected: true}}, nil
	}

	clock := newTestClock(time.Unix(1_700_000_000, 0))
	pool := newBrokerPoolWithClock(1, factory, clock.now)
	defer pool.close()

	conn, err := pool.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	pool.release(conn, true)
	base := atomic.LoadInt32(&created)

	for i := 0; i < 5; i++ {
		clock.advance(healthCheckInterval)
		pool.checkIdleConnections()
	}
	if got := atomic.LoadInt32(&created) - base; got != 0 {
		t.Errorf("healthy IBKR slot: reconnect attempts = %d, want 0", got)
	}
}

// TestPoolLazyInit verifies that connections are created lazily on first acquire
// (not at pool construction time).
func TestPoolLazyInit(t *testing.T) {
	var created int32
	pool := newBrokerPool(4, alwaysConnectedFactory(&created))
	defer pool.close()

	if n := atomic.LoadInt32(&created); n != 0 {
		t.Fatalf("expected 0 factory calls at construction, got %d", n)
	}

	conn, err := pool.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if n := atomic.LoadInt32(&created); n != 1 {
		t.Errorf("expected 1 factory call after first acquire, got %d", n)
	}
	if !conn.isConnected() {
		t.Error("acquired slot not connected")
	}
	pool.release(conn, true)
}

// TestPoolConnectFailurePreservesCapacity verifies that when acquire fails because
// the factory errors, the slot is returned to the pool (capacity is preserved).
func TestPoolConnectFailurePreservesCapacity(t *testing.T) {
	pool := newBrokerPool(1, errorFactory())
	defer pool.close()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	_, err := pool.acquire(ctx)
	if err == nil {
		t.Fatal("expected error from errorFactory, got nil")
	}

	if pool.available() != 1 {
		t.Errorf("pool.available() = %d after failed acquire, want 1", pool.available())
	}
}

// TestPoolCapDefaults verifies cap() and that size ≤ 0 falls back to defaultPoolSize.
func TestPoolCapDefaults(t *testing.T) {
	var created int32
	f := alwaysConnectedFactory(&created)

	pDefault := newBrokerPool(0, f)
	defer pDefault.close()
	if pDefault.cap() != defaultPoolSize {
		t.Errorf("size=0: cap=%d, want %d (defaultPoolSize)", pDefault.cap(), defaultPoolSize)
	}

	p3 := newBrokerPool(3, f)
	defer p3.close()
	if p3.cap() != 3 {
		t.Errorf("size=3: cap=%d, want 3", p3.cap())
	}
}

// ─── #196 follow-up: close() must not hang on a wedged Disconnect ─────────

// hangingMock is a connected broker whose Disconnect blocks until release is
// closed — simulating ibapi's Disconnect hanging against a wedged/unresponsive
// IB Gateway, the exact risk disconnectTimeout exists to bound.
type hangingMock struct {
	mockBroker
	release chan struct{}
}

func newHangingMock() *hangingMock {
	return &hangingMock{
		mockBroker: mockBroker{connected: true},
		release:    make(chan struct{}),
	}
}

func (m *hangingMock) Disconnect() error {
	<-m.release
	return m.mockBroker.Disconnect()
}

// TestPoolCloseBoundedByDisconnectTimeoutOnHungSlot verifies that close()
// returns within roughly disconnectTimeout even when one slot's Disconnect
// hangs indefinitely, and that the hung slot does not block other slots
// from being disconnected. Pre-#196-followup, close() disconnected slots
// serially with no timeout, so a single wedged slot would hang close() (and
// by extension optix server's entire graceful shutdown) forever.
func TestPoolCloseBoundedByDisconnectTimeoutOnHungSlot(t *testing.T) {
	saved := disconnectTimeout
	disconnectTimeout = 30 * time.Millisecond
	t.Cleanup(func() { disconnectTimeout = saved })

	hung := newHangingMock()
	fast := &mockBroker{connected: true}
	var calls int32
	factory := func(_ context.Context, _ int64) (broker.Broker, error) {
		if atomic.AddInt32(&calls, 1) == 1 {
			return hung, nil
		}
		return fast, nil
	}

	pool := newBrokerPool(2, factory)
	ctx := context.Background()
	c1, err := pool.acquire(ctx)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	c2, err := pool.acquire(ctx)
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}
	pool.release(c1, true)
	pool.release(c2, true)
	t.Cleanup(func() { close(hung.release) }) // unblock the abandoned Disconnect so it doesn't leak past the test

	start := time.Now()
	done := make(chan struct{})
	go func() {
		pool.close()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pool.close() did not return within 2s despite a hung Disconnect — should be bounded by disconnectTimeout")
	}

	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("pool.close() took %s, want roughly disconnectTimeout (%s) — a hung slot must not serialize behind/ahead of healthy slots without a bound", elapsed, disconnectTimeout)
	}
	if n := atomic.LoadInt32(&fast.disconnCalls); n != 1 {
		t.Errorf("fast slot disconnCalls = %d, want 1 — a hung slot must not block other slots from being disconnected", n)
	}
}

// TestPoolCloseBoundedWhenSlotMutexHeldByInFlightReconnect is the #196
// Round 3 regression test. reconnect() (above) holds conn.mu for up to
// reconnectTimeout (15s) while dialing, and that lock can legitimately be
// held at shutdown time by an in-flight reconnect — e.g. release()'s async
// post-request reconnect goroutine, which runs decoupled from any HTTP
// request's own lifecycle and can still be mid-dial when the server is
// asked to shut down.
//
// Pre-Round-3, close()'s snapshot-and-clear (c.mu.Lock/read/nil-out/Unlock)
// ran in the OUTER loop, sequentially, one slot at a time, before any
// per-slot goroutine was spawned — so a slot whose mutex was held at
// shutdown time blocked close() ENTIRELY on that lock, before the per-slot
// disconnectTimeout race for ANY slot (not just the stuck one) even began.
// That reintroduced exactly the "healthy shutdown gets force-killed"
// failure #196 targets, just moved one step earlier than Round 2's fix
// addressed.
//
// This test holds one slot's mutex directly (simulating an in-flight
// reconnect) for the whole test and asserts close() still (a) returns
// within closeTimeout despite the held lock, and (b) still disconnects the
// OTHER, unlocked slot in the meantime — proving the stuck slot doesn't
// block the rest of the pool, not just that close() eventually gives up.
//
// On Round 2 code (locking in the outer loop, no overall closeTimeout) this
// test fails: close() blocks on the held mutex for as long as the test
// keeps it locked, well past the 2s assertion deadline below.
//
// Deliberately does NOT shrink/restore disconnectTimeout (unlike
// TestPoolCloseBoundedByDisconnectTimeoutOnHungSlot above) and deliberately
// NEVER unlocks c1.mu. Both choices trace back to the same hazard, caught by
// -race during development of this test: once c1.mu is released, close()'s
// abandoned per-slot goroutine for c1 resumes and reads the package-level
// disconnectTimeout var to build its own timeout race — and there is no
// happens-before edge available to safely sequence that read against a
// var-restore in this test's own cleanup (whether via disconnCalls polling,
// a fixed sleep, or cleanup ordering: none of those establish a real
// happens-before relationship, they just make the race very unlikely to be
// *observed*, which is exactly what bit this test the first time). The
// simplest correct fix is to never unlock c1.mu at all — its per-slot
// goroutine (and the trivial mutex + mock broker it references) is
// permanently parked on c1.mu.Lock() for the remaining lifetime of the test
// binary, which is harmless (no CPU spin, touches no other test's state)
// and faithfully mirrors the real-world worst case this test guards against
// (a reconnect() that never returns because the gateway is genuinely
// wedged). closeTimeout is the only var this test touches, and its read
// happens strictly inside pool.close() before that call returns, which this
// test always awaits (via the done channel below) before reaching its own
// cleanup — so restoring closeTimeout there is race-free by construction.
func TestPoolCloseBoundedWhenSlotMutexHeldByInFlightReconnect(t *testing.T) {
	savedClose := closeTimeout
	closeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { closeTimeout = savedClose })

	brokerA := &mockBroker{connected: true} // slot to be "stuck" (mutex held)
	brokerB := &mockBroker{connected: true} // slot that must still get disconnected
	var calls int32
	factory := func(_ context.Context, _ int64) (broker.Broker, error) {
		if atomic.AddInt32(&calls, 1) == 1 {
			return brokerA, nil
		}
		return brokerB, nil
	}

	pool := newBrokerPool(2, factory)
	ctx := context.Background()
	c1, err := pool.acquire(ctx)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	c2, err := pool.acquire(ctx)
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}
	pool.release(c1, true)
	pool.release(c2, true)

	// Simulate slot c1 being mid-reconnect: hold its mutex directly, the way
	// reconnect() does for up to reconnectTimeout while dialing. Never
	// unlocked — see the doc comment above for why.
	c1.mu.Lock()

	start := time.Now()
	done := make(chan struct{})
	go func() {
		pool.close()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pool.close() did not return within 2s despite an unrelated slot's mutex being held — should be bounded by closeTimeout, not the held lock")
	}

	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("pool.close() took %s, want roughly closeTimeout (%s) — a slot's held mutex must not block close() itself", elapsed, closeTimeout)
	}
	if n := atomic.LoadInt32(&brokerB.disconnCalls); n != 1 {
		t.Errorf("unlocked slot disconnCalls = %d, want 1 — a slot whose mutex is held elsewhere must not block other slots from being disconnected during close()", n)
	}
	if n := atomic.LoadInt32(&brokerA.disconnCalls); n != 0 {
		t.Errorf("locked slot disconnCalls = %d, want 0 — its goroutine must still be waiting on the held mutex, not somehow past it", n)
	}
}

// A connection whose broker reported ErrUnresponsive still has its socket
// open, but must not go straight back into the pool (#226).
func TestPooledConnUsableAfter(t *testing.T) {
	live := &pooledConn{b: &mockBroker{connected: true}}
	dead := &pooledConn{b: &mockBroker{connected: false}}
	unresponsive := fmt.Errorf("get quote AAPL: %w", fmt.Errorf("GetHistoricalBars AAPL: %w", broker.ErrUnresponsive))

	if !live.usableAfter(errors.New("no security definition")) {
		t.Error("an ordinary request error on a live connection must keep it in the pool")
	}
	if live.usableAfter(unresponsive) {
		t.Error("a connection that reported ErrUnresponsive must be reconnected, not reused")
	}
	if dead.usableAfter(errors.New("boom")) {
		t.Error("a disconnected connection is never usable")
	}
	// A server-imposed budget ran out on a connection that still looks
	// connected: the 10s quote budget is shorter than the 15s a silent Gateway
	// needs to report ErrUnresponsive, so the deadline is the only signal.
	if live.usableAfter(fmt.Errorf("get quote AAPL: %w", context.DeadlineExceeded)) {
		t.Error("a connection that ran out a server-side deadline must be reconnected")
	}
	// The caller going away says nothing about the broker.
	if !live.usableAfter(fmt.Errorf("get quote AAPL: %w", context.Canceled)) {
		t.Error("a cancelled request must not cost the pool a reconnect")
	}
}

// onFallbackBroker reports that it is serving from the fallback source.
type onFallbackBroker struct{ mockBroker }

func (b *onFallbackBroker) UsingFallback() bool { return true }

// A slow quote on a slot that is already on Yahoo must not redial IBKR:
// switching back is the health checker's job, with its backoff.
func TestPooledConnUsableAfterOnFallbackSlot(t *testing.T) {
	slot := &pooledConn{b: &onFallbackBroker{mockBroker{connected: true}}}
	if !slot.usableAfter(fmt.Errorf("get quote AAPL: %w", context.DeadlineExceeded)) {
		t.Error("a deadline on a fallback slot must not trigger a reconnect")
	}
	if slot.usableAfter(fmt.Errorf("get quote AAPL: %w", broker.ErrUnresponsive)) {
		t.Error("ErrUnresponsive always means reconnect")
	}
}

// slowBroker answers every quote, slowly — a healthy broker, not a stalled one.
type slowBroker struct {
	quoteMockBroker
	delay time.Duration
}

func (b *slowBroker) GetQuote(ctx context.Context, sym string) (*model.StockQuote, error) {
	select {
	case <-time.After(b.delay):
		return b.quoteMockBroker.GetQuote(ctx, sym)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// A watchlist too long for the batch budget on a healthy broker: the symbols
// that did not fit fail on the batch deadline, and that is not the broker's
// fault — the slot must stay in the pool as it is.
func TestLongWatchlistOnHealthyBrokerDoesNotReconnect(t *testing.T) {
	var connects int32
	s := newTestServer(t)
	s.brokerPool.close()
	s.brokerPool = newBrokerPool(1, func(_ context.Context, _ int64) (broker.Broker, error) {
		atomic.AddInt32(&connects, 1)
		return &slowBroker{quoteMockBroker: quoteMockBroker{mockBroker: mockBroker{connected: true}}, delay: 60 * time.Millisecond}, nil
	})
	t.Cleanup(s.brokerPool.close)
	symbols := make([]string, 20)
	for i := range symbols {
		symbols[i] = fmt.Sprintf("SYM%02d", i)
	}
	addWatchlistSymbols(t, s, symbols...)

	// 20 symbols, 5 at a time, 60ms each = 240ms of work in a 150ms budget.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	resp, err := s.doFetchQuickQuotes(ctx)
	if err != nil {
		t.Fatalf("doFetchQuickQuotes: %v", err)
	}
	if n := len(resp.Quotes); n == 0 || n == len(symbols) {
		t.Fatalf("got %d of %d quotes; the test needs the budget to run out part-way", n, len(symbols))
	}
	time.Sleep(300 * time.Millisecond) // an (unwanted) async reconnect would land by now
	if n := atomic.LoadInt32(&connects); n != 1 {
		t.Fatalf("broker created %d times: a healthy slot was reconnected because the batch budget ran out", n)
	}
}

// stallingBroker never answers a quote: it waits for the caller's ctx, as a
// Gateway that is connected but silent does from the pool's point of view.
type stallingBroker struct {
	quoteMockBroker
}

func (b *stallingBroker) GetQuote(ctx context.Context, _ string) (*model.StockQuote, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A quote that runs out the server's own budget on a still-connected broker
// sends that pool slot through reconnect instead of back into rotation — on
// both the single-symbol and the watchlist path (#226).
func TestStalledQuoteSendsPoolSlotThroughReconnect(t *testing.T) {
	oldBudget := quoteFetchTimeout
	quoteFetchTimeout = 80 * time.Millisecond
	t.Cleanup(func() { quoteFetchTimeout = oldBudget })

	newServer := func(t *testing.T) (*Server, *int32) {
		var connects int32
		s := newTestServer(t)
		s.brokerPool.close()
		s.brokerPool = newBrokerPool(1, func(_ context.Context, _ int64) (broker.Broker, error) {
			atomic.AddInt32(&connects, 1)
			return &stallingBroker{quoteMockBroker{mockBroker: mockBroker{connected: true}}}, nil
		})
		t.Cleanup(s.brokerPool.close)
		return s, &connects
	}
	waitForReconnect := func(t *testing.T, connects *int32) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for atomic.LoadInt32(connects) < 2 {
			if time.Now().After(deadline) {
				t.Fatalf("broker created %d time(s): the stalled slot went back into the pool without a reconnect", atomic.LoadInt32(connects))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	t.Run("single symbol", func(t *testing.T) {
		s, connects := newServer(t)
		if _, err := s.doFetchSingleQuote(context.Background(), "AAPL"); err == nil {
			t.Fatal("expected an error from a stalled quote")
		}
		waitForReconnect(t, connects)
	})
	t.Run("watchlist", func(t *testing.T) {
		s, connects := newServer(t)
		addWatchlistSymbols(t, s, "AAPL", "MSFT")
		if _, err := s.doFetchQuickQuotes(context.Background()); err != nil {
			t.Fatalf("doFetchQuickQuotes: %v", err)
		}
		waitForReconnect(t, connects)
	})
}
