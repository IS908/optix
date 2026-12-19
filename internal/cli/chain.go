package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/IS908/optix/internal/broker"
	"github.com/IS908/optix/internal/broker/factory"
	"github.com/IS908/optix/internal/broker/ibkr"
	"github.com/IS908/optix/pkg/model"
	"github.com/spf13/cobra"
)

const chainClientID = 9

// chainSpotTimeout bounds the spot quote the strike window is centred on. When
// it expires the chain is still returned, untrimmed, with a warning.
const chainSpotTimeout = 10 * time.Second

func newChainCmd() *cobra.Command {
	var expiry string
	var format string
	var wf chainFlags

	cmd := &cobra.Command{
		Use:   "chain [symbol]",
		Short: "Show option chain for a symbol (strikes within ±15% of spot by default)",
		Long: `Show the option chain for a symbol.

By default only strikes within ±15% of the underlying price are returned — a
full chain is hundreds of far-from-the-money strikes per expiry. Choose the
window with ONE of:

  --moneyness <pct>   strikes within ±pct% of spot (default 15)
  --strikes <N>       the N strikes at or below spot and the N above it
  --all-strikes       the full chain, untrimmed

--right P|C keeps only puts or only calls and combines with any of them.

The output always says what was done: JSON carries strike_window (mode, spot,
bounds, applied) plus strikes_total / strikes_returned; text prints a
"Strikes:" line. If the underlying price cannot be determined the window is
not applied, every strike is returned and a warning says so.

Trimming only shortens the output: the broker still fetches the whole chain, so
the command takes as long as before.`,
		Example: `  optix chain AAPL --expiry 2026-07-17
  optix chain AAPL --expiry 2026-07-17 --right P --moneyness 10 --format json
  optix chain AAPL --expiry 2026-07-17 --strikes 8
  optix chain AAPL --expiry 2026-07-17 --all-strikes`,
		Args:          cobra.ExactArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateOutputFormat(format); err != nil {
				return err
			}
			format = strings.ToLower(format)
			wf.moneynessSet = cmd.Flags().Changed("moneyness")
			filter, err := resolveChainFilter(wf)
			if err != nil {
				return err
			}
			symbol := strings.ToUpper(args[0])
			ctx := context.Background()

			expiryCompact, err := parseExpiryFlag(expiry, time.Now())
			if err != nil {
				return err
			}

			b := factory.NewWithFallback(ibkr.Config{
				Host:     ibHost,
				Port:     ibPort,
				ClientID: chainClientID,
			}, pythonBin)
			if err := b.Connect(ctx); err != nil {
				return cliExit(fmt.Errorf("connect to broker: %w", err), exitIBKRUnreachable)
			}
			defer b.Disconnect()
			RegisterBrokerCleanup(b)
			fmt.Fprintln(os.Stderr, b.SourceBanner())

			// The window is centred on spot, and GetOptionChain does not report
			// the underlying price — so a quote is fetched alongside the chain
			// (in parallel: an off-hours IBKR quote alone takes ~5s). Skipped for
			// --all-strikes, which needs no spot.
			spotCh := make(chan *model.StockQuote, 1)
			if filter.Mode == chainModeAll {
				spotCh <- nil
			} else {
				spotCtx, cancelSpot := context.WithTimeout(ctx, chainSpotTimeout)
				defer cancelSpot()
				go func() {
					q, qErr := b.GetQuote(spotCtx, symbol)
					if qErr != nil {
						q = nil // not fatal: the view returns every strike + a warning
					}
					spotCh <- q
				}()
			}

			chain, err := b.GetOptionChain(ctx, symbol, expiryCompact)
			if err != nil {
				var miss *broker.ErrExpiryNotAvailable
				if errors.As(err, &miss) {
					tmpl := fmt.Sprintf("optix chain %s --expiry %%s", symbol)
					return errors.New(FormatExpiryError(miss.Underlying, miss.Requested, miss.Available, tmpl))
				}
				return cliExit(fmt.Errorf("fetch chain for %s: %w", symbol, err), exitIBKRUnreachable)
			}

			// A chain that already carries an underlying price needs no quote;
			// otherwise wait for the one started above.
			var quote *model.StockQuote
			if chain == nil || chain.UnderlyingPrice <= 0 {
				quote = <-spotCh
			}
			view := buildChainView(chain, filter, chainSpot(chain, quote))

			if format == "json" {
				return renderOptionChainJSON(os.Stdout, view, b.SourceName())
			}
			renderOptionChainText(os.Stdout, view, b.SourceName())
			return nil
		},
	}

	cmd.Flags().StringVar(&expiry, "expiry", "", "Filter to specific expiration (YYYY-MM-DD)")
	cmd.Flags().StringVar(&format, "format", "text", "Output format: text | json")
	cmd.Flags().Float64Var(&wf.moneyness, "moneyness", DefaultChainMoneynessPct, "Keep strikes within ±this percent of spot")
	cmd.Flags().IntVar(&wf.strikes, "strikes", 0, "Keep this many strikes on each side of spot (instead of --moneyness)")
	cmd.Flags().BoolVar(&wf.allStrikes, "all-strikes", false, "Return the full chain, no strike window")
	cmd.Flags().StringVar(&wf.right, "right", "", "Keep only one side: P (puts) or C (calls)")

	return cmd
}

