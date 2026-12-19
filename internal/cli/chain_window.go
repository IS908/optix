package cli

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/IS908/optix/pkg/model"
)

// Strike trimming for `optix chain`.
//
// A full chain is hundreds of strikes per expiry, almost all of them far from
// the money and useless for sell-side screening, so the command returns a
// window around spot by default. The trimming lives HERE, at the CLI layer:
// broker.GetOptionChain keeps returning full chains because its other callers
// (portfolio Greeks, shock stress metrics, the gRPC market-data service) need
// them.

const (
	// DefaultChainMoneynessPct: default strike window, percent each side of spot.
	DefaultChainMoneynessPct = 15.0

	chainModeMoneyness = "moneyness"
	chainModeStrikes   = "strikes"
	chainModeAll       = "all"
)

// chainFilter is the validated request: which strikes and which side to keep.
type chainFilter struct {
	Mode    string           // chainModeMoneyness | chainModeStrikes | chainModeAll
	Pct     float64          // moneyness mode: percent each side of spot
	PerSide int              // strikes mode: strikes kept on each side of spot
	Right   model.OptionType // OptionTypeUnspecified keeps both calls and puts
}

// chainFlags are the raw strike-window flags as typed by the user.
type chainFlags struct {
	moneyness    float64
	moneynessSet bool // --moneyness given explicitly (not just its default)
	strikes      int
	strikesSet   bool // --strikes given explicitly
	allStrikes   bool
	right        string
}

// resolveChainFilter validates the flags and resolves them into one mode. The
// three ways to pick strikes are mutually exclusive; asking for two at once is
// an error rather than a silent precedence rule.
func resolveChainFilter(f chainFlags) (chainFilter, error) {
	var out chainFilter
	switch strings.ToUpper(strings.TrimSpace(f.right)) {
	case "":
	case "P", "PUT", "PUTS":
		out.Right = model.OptionTypePut
	case "C", "CALL", "CALLS":
		out.Right = model.OptionTypeCall
	default:
		return out, fmt.Errorf("invalid --right %q: use P or C", f.right)
	}
	// An explicit --strikes must be usable: 0 or a negative count is an error,
	// not a silent fall-back to the default window.
	if f.strikes < 0 || (f.strikesSet && f.strikes == 0) {
		return out, fmt.Errorf("invalid --strikes %d: must be a positive number of strikes per side", f.strikes)
	}
	chosen := 0
	for _, on := range []bool{f.moneynessSet, f.strikesSet || f.strikes > 0, f.allStrikes} {
		if on {
			chosen++
		}
	}
	if chosen > 1 {
		return out, fmt.Errorf("--moneyness, --strikes and --all-strikes are mutually exclusive: pick one")
	}
	switch {
	case f.allStrikes:
		out.Mode = chainModeAll
	case f.strikes > 0:
		out.Mode, out.PerSide = chainModeStrikes, f.strikes
	default:
		// Written as a positive test so NaN (which fails every comparison) is
		// rejected too.
		if !(f.moneyness > 0 && f.moneyness <= 100) {
			return out, fmt.Errorf("invalid --moneyness %g: must be a percentage in (0, 100]", f.moneyness)
		}
		out.Mode, out.Pct = chainModeMoneyness, f.moneyness
	}
	return out, nil
}

// strikeWindowOutput records, in the JSON itself, how the chain was trimmed —
// a consumer must be able to tell a narrow chain from a narrowed one.
type strikeWindowOutput struct {
	// Mode is what was asked for: moneyness | strikes | all.
	Mode string `json:"mode"`
	// Applied is true when strikes were actually limited to a window. False for
	// mode "all", and false when the window was requested but spot was unknown
	// (then the full chain is returned and warnings says why).
	Applied bool `json:"applied"`
	// Spot is the reference price the window is centred on; null when unknown.
	Spot      *float64 `json:"spot"`
	SpotBasis string   `json:"spot_basis,omitempty"` // last | close | chain
	// moneyness mode: Pct each side of spot, i.e. strikes in [Low, High].
	Pct  *float64 `json:"pct,omitempty"`
	Low  *float64 `json:"low,omitempty"`
	High *float64 `json:"high,omitempty"`
	// strikes mode: strikes kept on each side of spot, per expiry.
	StrikesPerSide *int `json:"strikes_per_side,omitempty"`
	// Right is set when only one side was requested: "P" or "C".
	Right string `json:"right,omitempty"`
}

// expiryStrikeCount: distinct strikes of one expiry before and after trimming
// (counted on the requested side(s)).
type expiryStrikeCount struct {
	Total    int
	Returned int
}

