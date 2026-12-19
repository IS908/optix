package cli

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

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
		{"strikes replaces the default window", chainFlags{moneyness: DefaultChainMoneynessPct, strikes: 8}, chainFilter{Mode: chainModeStrikes, PerSide: 8}},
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
		{"strikes + all", chainFlags{moneyness: 15, strikes: 5, allStrikes: true}, "mutually exclusive"},
		{"zero moneyness", chainFlags{moneyness: 0, moneynessSet: true}, "--moneyness"},
		{"negative moneyness", chainFlags{moneyness: -5, moneynessSet: true}, "--moneyness"},
		{"moneyness over 100", chainFlags{moneyness: 101, moneynessSet: true}, "--moneyness"},
		{"negative strikes", chainFlags{moneyness: 15, strikes: -1}, "--strikes"},
		{"bad right", chainFlags{moneyness: 15, right: "X"}, "--right"},
	}
	for _, c := range bad {
		if _, err := resolveChainFilter(c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want mention of %q", c.name, err, c.want)
		}
	}
}

func TestBuildChainViewMoneynessWindow(t *testing.T) {
	chain := windowChain()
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
	// The input chain is untouched: other callers share full chains.
	if len(chain.Expirations[0].Calls) != 21 || chain.UnderlyingPrice != 0 {
		t.Fatalf("input chain was modified: %d calls, price %v", len(chain.Expirations[0].Calls), chain.UnderlyingPrice)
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
		"Strikes: all 24 — underlying price unavailable, strike window not applied": buildChainView(windowChain(),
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

// Bounds are rounded once and shared by the filter and the report, so float
// noise neither leaks into the JSON nor drops a strike sitting on the bound.
func TestMoneynessBoundsAreCleanAndInclusive(t *testing.T) {
	if low, high := moneynessBounds(100, 15); low != 85 || high != 115 {
		t.Fatalf("bounds = %v / %v", low, high)
	}
	if low, high := moneynessBounds(123.45, 15); low != 104.9325 || high != 141.9675 {
		t.Fatalf("bounds = %v / %v", low, high)
	}
	// 0.1 + 0.2 style noise: a strike exactly on the upper bound stays in.
	chain := &model.OptionChain{Expirations: []model.OptionChainExpiry{{Expiration: "20270115",
		Puts: []model.OptionQuote{{Strike: 2.7}, {Strike: 3}, {Strike: 3.3}, {Strike: 3.4}}}}}
	view := buildChainView(chain, chainFilter{Mode: chainModeMoneyness, Pct: 10}, spotRef{Price: 3})
	if got := strikesOf(view.Chain.Expirations[0].Puts); !reflect.DeepEqual(got, []float64{2.7, 3, 3.3}) {
		t.Fatalf("puts = %v", got)
	}
}
