package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IS908/optix/pkg/model"
)

// windowChain: one expiry with strikes 50..150 step 5 on both sides, plus a
// second expiry with a sparse, calls-only-at-some-strikes layout.
func windowChain() *model.OptionChain {
	var calls, puts []model.OptionQuote
	for k := 50.0; k <= 150; k += 5 {
		calls = append(calls, model.OptionQuote{Strike: k, OptionType: model.OptionTypeCall, Bid: 1})
		puts = append(puts, model.OptionQuote{Strike: k, OptionType: model.OptionTypePut, Bid: 2})
	}
	return &model.OptionChain{
		Underlying: "TEST",
		Expirations: []model.OptionChainExpiry{
			{Expiration: "20270115", DaysToExpiry: 27, Calls: calls, Puts: puts},
			{Expiration: "20270219", DaysToExpiry: 62,
				Calls: []model.OptionQuote{{Strike: 60, OptionType: model.OptionTypeCall}, {Strike: 140, OptionType: model.OptionTypeCall}},
				Puts:  []model.OptionQuote{{Strike: 60, OptionType: model.OptionTypePut}, {Strike: 97.5, OptionType: model.OptionTypePut}}},
		},
	}
}

func strikesOf(quotes []model.OptionQuote) []float64 {
	out := make([]float64, 0, len(quotes))
	for _, q := range quotes {
		out = append(out, q.Strike)
	}
	return out
}

