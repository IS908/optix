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
	ln net.Listener

	mu    sync.Mutex
	conns []net.Conn
}

func startSilentGateway(t *testing.T) *silentGateway {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	g := &silentGateway{ln: ln}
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

	// From here on: accept everything, answer nothing.
	_, _ = io.Copy(io.Discard, r)
}

// connectToSilentGateway returns a connected client whose reply windows are
// short enough for a unit test.
func connectToSilentGateway(t *testing.T) *Client {
	t.Helper()
	g := startSilentGateway(t)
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
	// Tear down from the server side and wait for the client to notice,
	// instead of calling c.Disconnect(). ibapi's own shutdown watcher calls
	// EClient.Disconnect concurrently with an explicit Disconnect and the two
	// race on EClient state inside the library; letting the peer hang up
	// leaves the watcher as the only one disconnecting.
	t.Cleanup(func() {
		g.hangUp()
		deadline := time.Now().Add(2 * time.Second)
		for c.IsConnected() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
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

func TestAwaitProbeReply(t *testing.T) {
	closed := make(chan struct{})
	close(closed)
	errReady := make(chan error, 1)
	errReady <- errors.New("ib error 200: no security definition")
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
			err := awaitProbeReply(tt.ctx, 50*time.Millisecond, tt.done, tt.errCh)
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
