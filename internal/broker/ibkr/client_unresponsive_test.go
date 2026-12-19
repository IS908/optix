package ibkr

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IS908/optix/internal/broker"
	"github.com/IS908/optix/pkg/model"
)

// silentGateway is a TCP peer that completes the IB API handshake (server
// version + NextValidID) and then reads and discards every request without
// ever answering — the state #226 observed on a real IB Gateway: the port is
// open, Connect() succeeds, and contract-details / historical-data requests
// are simply never answered.
//
// It reports server version 200, one below ibapi's protobuf threshold (201),
// so both directions use the plain NUL-separated text framing.
type silentGateway struct {
	ln       net.Listener
	behavior gatewayBehavior

	mu    sync.Mutex
	conns []net.Conn
}

// gatewayBehavior selects how the fake Gateway departs from "handshake, then
// total silence". The zero value is the #226 state.
type gatewayBehavior struct {
	// mute: accept the TCP connection and never send the server version, so
	// even the API handshake cannot complete.
	mute bool
	// errorCode: answer every contract, option-parameter and historical
	// request with this IB error code instead of staying silent.
	errorCode string
	// answerContracts: answer contract lookups properly and stay silent on
	// everything else — a Gateway that goes quiet between two requests.
	answerContracts bool
}

func startSilentGateway(t *testing.T) *silentGateway {
	t.Helper()
	return startGateway(t, gatewayBehavior{})
}

func startGateway(t *testing.T, behavior gatewayBehavior) *silentGateway {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	g := &silentGateway{ln: ln, behavior: behavior}
	go g.serve()
	return g
}

func (g *silentGateway) port() int { return g.ln.Addr().(*net.TCPAddr).Port }

// hangUp drops the listener and every open connection, as a Gateway going
// away would.
func (g *silentGateway) hangUp() {
	_ = g.ln.Close()
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.conns {
		_ = c.Close()
	}
	g.conns = nil
}

func (g *silentGateway) serve() {
	for {
		conn, err := g.ln.Accept()
		if err != nil {
			return
		}
		g.mu.Lock()
		g.conns = append(g.conns, conn)
		g.mu.Unlock()
		go g.handle(conn)
	}
}

func frame(fields ...string) []byte {
	payload := strings.Join(fields, "\x00") + "\x00"
	out := make([]byte, 4, 4+len(payload))
	binary.BigEndian.PutUint32(out, uint32(len(payload)))
	return append(out, payload...)
}

func (g *silentGateway) handle(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)

	if g.behavior.mute {
		_, _ = io.Copy(io.Discard, r)
		return
	}

	// Client hello: "API\0" + length-prefixed "v<min>..<max>".
	head := make([]byte, 4)
	if _, err := io.ReadFull(r, head); err != nil {
		return
	}
	size := make([]byte, 4)
	if _, err := io.ReadFull(r, size); err != nil {
		return
	}
	if _, err := io.CopyN(io.Discard, r, int64(binary.BigEndian.Uint32(size))); err != nil {
		return
	}

	// Server version + connection time, then NextValidID (msg 9, version 1).
	if _, err := conn.Write(frame("200", "20261219 00:14:00 EST")); err != nil {
		return
	}
	if _, err := conn.Write(frame("9", "1", "1")); err != nil {
		return
	}

	if g.behavior.errorCode == "" && !g.behavior.answerContracts {
		// From here on: accept everything, answer nothing.
		_, _ = io.Copy(io.Discard, r)
		return
	}

	for {
		if _, err := io.ReadFull(r, size); err != nil {
			return
		}
		payload := make([]byte, binary.BigEndian.Uint32(size))
		if _, err := io.ReadFull(r, payload); err != nil {
			return
		}
		f := strings.Split(string(payload), "\x00")
		var reqID string
		switch f[0] {
		case "9": // REQ_CONTRACT_DATA: msgID, version, reqID, ...
			reqID = f[2]
			if g.behavior.answerContracts {
				// CONTRACT_DATA (10): reqID, symbol, secType, two last-trade-date
				// fields, strike, right, exchange, currency, localSymbol,
				// marketName, tradingClass, conID, minTick, then the rest of the
				// record left empty. CONTRACT_DATA_END (52) closes the lookup.
				fields := []string{"10", reqID, "SPY", "STK", "", "", "0", "", "SMART", "USD", "SPY", "NMS", "SPY", "756733", "0.01"}
				fields = append(fields, make([]string, 80)...)
				_, _ = conn.Write(frame(fields...))
				_, _ = conn.Write(frame("52", "1", reqID))
				continue
			}
		case "20", "78": // REQ_HISTORICAL_DATA / REQ_SEC_DEF_OPT_PARAMS: msgID, reqID, ...
			reqID = f[1]
		default:
			continue
		}
		if g.behavior.errorCode == "" {
			continue
		}
		// ERR_MSG (4): reqID, code, message, advancedOrderRejectJson, errorTime.
		_, _ = conn.Write(frame("4", reqID, g.behavior.errorCode, "simulated error", "", "0"))
	}
}