func renderOptionChainText(w io.Writer, view chainView, source string) {
	chain := view.Chain
	fmt.Fprintf(w, "Option chain for %s\n", chain.Underlying)
	if source != "" {
		fmt.Fprintf(w, "Source: %s\n", source)
	}
	if chain.UnderlyingPrice > 0 {
		fmt.Fprintf(w, "Underlying: $%.2f\n", chain.UnderlyingPrice)
	}
	if len(chain.Expirations) == 0 {
		fmt.Fprintln(w, "No option expirations returned.")
		return
	}
	fmt.Fprintln(w, strikeWindowSummary(view))

	for i, exp := range chain.Expirations {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "Expiry: %s", dashed(exp.Expiration))
		if exp.DaysToExpiry > 0 {
			fmt.Fprintf(w, " (%d days)", exp.DaysToExpiry)
		}
		if i < len(view.Counts) && view.Counts[i].Returned != view.Counts[i].Total {
			fmt.Fprintf(w, " — %d of %d strikes", view.Counts[i].Returned, view.Counts[i].Total)
		}
		fmt.Fprintln(w)
		fmt.Fprintf(w, "%8s %8s %8s %8s %8s %8s %8s %8s %8s %8s\n",
			"Strike", "CallBid", "CallAsk", "CallLast", "CallOI", "PutBid", "PutAsk", "PutLast", "PutOI", "Volume")

		rows := chainRows(exp)
		for _, row := range rows {
			fmt.Fprintf(w, "%8.2f %8s %8s %8s %8s %8s %8s %8s %8s %8s\n",
				row.strike,
				priceCell(row.call.Bid),
				priceCell(row.call.Ask),
				priceCell(row.call.Last),
				intCell(row.call.OpenInterest),
				priceCell(row.put.Bid),
				priceCell(row.put.Ask),
				priceCell(row.put.Last),
				intCell(row.put.OpenInterest),
				int64Cell(row.call.Volume+row.put.Volume),
			)
		}
	}
}

type chainRow struct {
	strike float64
	call   model.OptionQuote
	put    model.OptionQuote
}

func chainRows(exp model.OptionChainExpiry) []chainRow {
	byStrike := make(map[float64]*chainRow, len(exp.Calls)+len(exp.Puts))
	for _, c := range exp.Calls {
		row := byStrike[c.Strike]
		if row == nil {
			row = &chainRow{strike: c.Strike}
			byStrike[c.Strike] = row
		}
		row.call = c
	}
	for _, p := range exp.Puts {
		row := byStrike[p.Strike]
		if row == nil {
			row = &chainRow{strike: p.Strike}
			byStrike[p.Strike] = row
		}
		row.put = p
	}

	rows := make([]chainRow, 0, len(byStrike))
	for _, row := range byStrike {
		rows = append(rows, *row)
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].strike < rows[j].strike
	})
	return rows
}

func priceCell(v float64) string {
	if v <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f", v)
}

func intCell(v int32) string {
	if v <= 0 {
		return "-"
	}
	return fmt.Sprintf("%d", v)
}

func int64Cell(v int64) string {
	if v <= 0 {
		return "-"
	}
	return fmt.Sprintf("%d", v)
}