// chainView is a chain ready to render: the (possibly trimmed) chain plus the
// record of what was done to it.
type chainView struct {
	Chain    *model.OptionChain
	Window   strikeWindowOutput
	Counts   []expiryStrikeCount // parallel to Chain.Expirations
	Warnings []string
}

func (v chainView) totals() (total, returned int) {
	for _, c := range v.Counts {
		total += c.Total
		returned += c.Returned
	}
	return total, returned
}

// spotRef is the reference price a window is centred on and where it came from.
type spotRef struct {
	Price float64
	Basis string // last | close | chain
}

// chainSpot picks the reference price: the chain's own underlying price when
// the broker supplied one, else the quote's last trade, else its close. A zero
// Price means no usable spot.
func chainSpot(chain *model.OptionChain, quote *model.StockQuote) spotRef {
	if chain != nil && usablePrice(chain.UnderlyingPrice) {
		return spotRef{Price: chain.UnderlyingPrice, Basis: "chain"}
	}
	if quote != nil {
		if usablePrice(quote.Last) {
			return spotRef{Price: quote.Last, Basis: "last"}
		}
		if usablePrice(quote.Close) {
			return spotRef{Price: quote.Close, Basis: "close"}
		}
	}
	return spotRef{}
}

// usablePrice: positive and finite. NaN/±Inf would turn the window bounds into
// values JSON cannot encode, so they count as "no price".
func usablePrice(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// buildChainView applies the filter and returns a new chain; the input chain is
// never modified. Rules:
//   - --right always applies (it needs no spot);
//   - moneyness keeps strikes in [spot·(1−pct), spot·(1+pct)]; an expiry with no
//     strike inside keeps the single strike nearest spot instead of coming back
//     empty, and a warning names it because that strike is OUTSIDE [low, high];
//   - strikes keeps the N strikes at or below spot and the N above it;
//   - without a usable spot the strike window cannot be computed: every strike
//     is returned, Applied is false and a warning says so — never a guess.
func buildChainView(chain *model.OptionChain, f chainFilter, spot spotRef) chainView {
	view := chainView{Window: strikeWindowOutput{Mode: f.Mode}, Warnings: []string{}}
	switch f.Right {
	case model.OptionTypePut:
		view.Window.Right = "P"
	case model.OptionTypeCall:
		view.Window.Right = "C"
	}
	if !usablePrice(spot.Price) {
		spot = spotRef{}
	}
	if spot.Price > 0 {
		price := spot.Price
		view.Window.Spot, view.Window.SpotBasis = &price, spot.Basis
	}
	windowed := f.Mode != chainModeAll && spot.Price > 0
	view.Window.Applied = windowed
	switch f.Mode {
	case chainModeMoneyness:
		pct := f.Pct
		view.Window.Pct = &pct
		if windowed {
			low, high := moneynessBounds(spot.Price, pct)
			view.Window.Low, view.Window.High = &low, &high
		}
	case chainModeStrikes:
		n := f.PerSide
		view.Window.StrikesPerSide = &n
	}
	if f.Mode != chainModeAll && !windowed {
		view.Warnings = append(view.Warnings,
			"underlying price unavailable: strike window not applied, all strikes returned")
	}

	out := &model.OptionChain{}
	if chain != nil {
		*out = *chain
		out.Expirations = make([]model.OptionChainExpiry, 0, len(chain.Expirations))
		// usablePrice, not "<= 0": a NaN/Inf chain price must be replaced too,
		// or the JSON encoder rejects the whole document.
		if !usablePrice(out.UnderlyingPrice) {
			out.UnderlyingPrice = 0
		}
		if out.UnderlyingPrice == 0 && spot.Price > 0 {
			out.UnderlyingPrice = spot.Price
		}
		for _, exp := range chain.Expirations {
			calls, puts := exp.Calls, exp.Puts
			switch f.Right {
			case model.OptionTypePut:
				calls = nil
			case model.OptionTypeCall:
				puts = nil
			}
			strikes := distinctStrikes(calls, puts)
			keep := strikes
			if windowed {
				var fellBack bool
				keep, fellBack = selectStrikes(strikes, f, spot.Price)
				if fellBack {
					view.Warnings = append(view.Warnings, fmt.Sprintf(
						"%s: no strike within the window; kept the nearest strike %g, which is outside [low, high]",
						dashed(exp.Expiration), keep[0]))
				}
			}
			kept := make(map[float64]bool, len(keep))
			for _, k := range keep {
				kept[k] = true
			}
			trimmed := exp
			trimmed.Calls, trimmed.Puts = filterQuotes(calls, kept), filterQuotes(puts, kept)
			out.Expirations = append(out.Expirations, trimmed)
			view.Counts = append(view.Counts, expiryStrikeCount{Total: len(strikes), Returned: len(keep)})
		}
	}
	view.Chain = out
	return view
}

// moneynessBounds returns the inclusive strike window spot·(1 ± pct/100),
// rounded to 4 decimals. The rounding is what makes the bounds inclusive in
// practice: unrounded, 2.05 +20% is 2.4599999999999995 and would drop the 2.46
// strike sitting exactly on the bound. One function feeds both the selection
// and the reported low/high, so the JSON never states a bound the filter did
// not use.
func moneynessBounds(spot, pct float64) (low, high float64) {
	round := func(v float64) float64 { return math.Round(v*1e4) / 1e4 }
	return round(spot * (100 - pct) / 100), round(spot * (100 + pct) / 100)
}

// distinctStrikes returns the sorted union of strikes across both sides.
func distinctStrikes(calls, puts []model.OptionQuote) []float64 {
	seen := make(map[float64]bool, len(calls)+len(puts))
	out := make([]float64, 0, len(calls)+len(puts))
	for _, side := range [][]model.OptionQuote{calls, puts} {
		for _, q := range side {
			if !seen[q.Strike] {
				seen[q.Strike] = true
				out = append(out, q.Strike)
			}
		}
	}
	sort.Float64s(out)
	return out
}

// selectStrikes picks the strikes to keep from a sorted, distinct list.
// fellBack reports the moneyness fallback: nothing was inside the window, so
// the one strike returned is the nearest to spot and lies outside the bounds.
func selectStrikes(strikes []float64, f chainFilter, spot float64) (keep []float64, fellBack bool) {
	if len(strikes) == 0 {
		return strikes, false
	}
	switch f.Mode {
	case chainModeMoneyness:
		low, high := moneynessBounds(spot, f.Pct)
		out := make([]float64, 0, len(strikes))
		for _, k := range strikes {
			if k >= low && k <= high {
				out = append(out, k)
			}
		}
		if len(out) == 0 {
			// Sparse chain, a very tight window, or spot outside the listed
			// strikes: keep the nearest strike rather than an empty expiry.
			return []float64{nearestStrike(strikes, spot)}, true
		}
		return out, false
	case chainModeStrikes:
		// First index strictly above spot splits the list into ≤spot and >spot.
		split := sort.Search(len(strikes), func(i int) bool { return strikes[i] > spot })
		// Clamp before adding: a huge --strikes would overflow split+perSide.
		perSide := f.PerSide
		if perSide > len(strikes) {
			perSide = len(strikes)
		}
		from, to := split-perSide, split+perSide
		if from < 0 {
			from = 0
		}
		if to > len(strikes) {
			to = len(strikes)
		}
		return strikes[from:to], false
	default:
		return strikes, false
	}
}

func nearestStrike(strikes []float64, spot float64) float64 {
	best := strikes[0]
	for _, k := range strikes[1:] {
		if math.Abs(k-spot) < math.Abs(best-spot) {
			best = k
		}
	}
	return best
}

// filterQuotes returns the quotes whose strike is kept, as a new slice. A nil
// input (side not requested) stays empty, never nil-vs-empty ambiguous: the
// JSON renderer emits [] either way.
func filterQuotes(quotes []model.OptionQuote, kept map[float64]bool) []model.OptionQuote {
	out := make([]model.OptionQuote, 0, len(quotes))
	for _, q := range quotes {
		if kept[q.Strike] {
			out = append(out, q)
		}
	}
	return out
}

// strikeWindowSummary is the one-line human description used by the text view.
func strikeWindowSummary(v chainView) string {
	total, returned := v.totals()
	w := v.Window
	side := ""
	switch w.Right {
	case "P":
		side = " (puts only)"
	case "C":
		side = " (calls only)"
	}
	if !w.Applied {
		if w.Mode == chainModeAll {
			return fmt.Sprintf("Strikes: all %d%s", total, side)
		}
		// The reason is in view.Warnings, which the text view prints right below.
		return fmt.Sprintf("Strikes: all %d%s — strike window not applied", total, side)
	}
	hint := "; --all-strikes for the full chain"
	switch w.Mode {
	case chainModeStrikes:
		return fmt.Sprintf("Strikes: %d each side of spot %.2f%s — %d of %d shown%s",
			*w.StrikesPerSide, *w.Spot, side, returned, total, hint)
	default:
		return fmt.Sprintf("Strikes: spot %.2f ±%g%% (%.2f–%.2f)%s — %d of %d shown%s",
			*w.Spot, *w.Pct, *w.Low, *w.High, side, returned, total, hint)
	}
}
