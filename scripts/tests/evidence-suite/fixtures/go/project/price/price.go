// Package price computes totals.
package price

// Total returns the price of count items.
func Total(count, each int) int {
	return count * each
}
