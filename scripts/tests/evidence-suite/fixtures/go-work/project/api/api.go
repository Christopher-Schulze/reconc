// Package api charges orders.
package api

import "example.test/core"

// Refund returns the amount for returned items as a negative number.
func Refund(count, each int) int {
	return core.Total(-count, each)
}
