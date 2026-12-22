// Package core computes totals.
package core

// Total returns the price of count items.
func Total(count, each int) int {
	return count * each
}