// connectToSilentGateway returns a connected client whose reply windows are
// short enough for a unit test.
func connectToSilentGateway(t *testing.T) *Client {
	t.Helper()
	return connectToGateway(t, gatewayBehavior{})
}

func connectToGateway(t *testing.T, behavior gatewayBehavior) *Client {
	t.Helper()
	g := startGateway(t, behavior)
	c := New(Config{Host: "127.0.0.1", Port: g.port(), ClientID: 7})
	c.requestTimeout = 150 * time.Millisecond
	c.historicalTimeout = 200 * time.Millisecond
	c.probeTimeout = 150 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		g.hangUp()
		t.Fatalf("Connect to silent gateway: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Disconnect()
		g.hangUp()
	})
	if !c.IsConnected() {
		t.Fatal("client not connected after handshake")
	}
	return c
}

// within fails the test if fn has not returned after limit — the regression
// this file guards against is a call that never returns at all.
func within(t *testing.T, limit time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("%s did not return within %s (hung)", what, limit)
	}
}

func TestGetOptionChainReturnsUnresponsiveAgainstSilentGateway(t *testing.T) {
	c := connectToSilentGateway(t)

	var err error
	within(t, 3*time.Second, "GetOptionChain", func() {
		// context.Background(): exactly what the CLI passes.
		_, err = c.GetOptionChain(context.Background(), "AAPL", "")
	})
	if !errors.Is(err, broker.ErrUnresponsive) {
		t.Fatalf("GetOptionChain error = %v, want broker.ErrUnresponsive", err)
	}
	if !strings.Contains(err.Error(), "AAPL") {
		t.Fatalf("error should name the symbol: %v", err)
	}
}

func TestGetHistoricalBarsReturnsUnresponsiveAgainstSilentGateway(t *testing.T) {
	c := connectToSilentGateway(t)

	var err error
	within(t, 3*time.Second, "GetHistoricalBars", func() {
		_, err = c.GetHistoricalBars(context.Background(), "AAPL", "1 day", "", "")
	})
	if !errors.Is(err, broker.ErrUnresponsive) {
		t.Fatalf("GetHistoricalBars error = %v, want broker.ErrUnresponsive", err)
	}
}

// GetQuote falls back to the last daily bar when no tick arrives. That
// fallback used to wait forever, which is how `optix quote` hung in #226.
func TestQuoteFromHistoryReturnsUnresponsiveAgainstSilentGateway(t *testing.T) {
	c := connectToSilentGateway(t)
	// The quote fallback is a one-bar request and must use the short request
	// window, not the longer historical-download window.
	c.historicalTimeout = time.Hour

	var err error
	within(t, 3*time.Second, "quoteFromHistory", func() {
		_, err = c.quoteFromHistory(context.Background(), "AAPL")
	})
	if !errors.Is(err, broker.ErrUnresponsive) {
		t.Fatalf("quoteFromHistory error = %v, want broker.ErrUnresponsive", err)
	}
}

func TestProbeReportsUnresponsiveAgainstSilentGateway(t *testing.T) {
	c := connectToSilentGateway(t)

	var err error
	within(t, 3*time.Second, "Probe", func() {
		err = c.Probe(context.Background())
	})
	if !errors.Is(err, broker.ErrUnresponsive) {
		t.Fatalf("Probe error = %v, want broker.ErrUnresponsive", err)
	}
}