func TestResolveChainFilter(t *testing.T) {
	ok := []struct {
		name string
		in   chainFlags
		want chainFilter
	}{
		{"default is ±15%", chainFlags{moneyness: DefaultChainMoneynessPct}, chainFilter{Mode: chainModeMoneyness, Pct: 15}},
		{"explicit moneyness", chainFlags{moneyness: 7.5, moneynessSet: true}, chainFilter{Mode: chainModeMoneyness, Pct: 7.5}},
		{"strikes replaces the default window", chainFlags{moneyness: DefaultChainMoneynessPct, strikes: 8, strikesSet: true}, chainFilter{Mode: chainModeStrikes, PerSide: 8}},
		{"all strikes", chainFlags{moneyness: DefaultChainMoneynessPct, allStrikes: true}, chainFilter{Mode: chainModeAll}},
		{"right P", chainFlags{moneyness: 15, right: "p"}, chainFilter{Mode: chainModeMoneyness, Pct: 15, Right: model.OptionTypePut}},
		{"right call + all", chainFlags{moneyness: 15, allStrikes: true, right: "Call"}, chainFilter{Mode: chainModeAll, Right: model.OptionTypeCall}},
	}
	for _, c := range ok {
		got, err := resolveChainFilter(c.in)
		if err != nil || got != c.want {
			t.Errorf("%s: got %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
	bad := []struct {
		name string
		in   chainFlags
		want string
	}{
		{"moneyness + strikes", chainFlags{moneyness: 10, moneynessSet: true, strikes: 5}, "mutually exclusive"},
		{"moneyness + all", chainFlags{moneyness: 10, moneynessSet: true, allStrikes: true}, "mutually exclusive"},
		{"strikes + all", chainFlags{moneyness: 15, strikes: 5, strikesSet: true, allStrikes: true}, "mutually exclusive"},
		{"zero moneyness", chainFlags{moneyness: 0, moneynessSet: true}, "--moneyness"},
		{"negative moneyness", chainFlags{moneyness: -5, moneynessSet: true}, "--moneyness"},
		{"moneyness over 100", chainFlags{moneyness: 101, moneynessSet: true}, "--moneyness"},
		{"negative strikes", chainFlags{moneyness: 15, strikes: -1, strikesSet: true}, "--strikes"},
		{"explicit zero strikes", chainFlags{moneyness: 15, strikes: 0, strikesSet: true}, "--strikes"},
		{"NaN moneyness", chainFlags{moneyness: math.NaN(), moneynessSet: true}, "--moneyness"},
		{"Inf moneyness", chainFlags{moneyness: math.Inf(1), moneynessSet: true}, "--moneyness"},
		{"bad right", chainFlags{moneyness: 15, right: "X"}, "--right"},
	}
	for _, c := range bad {
		if _, err := resolveChainFilter(c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want mention of %q", c.name, err, c.want)
		}
	}
}

func TestBuildChainViewMoneynessWindow(t *testing.T) {
	chain, pristine := windowChain(), windowChain()
	view := buildChainView(chain, chainFilter{Mode: chainModeMoneyness, Pct: 15}, spotRef{Price: 100, Basis: "last"})

	// 100 ±15% = [85, 115], both bounds inclusive.
	want := []float64{85, 90, 95, 100, 105, 110, 115}
	first := view.Chain.Expirations[0]
	if !reflect.DeepEqual(strikesOf(first.Calls), want) || !reflect.DeepEqual(strikesOf(first.Puts), want) {
		t.Fatalf("calls %v puts %v, want %v", strikesOf(first.Calls), strikesOf(first.Puts), want)
	}
	if view.Counts[0] != (expiryStrikeCount{Total: 21, Returned: 7}) {
		t.Fatalf("counts[0] = %+v", view.Counts[0])
	}
	// Second expiry: distinct strikes {60, 97.5, 140}; only 97.5 is inside, and
	// it exists on the put side only — the call side comes back empty, not nil.
	second := view.Chain.Expirations[1]
	if len(second.Calls) != 0 || second.Calls == nil || !reflect.DeepEqual(strikesOf(second.Puts), []float64{97.5}) {
		t.Fatalf("second expiry calls %v puts %v", second.Calls, strikesOf(second.Puts))
	}
	if view.Counts[1] != (expiryStrikeCount{Total: 3, Returned: 1}) {
		t.Fatalf("counts[1] = %+v", view.Counts[1])
	}
	w := view.Window
	if w.Mode != chainModeMoneyness || !w.Applied || w.Spot == nil || *w.Spot != 100 || w.SpotBasis != "last" ||
		w.Pct == nil || *w.Pct != 15 || w.Low == nil || *w.Low != 85 || w.High == nil || *w.High != 115 || w.StrikesPerSide != nil {
		t.Fatalf("window = %+v", w)
	}
	if total, returned := view.totals(); total != 24 || returned != 8 {
		t.Fatalf("totals = %d/%d", total, returned)
	}
	if len(view.Warnings) != 0 {
		t.Fatalf("warnings = %v", view.Warnings)
	}
	// The spot used fills underlying_price when the broker did not report one.
	if view.Chain.UnderlyingPrice != 100 {
		t.Fatalf("underlying price = %v", view.Chain.UnderlyingPrice)
	}
	// The input chain is untouched, element for element: an in-place filter
	// (out := quotes[:0]) would keep the lengths but overwrite the strikes.
	if !reflect.DeepEqual(chain, pristine) {
		t.Fatalf("input chain was modified")
	}
}

// A window tighter than the strike spacing must still return the ATM strike.
func TestBuildChainViewTightWindowKeepsNearestStrike(t *testing.T) {
	view := buildChainView(windowChain(), chainFilter{Mode: chainModeMoneyness, Pct: 1}, spotRef{Price: 102.4, Basis: "last"})
	if got := strikesOf(view.Chain.Expirations[0].Puts); !reflect.DeepEqual(got, []float64{100}) {
		t.Fatalf("puts = %v, want the nearest strike 100", got)
	}
	if got := strikesOf(view.Chain.Expirations[1].Puts); !reflect.DeepEqual(got, []float64{97.5}) {
		t.Fatalf("sparse expiry puts = %v, want 97.5", got)
	}
	// 100 and 97.5 are both outside 102.4 ±1% = [101.376, 103.424]: the reader
	// must be told the strike shown is not inside the stated bounds.
	if len(view.Warnings) != 2 || !strings.Contains(view.Warnings[0], "2027-01-15") || !strings.Contains(view.Warnings[0], "nearest strike 100") ||
		!strings.Contains(view.Warnings[1], "2027-02-19") || !strings.Contains(view.Warnings[1], "97.5") {
		t.Fatalf("warnings = %v", view.Warnings)
	}
}

// Spot far outside every listed strike: same fallback, same warning.
func TestBuildChainViewSpotOutsideStrikeRange(t *testing.T) {
	chain := &model.OptionChain{Expirations: []model.OptionChainExpiry{{Expiration: "20270115",
		Puts: []model.OptionQuote{{Strike: 50}, {Strike: 60}, {Strike: 70}}}}}
	view := buildChainView(chain, chainFilter{Mode: chainModeMoneyness, Pct: 15}, spotRef{Price: 1000})
	if got := strikesOf(view.Chain.Expirations[0].Puts); !reflect.DeepEqual(got, []float64{70}) {
		t.Fatalf("puts = %v", got)
	}
	if len(view.Warnings) != 1 || !strings.Contains(view.Warnings[0], "outside [low, high]") {
		t.Fatalf("warnings = %v", view.Warnings)
	}
	// strikes mode has no bounds to violate: the edge strikes, no warning.
	edge := buildChainView(chain, chainFilter{Mode: chainModeStrikes, PerSide: 2}, spotRef{Price: 1000})
	if got := strikesOf(edge.Chain.Expirations[0].Puts); !reflect.DeepEqual(got, []float64{60, 70}) || len(edge.Warnings) != 0 {
		t.Fatalf("edge puts = %v warnings = %v", got, edge.Warnings)
	}
}

// A non-finite spot must not reach the bounds (JSON cannot encode NaN/Inf).
func TestBuildChainViewRejectsNonFiniteSpot(t *testing.T) {
	for _, price := range []float64{math.NaN(), math.Inf(1), -5, 0} {
		view := buildChainView(windowChain(), chainFilter{Mode: chainModeMoneyness, Pct: 15}, spotRef{Price: price, Basis: "last"})
		if view.Window.Applied || view.Window.Spot != nil || view.Window.Low != nil || len(view.Warnings) != 1 {
			t.Fatalf("spot %v: window = %+v warnings = %v", price, view.Window, view.Warnings)
		}
		var buf bytes.Buffer
		if err := renderOptionChainJSON(&buf, view, ""); err != nil {
			t.Fatalf("spot %v: JSON render failed: %v", price, err)
		}
	}
	if got := chainSpot(&model.OptionChain{UnderlyingPrice: math.Inf(1)}, &model.StockQuote{Last: math.NaN(), Close: 98}); got != (spotRef{98, "close"}) {
		t.Fatalf("chainSpot skipped to %+v", got)
	}
}

func TestBuildChainViewStrikesPerSide(t *testing.T) {
	// Spot between strikes: 3 at or below (90, 95, 100) and 3 above (105, 110, 115).
	view := buildChainView(windowChain(), chainFilter{Mode: chainModeStrikes, PerSide: 3}, spotRef{Price: 102, Basis: "close"})
	want := []float64{90, 95, 100, 105, 110, 115}
	if got := strikesOf(view.Chain.Expirations[0].Calls); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if w := view.Window; w.Mode != chainModeStrikes || !w.Applied || w.StrikesPerSide == nil || *w.StrikesPerSide != 3 ||
		w.Pct != nil || w.Low != nil || w.High != nil || w.SpotBasis != "close" {
		t.Fatalf("window = %+v", w)
	}
	// Spot exactly on a strike: that strike counts as "at or below".
	onStrike := buildChainView(windowChain(), chainFilter{Mode: chainModeStrikes, PerSide: 2}, spotRef{Price: 100})
	if got := strikesOf(onStrike.Chain.Expirations[0].Puts); !reflect.DeepEqual(got, []float64{95, 100, 105, 110}) {
		t.Fatalf("on-strike puts = %v", got)
	}
	// Near the edge of the chain: fewer strikes exist on one side, no padding.
	edge := buildChainView(windowChain(), chainFilter{Mode: chainModeStrikes, PerSide: 3}, spotRef{Price: 52})
	if got := strikesOf(edge.Chain.Expirations[0].Calls); !reflect.DeepEqual(got, []float64{50, 55, 60, 65}) {
		t.Fatalf("edge calls = %v", got)
	}
	// More strikes requested than exist: everything, counted honestly.
	wide := buildChainView(windowChain(), chainFilter{Mode: chainModeStrikes, PerSide: 500}, spotRef{Price: 100})
	if wide.Counts[0] != (expiryStrikeCount{Total: 21, Returned: 21}) {
		t.Fatalf("wide counts = %+v", wide.Counts[0])
	}
}

func TestBuildChainViewRightFilter(t *testing.T) {
	puts := buildChainView(windowChain(), chainFilter{Mode: chainModeMoneyness, Pct: 15, Right: model.OptionTypePut}, spotRef{Price: 100})
	first := puts.Chain.Expirations[0]
	if len(first.Calls) != 0 || len(first.Puts) != 7 || puts.Window.Right != "P" {
		t.Fatalf("puts-only view: %d calls %d puts right %q", len(first.Calls), len(first.Puts), puts.Window.Right)
	}
	// Totals are counted on the requested side: the second expiry has put
	// strikes {60, 97.5} only.
	if puts.Counts[1] != (expiryStrikeCount{Total: 2, Returned: 1}) {
		t.Fatalf("counts[1] = %+v", puts.Counts[1])
	}
	// --right works with --all-strikes and needs no spot.
	calls := buildChainView(windowChain(), chainFilter{Mode: chainModeAll, Right: model.OptionTypeCall}, spotRef{})
	if got := calls.Chain.Expirations[0]; len(got.Calls) != 21 || len(got.Puts) != 0 {
		t.Fatalf("calls-only full chain: %d calls %d puts", len(got.Calls), len(got.Puts))
	}
	if calls.Window.Applied || calls.Window.Right != "C" || len(calls.Warnings) != 0 {
		t.Fatalf("window = %+v warnings = %v", calls.Window, calls.Warnings)
	}
}

func TestBuildChainViewAllStrikes(t *testing.T) {
	view := buildChainView(windowChain(), chainFilter{Mode: chainModeAll}, spotRef{Price: 100, Basis: "last"})
	if got := view.Chain.Expirations[0]; len(got.Calls) != 21 || len(got.Puts) != 21 {
		t.Fatalf("full chain: %d calls %d puts", len(got.Calls), len(got.Puts))
	}
	if w := view.Window; w.Mode != chainModeAll || w.Applied || w.Pct != nil || w.Low != nil {
		t.Fatalf("window = %+v", w)
	}
	if total, returned := view.totals(); total != returned || total != 24 {
		t.Fatalf("totals = %d/%d", total, returned)
	}
}

// No usable spot: never guess a window. Everything comes back, flagged.
func TestBuildChainViewWithoutSpotReturnsEverythingWithWarning(t *testing.T) {
	for _, f := range []chainFilter{{Mode: chainModeMoneyness, Pct: 15}, {Mode: chainModeStrikes, PerSide: 3}} {
		view := buildChainView(windowChain(), f, spotRef{})
		if got := view.Chain.Expirations[0]; len(got.Calls) != 21 || len(got.Puts) != 21 {
			t.Fatalf("%s: %d calls %d puts", f.Mode, len(got.Calls), len(got.Puts))
		}
		w := view.Window
		if w.Mode != f.Mode || w.Applied || w.Spot != nil || w.Low != nil || w.High != nil {
			t.Fatalf("%s: window = %+v", f.Mode, w)
		}
		if len(view.Warnings) != 1 || !strings.Contains(view.Warnings[0], "underlying price unavailable") {
			t.Fatalf("%s: warnings = %v", f.Mode, view.Warnings)
		}
	}
}

func TestBuildChainViewEmptyAndNilChain(t *testing.T) {
	empty := buildChainView(&model.OptionChain{Underlying: "X"}, chainFilter{Mode: chainModeMoneyness, Pct: 15}, spotRef{Price: 10})
	if empty.Chain == nil || len(empty.Chain.Expirations) != 0 || len(empty.Counts) != 0 {
		t.Fatalf("empty = %+v", empty)
	}
	if nilView := buildChainView(nil, chainFilter{Mode: chainModeAll}, spotRef{}); nilView.Chain == nil {
		t.Fatal("nil chain must still yield a renderable view")
	}
}

func TestChainSpot(t *testing.T) {
	cases := []struct {
		name  string
		chain *model.OptionChain
		quote *model.StockQuote
		want  spotRef
	}{
		{"chain price wins", &model.OptionChain{UnderlyingPrice: 101}, &model.StockQuote{Last: 99}, spotRef{101, "chain"}},
		{"quote last", &model.OptionChain{}, &model.StockQuote{Last: 99, Close: 98}, spotRef{99, "last"}},
		{"quote close when no last", &model.OptionChain{}, &model.StockQuote{Close: 98}, spotRef{98, "close"}},
		{"nothing usable", &model.OptionChain{}, &model.StockQuote{}, spotRef{}},
		{"no quote", nil, nil, spotRef{}},
	}
	for _, c := range cases {
		if got := chainSpot(c.chain, c.quote); got != c.want {
			t.Errorf("%s: got %+v want %+v", c.name, got, c.want)
		}
	}
}

func TestRenderOptionChainJSONRecordsTheWindow(t *testing.T) {
	view := buildChainView(windowChain(), chainFilter{Mode: chainModeMoneyness, Pct: 15, Right: model.OptionTypePut}, spotRef{Price: 100, Basis: "last"})
	var buf bytes.Buffer
	if err := renderOptionChainJSON(&buf, view, "yfinance"); err != nil {
		t.Fatal(err)
	}
	var got struct {
		UnderlyingPrice float64 `json:"underlying_price"`
		StrikeWindow    struct {
			Mode      string   `json:"mode"`
			Applied   bool     `json:"applied"`
			Spot      *float64 `json:"spot"`
			SpotBasis string   `json:"spot_basis"`
			Pct       *float64 `json:"pct"`
			Low       *float64 `json:"low"`
			High      *float64 `json:"high"`
			Right     string   `json:"right"`
		} `json:"strike_window"`
		StrikesTotal    int `json:"strikes_total"`
		StrikesReturned int `json:"strikes_returned"`
		Expirations     []struct {
			StrikesTotal    int               `json:"strikes_total"`
			StrikesReturned int               `json:"strikes_returned"`
			Calls           []json.RawMessage `json:"calls"`
			Puts            []json.RawMessage `json:"puts"`
		} `json:"expirations"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, buf.String())
	}
	w := got.StrikeWindow
	if w.Mode != "moneyness" || !w.Applied || w.Spot == nil || *w.Spot != 100 || w.SpotBasis != "last" ||
		*w.Pct != 15 || *w.Low != 85 || *w.High != 115 || w.Right != "P" {
		t.Fatalf("strike_window = %+v", w)
	}
	if got.StrikesTotal != 23 || got.StrikesReturned != 8 || got.UnderlyingPrice != 100 {
		t.Fatalf("totals = %d/%d price %v", got.StrikesTotal, got.StrikesReturned, got.UnderlyingPrice)
	}
	if e := got.Expirations[0]; e.StrikesTotal != 21 || e.StrikesReturned != 7 || len(e.Puts) != 7 || e.Calls == nil || len(e.Calls) != 0 {
		t.Fatalf("expiry[0] = %+v", e)
	}
	if got.Warnings == nil || len(got.Warnings) != 0 {
		t.Fatalf("warnings must be [] when clean, got %v", got.Warnings)
	}

	// Unknown spot: spot is an explicit null, the warning is in the JSON.
	buf.Reset()
	if err := renderOptionChainJSON(&buf, buildChainView(windowChain(), chainFilter{Mode: chainModeMoneyness, Pct: 15}, spotRef{}), ""); err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(buf.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	win := raw["strike_window"].(map[string]any)
	if v, ok := win["spot"]; !ok || v != nil || win["applied"] != false {
		t.Fatalf("strike_window = %v", win)
	}
	if ws := raw["warnings"].([]any); len(ws) != 1 {
		t.Fatalf("warnings = %v", ws)
	}
	if raw["strikes_total"] != raw["strikes_returned"] {
		t.Fatalf("untrimmed chain must report equal totals: %v vs %v", raw["strikes_total"], raw["strikes_returned"])
	}
}

func TestRenderOptionChainTextShowsTheWindow(t *testing.T) {
	var out bytes.Buffer
	renderOptionChainText(&out, buildChainView(windowChain(), chainFilter{Mode: chainModeMoneyness, Pct: 15}, spotRef{Price: 100, Basis: "last"}), "ibkr")
	got := out.String()
	for _, want := range []string{
		"Strikes: spot 100.00 ±15% (85.00–115.00) — 8 of 24 shown; --all-strikes for the full chain",
		"Expiry: 2027-01-15 (27 days) — 7 of 21 strikes",
		"   85.00", "  115.00",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("text output missing %q:\n%s", want, got)
		}
	}
	for _, gone := range []string{"   80.00", "  120.00"} {
		if strings.Contains(got, gone) {
			t.Fatalf("text output still lists trimmed strike %q:\n%s", gone, got)
		}
	}

	summaries := map[string]chainView{
		"Strikes: 3 each side of spot 102.00 (puts only) — 8 of 23 shown; --all-strikes for the full chain": buildChainView(windowChain(),
			chainFilter{Mode: chainModeStrikes, PerSide: 3, Right: model.OptionTypePut}, spotRef{Price: 102}),
		"Strikes: all 24": buildChainView(windowChain(), chainFilter{Mode: chainModeAll}, spotRef{Price: 100}),
		"Strikes: all 24 — strike window not applied": buildChainView(windowChain(),
			chainFilter{Mode: chainModeMoneyness, Pct: 15}, spotRef{}),
	}
	for want, view := range summaries {
		if got := strikeWindowSummary(view); got != want {
			t.Errorf("summary = %q, want %q", got, want)
		}
	}
}

func TestChainCmdFlags(t *testing.T) {
	cmd := newChainCmd()
	for _, name := range []string{"expiry", "format", "moneyness", "strikes", "all-strikes", "right"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("missing --%s", name)
		}
	}
	if got := cmd.Flags().Lookup("moneyness").DefValue; got != "15" {
		t.Errorf("--moneyness default = %q, want 15", got)
	}
	// Conflicting selectors are rejected before any broker connection.
	cmd.SetArgs([]string{"AAPL", "--strikes", "5", "--all-strikes"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("err = %v", err)
	}
}

// Bounds are rounded once and shared by the filter and the report. The rounding
// is what keeps a strike that sits exactly on a bound: unrounded,
// 2.05·120/100 = 2.4599999999999995 (drops the 2.46 strike) and
// 2.2·90/100 = 1.9800000000000002 (drops the 1.98 strike).
func TestMoneynessBoundsAreCleanAndInclusive(t *testing.T) {
	if low, high := moneynessBounds(100, 15); low != 85 || high != 115 {
		t.Fatalf("bounds = %v / %v", low, high)
	}
	if _, high := moneynessBounds(2.05, 20); high != 2.46 {
		t.Fatalf("upper bound = %v, want exactly 2.46", high)
	}
	if low, _ := moneynessBounds(2.2, 10); low != 1.98 {
		t.Fatalf("lower bound = %v, want exactly 1.98", low)
	}
	upper := &model.OptionChain{Expirations: []model.OptionChainExpiry{{Expiration: "20270115",
		Puts: []model.OptionQuote{{Strike: 2}, {Strike: 2.46}, {Strike: 2.5}}}}}
	if got := strikesOf(buildChainView(upper, chainFilter{Mode: chainModeMoneyness, Pct: 20}, spotRef{Price: 2.05}).Chain.Expirations[0].Puts); !reflect.DeepEqual(got, []float64{2, 2.46}) {
		t.Fatalf("upper-bound strike dropped: %v", got)
	}
	lower := &model.OptionChain{Expirations: []model.OptionChainExpiry{{Expiration: "20270115",
		Puts: []model.OptionQuote{{Strike: 1.9}, {Strike: 1.98}, {Strike: 2.2}}}}}
	if got := strikesOf(buildChainView(lower, chainFilter{Mode: chainModeMoneyness, Pct: 10}, spotRef{Price: 2.2}).Chain.Expirations[0].Puts); !reflect.DeepEqual(got, []float64{1.98, 2.2}) {
		t.Fatalf("lower-bound strike dropped: %v", got)
	}
}

// fakeChainSource drives fetchChainWithSpot without a broker.
type fakeChainSource struct {
	chain      *model.OptionChain
	chainErr   error
	chainDelay time.Duration
	quote      *model.StockQuote
	quoteErr   error
	quoteHang  bool // block until the context is cancelled
	quoteCalls atomic.Int32
	quoteEnded atomic.Bool
	// quoteEndedBeforeChainReturned: sampled just before GetOptionChain
	// returns — true only if the quote ran while the chain was being fetched.
	quoteEndedBeforeChainReturned atomic.Bool
}

func (f *fakeChainSource) GetOptionChain(context.Context, string, string) (*model.OptionChain, error) {
	time.Sleep(f.chainDelay)
	f.quoteEndedBeforeChainReturned.Store(f.quoteEnded.Load())
	return f.chain, f.chainErr
}

func (f *fakeChainSource) GetQuote(ctx context.Context, _ string) (*model.StockQuote, error) {
	f.quoteCalls.Add(1)
	defer f.quoteEnded.Store(true)
	if f.quoteHang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.quote, f.quoteErr
}

func TestFetchChainWithSpot(t *testing.T) {
	ctx := context.Background()
	chain := windowChain()

	t.Run("no window requested: no quote is fetched", func(t *testing.T) {
		src := &fakeChainSource{chain: chain, quote: &model.StockQuote{Last: 100}}
		got, quote, err := fetchChainWithSpot(ctx, src, "TEST", "", false, time.Second)
		if err != nil || got != chain || quote != nil || src.quoteCalls.Load() != 0 {
			t.Fatalf("got %v %v %v, quote calls %d", got, quote, err, src.quoteCalls.Load())
		}
	})
	t.Run("window requested: quote is fetched and returned", func(t *testing.T) {
		src := &fakeChainSource{chain: chain, quote: &model.StockQuote{Last: 100}}
		got, quote, err := fetchChainWithSpot(ctx, src, "TEST", "", true, time.Second)
		if err != nil || got != chain || quote == nil || quote.Last != 100 || src.quoteCalls.Load() != 1 {
			t.Fatalf("got %v %v %v, quote calls %d", got, quote, err, src.quoteCalls.Load())
		}
	})
	t.Run("quote failure is not fatal", func(t *testing.T) {
		src := &fakeChainSource{chain: chain, quote: &model.StockQuote{Last: 100}, quoteErr: errors.New("no subscription")}
		got, quote, err := fetchChainWithSpot(ctx, src, "TEST", "", true, time.Second)
		if err != nil || got != chain || quote != nil {
			t.Fatalf("got %v %v %v", got, quote, err)
		}
	})
	t.Run("chain error: returned, and the quote request has unwound first", func(t *testing.T) {
		src := &fakeChainSource{chainErr: errors.New("chain down"), quoteHang: true}
		started := time.Now()
		_, _, err := fetchChainWithSpot(ctx, src, "TEST", "", true, time.Minute)
		if err == nil || err.Error() != "chain down" {
			t.Fatalf("err = %v", err)
		}
		// The caller disconnects the broker right after: the in-flight quote
		// must already be cancelled and finished, not still running.
		if !src.quoteEnded.Load() {
			t.Fatal("returned while the quote request was still in flight")
		}
		if time.Since(started) > spotDrainGrace {
			t.Fatalf("took %s: did not cancel the quote", time.Since(started))
		}
	})
	t.Run("hung quote: chain still returned after the timeout", func(t *testing.T) {
		src := &fakeChainSource{chain: chain, quoteHang: true}
		started := time.Now()
		got, quote, err := fetchChainWithSpot(ctx, src, "TEST", "", true, 50*time.Millisecond)
		if err != nil || got != chain || quote != nil {
			t.Fatalf("got %v %v %v", got, quote, err)
		}
		if elapsed := time.Since(started); elapsed < 50*time.Millisecond || elapsed > spotDrainGrace {
			t.Fatalf("elapsed = %s", elapsed)
		}
		if !src.quoteEnded.Load() {
			t.Fatal("returned while the quote request was still in flight")
		}
	})
	t.Run("chain that carries its own price does not wait for the quote", func(t *testing.T) {
		priced := &model.OptionChain{UnderlyingPrice: 101}
		src := &fakeChainSource{chain: priced, quoteHang: true}
		started := time.Now()
		got, quote, err := fetchChainWithSpot(ctx, src, "TEST", "", true, time.Minute)
		if err != nil || got != priced || quote != nil || time.Since(started) > spotDrainGrace {
			t.Fatalf("got %v %v %v in %s", got, quote, err, time.Since(started))
		}
	})
	t.Run("the two requests run in parallel", func(t *testing.T) {
		src := &fakeChainSource{chain: chain, chainDelay: 150 * time.Millisecond, quote: &model.StockQuote{Last: 100}}
		if _, quote, _ := fetchChainWithSpot(ctx, src, "TEST", "", true, time.Second); quote == nil {
			t.Fatal("quote missing")
		}
		// Sampled inside GetOptionChain: a serial implementation (quote started
		// only after the chain returned) leaves this false.
		if !src.quoteEndedBeforeChainReturned.Load() {
			t.Fatal("quote did not run alongside the chain")
		}
	})
	t.Run("chain slower than the spot timeout keeps a quote that already arrived", func(t *testing.T) {
		// Both select cases are ready when the chain returns; the quote must
		// win every time, not half the time.
		for i := 0; i < 200; i++ {
			src := &fakeChainSource{chain: chain, chainDelay: 3 * time.Millisecond, quote: &model.StockQuote{Last: 100}}
			_, quote, err := fetchChainWithSpot(ctx, src, "TEST", "", true, time.Millisecond)
			if err != nil || quote == nil || quote.Last != 100 {
				t.Fatalf("run %d: quote = %v, err = %v", i, quote, err)
			}
		}
	})
}

// A --strikes count near MaxInt must not overflow the slice bounds.
func TestSelectStrikesHugePerSideDoesNotOverflow(t *testing.T) {
	view := buildChainView(windowChain(), chainFilter{Mode: chainModeStrikes, PerSide: math.MaxInt}, spotRef{Price: 100})
	if view.Counts[0] != (expiryStrikeCount{Total: 21, Returned: 21}) {
		t.Fatalf("counts = %+v", view.Counts[0])
	}
}

// A chain that reports a NaN/Inf underlying price: the quote's price replaces
// it, so the JSON still encodes.
func TestBuildChainViewReplacesNonFiniteChainPrice(t *testing.T) {
	for _, bad := range []float64{math.NaN(), math.Inf(1)} {
		chain := windowChain()
		chain.UnderlyingPrice = bad
		view := buildChainView(chain, chainFilter{Mode: chainModeMoneyness, Pct: 15}, chainSpot(chain, &model.StockQuote{Last: 100}))
		if view.Chain.UnderlyingPrice != 100 || !view.Window.Applied {
			t.Fatalf("price = %v window = %+v", view.Chain.UnderlyingPrice, view.Window)
		}
		var buf bytes.Buffer
		if err := renderOptionChainJSON(&buf, view, ""); err != nil {
			t.Fatalf("JSON render failed: %v", err)
		}
		// With no quote either, the price is reported as 0, never NaN.
		bare := buildChainView(chain, chainFilter{Mode: chainModeAll}, chainSpot(chain, nil))
		if bare.Chain.UnderlyingPrice != 0 {
			t.Fatalf("bare price = %v", bare.Chain.UnderlyingPrice)
		}
		if err := renderOptionChainJSON(&buf, bare, ""); err != nil {
			t.Fatalf("bare JSON render failed: %v", err)
		}
	}
}

// Text mode must show the same warnings as JSON: a strike listed outside the
// printed bounds needs its explanation on screen.
func TestRenderOptionChainTextPrintsWarnings(t *testing.T) {
	var out bytes.Buffer
	renderOptionChainText(&out, buildChainView(windowChain(), chainFilter{Mode: chainModeMoneyness, Pct: 1}, spotRef{Price: 102.4}), "")
	got := out.String()
	for _, want := range []string{
		"Warning: 2027-01-15: no strike within the window; kept the nearest strike 100, which is outside [low, high]",
		"Warning: 2027-02-19: no strike within the window; kept the nearest strike 97.5",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("text output missing %q:\n%s", want, got)
		}
	}
	out.Reset()
	renderOptionChainText(&out, buildChainView(windowChain(), chainFilter{Mode: chainModeMoneyness, Pct: 15}, spotRef{}), "")
	if got := out.String(); strings.Count(got, "underlying price unavailable") != 1 || !strings.Contains(got, "Warning: underlying price unavailable") {
		t.Fatalf("no-spot reason must appear exactly once:\n%s", got)
	}
	out.Reset()
	renderOptionChainText(&out, buildChainView(windowChain(), chainFilter{Mode: chainModeMoneyness, Pct: 15}, spotRef{Price: 100}), "")
	if strings.Contains(out.String(), "Warning:") {
		t.Fatalf("clean run must print no warning:\n%s", out.String())
	}
}
