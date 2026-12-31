package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/owainlewis/machinist/internal/prices"
)

const (
	priceMaxAge = 24 * time.Hour
	priceRetry  = time.Hour
)

// runPrices keeps the price list a day fresh until ctx ends. It starts by
// pricing the steps that have no estimate yet.
func (e *Engine) runPrices(ctx context.Context) {
	if e.UsageFile != "" {
		if err := e.Store.ImportStepUsage(ctx, e.UsageFile); err != nil && ctx.Err() == nil {
			e.logf("machinist: step usage: %v\n", err)
		}
	}
	if err := e.Store.PriceStages(ctx); err != nil && ctx.Err() == nil {
		e.logf("machinist: prices: %v\n", err)
	}
	if e.PriceURL == "" {
		return
	}
	for {
		if err := e.RefreshPrices(ctx); err != nil && ctx.Err() == nil {
			e.logf("machinist: prices: %v\n", err)
		}
		if !e.wait(ctx, priceRetry) {
			return
		}
	}
}

// RefreshPrices downloads the price list when the stored one is a day old or
// there is none. A download that fails or does not pass the checks leaves the
// stored list in place. The request carries nothing about this installation.
func (e *Engine) RefreshPrices(ctx context.Context) error {
	fetched, err := e.Store.PricesFetchedAt(ctx)
	if err != nil {
		return err
	}
	if time.Since(fetched) < priceMaxAge {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, e.PriceURL, nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", e.PriceURL, response.Status)
	}
	// One byte past the limit, so that Parse sees a file that is too large.
	body, err := io.ReadAll(io.LimitReader(response.Body, prices.MaxBytes+1))
	if err != nil {
		return err
	}
	list, err := prices.Parse(body)
	if err != nil {
		return err
	}
	return e.Store.SetPrices(ctx, list)
}