// A caller's own cancellation must still surface as the raw ctx error, not be
// relabelled as an unresponsive Gateway.
func TestRequestsReturnCtxErrWhenCallerCancelsFirst(t *testing.T) {
	c := connectToSilentGateway(t)
	c.requestTimeout = time.Hour
	c.historicalTimeout = time.Hour
	c.probeTimeout = time.Hour

	for name, call := range map[string]func(context.Context) error{
		"GetOptionChain": func(ctx context.Context) error {
			_, err := c.GetOptionChain(ctx, "AAPL", "")
			return err
		},
		"GetHistoricalBars": func(ctx context.Context) error {
			_, err := c.GetHistoricalBars(ctx, "AAPL", "1 day", "", "")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			var err error
			within(t, 3*time.Second, name, func() { err = call(ctx) })
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error = %v, want context.DeadlineExceeded", err)
			}
			if errors.Is(err, broker.ErrUnresponsive) {
				t.Fatalf("caller cancellation was relabelled as unresponsive: %v", err)
			}
		})
	}
}

// awaitReply is the one wait behind every single-reply request. Its outcomes
// are checked here against plain channels, including the two a fake Gateway
// cannot stage reliably: an error delivered together with the done signal,
// and the session closing while the request is pending.
func TestAwaitReply(t *testing.T) {
	ibErr := &ibAPIError{code: 200, message: "No security definition has been found for the request"}
	open := func() chan struct{} { return make(chan struct{}) }
	shut := func() chan struct{} { c := make(chan struct{}); close(c); return c }
	noErr := func() chan error { return make(chan error, 1) }
	withErr := func() chan error { c := make(chan error, 1); c <- ibErr; return c }
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	wantNil := func(t *testing.T, err error) {
		if err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
	}
	wantIBErr := func(t *testing.T, err error) {
		if !errors.Is(err, ibErr) {
			t.Fatalf("err = %v, want the IB error", err)
		}
	}

	tests := []struct {
		name   string
		ctx    context.Context
		done   func() chan struct{}
		errCh  func() chan error
		closed func() chan struct{}
		rounds int
		check  func(t *testing.T, err error)
	}{
		{name: "reply", ctx: context.Background(), done: shut, errCh: noErr, closed: open, rounds: 20, check: wantNil},
		// The wrapper delivers an error and then closes done. Both are ready
		// when the wait looks, the select picks either at random, and the
		// caller must get the error every time — never an empty success.
		{name: "error delivered together with done", ctx: context.Background(), done: shut, errCh: withErr, closed: open, rounds: 100, check: wantIBErr},
		{name: "error only", ctx: context.Background(), done: open, errCh: withErr, closed: open, rounds: 20, check: wantIBErr},
		{name: "session closed while pending", ctx: context.Background(), done: open, errCh: noErr, closed: shut, rounds: 20,
			check: func(t *testing.T, err error) {
				if !errors.Is(err, errConnectionLost) {
					t.Fatalf("err = %v, want errConnectionLost", err)
				}
				if errors.Is(err, broker.ErrUnresponsive) {
					t.Fatalf("a dropped connection must not read as connected-but-unresponsive: %v", err)
				}
			}},
		// A reply or an error that made it in before the session closed wins.
		{name: "reply, then session closed", ctx: context.Background(), done: shut, errCh: noErr, closed: shut, rounds: 100, check: wantNil},
		{name: "error, then session closed", ctx: context.Background(), done: shut, errCh: withErr, closed: shut, rounds: 100, check: wantIBErr},
		{name: "silence", ctx: context.Background(), done: open, errCh: noErr, closed: open, rounds: 1,
			check: func(t *testing.T, err error) {
				if !errors.Is(err, broker.ErrUnresponsive) {
					t.Fatalf("err = %v, want broker.ErrUnresponsive", err)
				}
			}},
		{name: "caller cancelled", ctx: cancelled, done: open, errCh: noErr, closed: open, rounds: 20,
			check: func(t *testing.T, err error) {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err = %v, want context.Canceled", err)
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i := 0; i < tt.rounds; i++ {
				tt.check(t, awaitReply(tt.ctx, 20*time.Millisecond, tt.done(), tt.errCh(), tt.closed(), "a test request"))
			}
		})
	}
}

