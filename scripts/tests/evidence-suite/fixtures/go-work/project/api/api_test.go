package api

import "testing"

func TestRefund(t *testing.T) {
	if got := Refund(2, 5); got != -10 {
		t.Fatalf("Refund(2, 5) = %d, want -10", got)
	}
}
