package price

import "testing"

func TestTotal(t *testing.T) {
	if got := Total(3, 5); got != 15 {
		t.Fatalf("Total(3, 5) = %d, want 15", got)
	}
}
