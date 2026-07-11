package tracker

import (
	"context"
	"database/sql"
	"errors"
	"math"
)

type transitionState struct {
	status            string
	lastKnownPriceUSD *float64
}

func loadTransitionState(ctx context.Context, tx *sql.Tx, skuID int64) (transitionState, error) {
	var status sql.NullString
	var price sql.NullFloat64
	err := tx.QueryRowContext(ctx, `
		SELECT state.last_known_status, state.last_known_price_usd
		  FROM monitor_state AS state
		 WHERE state.sku_id = $1
	`, skuID).Scan(&status, &price)
	if errors.Is(err, sql.ErrNoRows) {
		return loadHistoricalTransitionState(ctx, tx, skuID)
	}
	if err != nil {
		return transitionState{}, err
	}
	state := transitionState{}
	if status.Valid {
		state.status = status.String
	}
	if price.Valid {
		value := price.Float64
		state.lastKnownPriceUSD = &value
	}
	return state, nil
}

func loadHistoricalTransitionState(ctx context.Context, tx *sql.Tx, skuID int64) (transitionState, error) {
	var status sql.NullString
	var price sql.NullFloat64
	err := tx.QueryRowContext(ctx, `
		SELECT (
		           SELECT latest_status.status
		             FROM observations AS latest_status
		            WHERE latest_status.sku_id = $1
		              AND latest_status.status IN ('in_stock', 'out_of_stock', 'preorder')
		            ORDER BY latest_status.id DESC
		            LIMIT 1
		       ),
		       (
		           SELECT priced.price_usd
		             FROM observations AS priced
		            WHERE priced.sku_id = $1
		              AND priced.price_usd IS NOT NULL
		              AND priced.price_usd >= 0
		            ORDER BY priced.id DESC
		            LIMIT 1
		       )
	`, skuID).Scan(&status, &price)
	if err != nil {
		return transitionState{}, err
	}
	state := transitionState{}
	if status.Valid {
		state.status = status.String
	}
	if price.Valid {
		value := price.Float64
		state.lastKnownPriceUSD = &value
	}
	return state, nil
}

func priceBecameAvailable(previous, current *float64) bool {
	return previous == nil && current != nil
}

func normalizedObservedPrice(price *float64) *float64 {
	if price == nil || *price < 0 || math.IsNaN(*price) || math.IsInf(*price, 0) {
		return nil
	}
	return price
}

// transitioned decides whether two known observations form a state change.
// The stockTransition helper owns actionable bootstrap behavior.
func transitioned(previous, current string) bool {
	if previous == "" || previous == "unknown" {
		return false
	}
	if current == "" || current == "unknown" {
		return false
	}
	return previous != current
}

// stockTransition makes an initially actionable SKU visible without treating a
// first out-of-stock observation as a drop. The event contract represents that
// bootstrap as unknown -> in_stock/preorder.
func stockTransition(previous, current string) (string, bool) {
	if previous == "" || previous == "unknown" {
		if current == "in_stock" || current == "preorder" {
			return "unknown", true
		}
		return "", false
	}
	return previous, transitioned(previous, current)
}

func priceChanged(previous, current *float64) bool {
	if previous == nil || current == nil {
		return false
	}
	return *current < *previous
}

func actionableStockStatus(status string) bool {
	return status == "in_stock" || status == "preorder"
}