func TestWrapReplyErrLeavesCallerCancellationBare(t *testing.T) {
	if err := wrapReplyErr("getConID AAPL", context.Canceled); err != context.Canceled {
		t.Fatalf("err = %#v, want context.Canceled itself", err)
	}
	if err := wrapReplyErr("getConID AAPL", context.DeadlineExceeded); err != context.DeadlineExceeded {
		t.Fatalf("err = %#v, want context.DeadlineExceeded itself", err)
	}
	wrapped := wrapReplyErr("getConID AAPL", &unresponsiveError{what: "x", after: time.Second})
	if !errors.Is(wrapped, broker.ErrUnresponsive) || !strings.HasPrefix(wrapped.Error(), "getConID AAPL: ") {
		t.Fatalf("err = %v, want it prefixed and still ErrUnresponsive", wrapped)
	}
}

func TestAwaitProbeReply(t *testing.T) {
	closed := make(chan struct{})
	close(closed)
	errReady := make(chan error, 1)
	errReady <- &ibAPIError{code: 200, message: "no security definition"}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name    string
		ctx     context.Context
		done    <-chan struct{}
		errCh   <-chan error
		wantErr error // nil = ready
	}{
		{name: "reply means ready", ctx: context.Background(), done: closed, errCh: make(chan error)},
		// An IB error addressed to the probe is still an answer: the Gateway is
		// processing requests, so later calls will fail fast instead of hanging.
		{name: "error reply still means ready", ctx: context.Background(), done: make(chan struct{}), errCh: errReady},
		{name: "silence is unresponsive", ctx: context.Background(), done: make(chan struct{}), errCh: make(chan error), wantErr: broker.ErrUnresponsive},
		{name: "caller cancellation wins", ctx: cancelled, done: make(chan struct{}), errCh: make(chan error), wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := awaitProbeReply(tt.ctx, 50*time.Millisecond, tt.done, tt.errCh, make(chan struct{}))
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestProbeWindow(t *testing.T) {
	const def = 5 * time.Second

	if got, ok := probeWindow(context.Background(), def); !ok || got != def {
		t.Fatalf("no deadline: got (%s, %v), want (%s, true)", got, ok, def)
	}

	far, cancelFar := context.WithTimeout(context.Background(), time.Minute)
	defer cancelFar()
	if got, ok := probeWindow(far, def); !ok || got != def {
		t.Fatalf("distant deadline: got (%s, %v), want (%s, true)", got, ok, def)
	}

	// Less budget than the default: keep the reserve so the caller's ctx is
	// still alive for the fallback broker afterwards.
	mid, cancelMid := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancelMid()
	got, ok := probeWindow(mid, def)
	if !ok || got > 4*time.Second-fallbackHandshakeReserve || got < 2*time.Second {
		t.Fatalf("mid deadline: got (%s, %v), want about 3s", got, ok)
	}

	// Too little budget to judge anything: skip the probe rather than report a
	// healthy Gateway as unresponsive.
	near, cancelNear := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancelNear()
	if _, ok := probeWindow(near, def); ok {
		t.Fatal("near deadline: probe should be skipped")
	}
}

// With too little ctx budget the probe is skipped (nil), not failed: it must
// not turn a slow-but-healthy connect into a spurious fallback.
func TestProbeSkippedWhenBudgetTooSmall(t *testing.T) {
	c := connectToSilentGateway(t)
	c.probeTimeout = 5 * time.Second

	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := c.Probe(ctx); err != nil {
		t.Fatalf("Probe with insufficient budget = %v, want nil (skipped)", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("skipped probe took %s; it should not wait", elapsed)
	}
	if ctx.Err() != nil {
		t.Fatal("skipped probe consumed the caller's ctx")
	}
}

// An explicit Disconnect right after a real connect must be free of data
// races. With ibapi <= v0.10.50 the library's own shutdown watcher called
// EClient.Disconnect concurrently with the caller's Disconnect and the two
// raced on EClient state (reset() rewriting conn while IsConnected read it);
// v0.10.53 serialises disconnects per session. Every CLI command does exactly
// this connect → use → Disconnect sequence, so run this under -race.
func TestDisconnectAfterConnectIsRaceFree(t *testing.T) {
	for i := 0; i < 20; i++ {
		g := startSilentGateway(t)
		c := New(Config{Host: "127.0.0.1", Port: g.port(), ClientID: int64(100 + i)})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := c.Connect(ctx)
		cancel()
		if err != nil {
			g.hangUp()
			t.Fatalf("round %d: Connect: %v", i, err)
		}
		if err := c.Disconnect(); err != nil {
			g.hangUp()
			t.Fatalf("round %d: Disconnect: %v", i, err)
		}
		if c.IsConnected() {
			g.hangUp()
			t.Fatalf("round %d: still connected after Disconnect", i)
		}
		// A second Disconnect is a no-op, not a hang or a panic.
		if err := c.Disconnect(); err != nil {
			g.hangUp()
			t.Fatalf("round %d: second Disconnect: %v", i, err)
		}
		g.hangUp()
	}
}

// The peer hanging up while the caller disconnects is the other way the two
// disconnect paths can overlap.
func TestDisconnectRacingPeerHangUpIsRaceFree(t *testing.T) {
	for i := 0; i < 20; i++ {
		g := startSilentGateway(t)
		c := New(Config{Host: "127.0.0.1", Port: g.port(), ClientID: int64(200 + i)})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := c.Connect(ctx)
		cancel()
		if err != nil {
			g.hangUp()
			t.Fatalf("round %d: Connect: %v", i, err)
		}
		done := make(chan struct{})
		go func() { defer close(done); g.hangUp() }()
		_ = c.Disconnect()
		<-done
		deadline := time.Now().Add(2 * time.Second)
		for c.IsConnected() && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		if c.IsConnected() {
			t.Fatalf("round %d: still connected after peer hang-up and Disconnect", i)
		}
	}
}

// A peer that accepts the socket and never sends the server version must not
// hang Connect: the transport handshake is bounded by the same window as the
// wait for NextValidID.
func TestConnectGivesUpWhenGatewayNeverSendsServerVersion(t *testing.T) {
	g := startGateway(t, gatewayBehavior{mute: true})
	t.Cleanup(g.hangUp)
	c := New(Config{Host: "127.0.0.1", Port: g.port(), ClientID: 7})
	c.handshakeTimeout = 200 * time.Millisecond

	var err error
	within(t, 3*time.Second, "Connect (no caller deadline)", func() {
		err = c.Connect(context.Background())
	})
	if err == nil {
		t.Fatal("Connect succeeded against a peer that never sent a server version")
	}
	if c.IsConnected() {
		t.Fatal("client reports connected after a failed handshake")
	}
}

// Cancelling the caller's ctx interrupts a handshake that is stuck waiting
// for the server version, well before the (default, 10s) handshake window.
func TestConnectHonoursCtxWhenGatewayNeverSendsServerVersion(t *testing.T) {
	g := startGateway(t, gatewayBehavior{mute: true})
	t.Cleanup(g.hangUp)
	c := New(Config{Host: "127.0.0.1", Port: g.port(), ClientID: 7})

	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(150*time.Millisecond, cancel)
	defer timer.Stop()
	defer cancel()
	var err error
	within(t, 3*time.Second, "Connect (ctx cancelled after 150ms)", func() {
		err = c.Connect(ctx)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// An IB error reply is an answer. It must reach the caller quickly and as the
// error it is, never as "the Gateway is not answering" after a full window.
func TestErrorReplyIsNotReportedAsUnresponsive(t *testing.T) {
	const window = 2 * time.Second
	connect := func(t *testing.T, code string) *Client {
		c := connectToGateway(t, gatewayBehavior{errorCode: code})
		c.requestTimeout = window
		c.historicalTimeout = window
		c.probeTimeout = window
		return c
	}
	check := func(t *testing.T, what, code string, call func() error) {
		t.Helper()
		start := time.Now()
		var err error
		within(t, 5*time.Second, what, func() { err = call() })
		if elapsed := time.Since(start); elapsed > window/2 {
			t.Errorf("%s took %s: the error reply was not delivered, the call waited for its window", what, elapsed)
		}
		if err == nil {
			t.Fatalf("%s: got nil error for an IB error %s reply", what, code)
		}
		if errors.Is(err, broker.ErrUnresponsive) {
			t.Fatalf("%s: IB error %s reported as unresponsive: %v", what, code, err)
		}
		if !strings.Contains(err.Error(), code) {
			t.Errorf("%s: error %q does not carry IB code %s", what, err, code)
		}
	}

	t.Run("unknown symbol on a contract lookup (200)", func(t *testing.T) {
		c := connect(t, "200")
		check(t, "GetOptionChain", "200", func() error {
			_, err := c.GetOptionChain(context.Background(), "NOSUCH", "")
			return err
		})
	})
	t.Run("historical data service error (162)", func(t *testing.T) {
		c := connect(t, "162")
		check(t, "GetHistoricalBars", "162", func() error {
			_, err := c.GetHistoricalBars(context.Background(), "AAPL", "1 day", "", "")
			return err
		})
		check(t, "quoteFromHistory", "162", func() error {
			_, err := c.quoteFromHistory(context.Background(), "AAPL")
			return err
		})
	})
	t.Run("an error reply to the probe means the Gateway is answering", func(t *testing.T) {
		c := connect(t, "200")
		start := time.Now()
		var err error
		within(t, 5*time.Second, "Probe", func() { err = c.Probe(context.Background()) })
		if err != nil {
			t.Fatalf("Probe = %v, want nil: the Gateway answered", err)
		}
		if elapsed := time.Since(start); elapsed > window/2 {
			t.Errorf("Probe took %s: it waited out its window instead of taking the error reply", elapsed)
		}
	})
}

// The contract lookup is answered and the option-parameter request is not:
// the second wait in GetOptionChain needs its own bound.
func TestGetOptionChainReturnsUnresponsiveWhenOptionParamsNeverArrive(t *testing.T) {
	c := connectToGateway(t, gatewayBehavior{answerContracts: true})

	var err error
	within(t, 3*time.Second, "GetOptionChain", func() {
		_, err = c.GetOptionChain(context.Background(), "SPY", "")
	})
	if !errors.Is(err, broker.ErrUnresponsive) {
		t.Fatalf("err = %v, want broker.ErrUnresponsive", err)
	}
	if !strings.Contains(err.Error(), "option parameters") {
		t.Fatalf("err = %q, want it to name the option parameters request (the contract lookup was answered)", err)
	}
}

func TestPingGivesUpWithoutCallerDeadline(t *testing.T) {
	c := connectToSilentGateway(t)

	var err error
	within(t, 3*time.Second, "Ping", func() { err = c.Ping(context.Background()) })
	if !errors.Is(err, broker.ErrUnresponsive) {
		t.Fatalf("err = %v, want broker.ErrUnresponsive", err)
	}
}

func TestProbeReturnsCtxErrWhenCtxAlreadyDone(t *testing.T) {
	c := connectToSilentGateway(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Probe(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Probe with a cancelled ctx = %v, want context.Canceled", err)
	}

	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	if err := c.Probe(expired); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Probe with an expired ctx = %v, want context.DeadlineExceeded", err)
	}
}

// yahooStandIn is a minimal secondary for FallbackBroker.
type yahooStandIn struct{ connected bool }

func (y *yahooStandIn) Connect(context.Context) error { y.connected = true; return nil }
func (y *yahooStandIn) Disconnect() error             { y.connected = false; return nil }
func (y *yahooStandIn) IsConnected() bool             { return y.connected }
func (y *yahooStandIn) GetQuote(context.Context, string) (*model.StockQuote, error) {
	return &model.StockQuote{Symbol: "AAPL", Last: 1}, nil
}
func (y *yahooStandIn) GetHistoricalBars(context.Context, string, string, string, string) ([]model.OHLCV, error) {
	return nil, nil
}
func (y *yahooStandIn) GetOptionChain(context.Context, string, string) (*model.OptionChain, error) {
	return nil, nil
}

// The whole #226 path with the real client: a Gateway that handshakes and
// then answers nothing is abandoned for the fallback, and the IBKR session is
// closed rather than left behind.
func TestFallbackBrokerLeavesSilentGatewayForFallback(t *testing.T) {
	g := startSilentGateway(t)
	t.Cleanup(g.hangUp)
	c := New(Config{Host: "127.0.0.1", Port: g.port(), ClientID: 7})
	c.probeTimeout = 150 * time.Millisecond
	fb := broker.NewFallbackBroker(c, &yahooStandIn{})

	var err error
	within(t, 3*time.Second, "FallbackBroker.Connect", func() { err = fb.Connect(context.Background()) })
	if err != nil {
		t.Fatalf("FallbackBroker.Connect: %v", err)
	}
	t.Cleanup(func() { _ = fb.Disconnect() })
	if !fb.UsingFallback() {
		t.Fatal("still on the silent IBKR primary")
	}
	if c.IsConnected() {
		t.Fatal("silent IBKR session left connected after falling back")
	}
	if q, err := fb.GetQuote(context.Background(), "AAPL"); err != nil || q.Last != 1 {
		t.Fatalf("GetQuote after fallback = %+v, %v; want the fallback's quote", q, err)
	}
}

// A Gateway that answers stays the active source.
func TestFallbackBrokerKeepsAnsweringGateway(t *testing.T) {
	g := startGateway(t, gatewayBehavior{answerContracts: true})
	t.Cleanup(g.hangUp)
	c := New(Config{Host: "127.0.0.1", Port: g.port(), ClientID: 7})
	c.probeTimeout = 2 * time.Second
	fb := broker.NewFallbackBroker(c, &yahooStandIn{})

	var err error
	within(t, 5*time.Second, "FallbackBroker.Connect", func() { err = fb.Connect(context.Background()) })
	if err != nil {
		t.Fatalf("FallbackBroker.Connect: %v", err)
	}
	t.Cleanup(func() { _ = fb.Disconnect() })
	if fb.UsingFallback() {
		t.Fatal("fell back although the Gateway answered the probe")
	}
}

// The contract lookup succeeds and the option-parameter request is rejected:
// the rejection must come back as itself, promptly.
func TestGetOptionChainReturnsOptionParamsError(t *testing.T) {
	c := connectToGateway(t, gatewayBehavior{answerContracts: true, errorCode: "200"})
	c.requestTimeout = 2 * time.Second

	start := time.Now()
	var err error
	within(t, 5*time.Second, "GetOptionChain", func() {
		_, err = c.GetOptionChain(context.Background(), "SPY", "")
	})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("GetOptionChain took %s: the error reply was not delivered", elapsed)
	}
	if err == nil || errors.Is(err, broker.ErrUnresponsive) {
		t.Fatalf("err = %v, want the IB error 200", err)
	}
	if !strings.Contains(err.Error(), "200") || !strings.Contains(err.Error(), "params") {
		t.Fatalf("err = %q, want IB code 200 from the option-parameter step", err)
	}
}

// The Gateway goes away while a request is pending: the call ends as soon as
// the session closes, and says the connection was lost — it does not sit out
// its reply window and then claim the Gateway is connected but silent.
func TestPendingRequestEndsWhenGatewayHangsUp(t *testing.T) {
	g := startSilentGateway(t)
	c := New(Config{Host: "127.0.0.1", Port: g.port(), ClientID: 7})
	c.requestTimeout = 3 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		g.hangUp()
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Disconnect() })

	hang := time.AfterFunc(150*time.Millisecond, g.hangUp)
	defer hang.Stop()
	start := time.Now()
	var err error
	within(t, 5*time.Second, "GetOptionChain", func() {
		_, err = c.GetOptionChain(context.Background(), "AAPL", "")
	})
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Errorf("GetOptionChain took %s after the Gateway hung up at 150ms", elapsed)
	}
	if !errors.Is(err, errConnectionLost) {
		t.Fatalf("err = %v, want errConnectionLost", err)
	}
	if errors.Is(err, broker.ErrUnresponsive) {
		t.Fatalf("a dropped connection reported as unresponsive: %v", err)
	}
}
