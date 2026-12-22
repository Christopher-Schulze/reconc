package label

import "testing"

func TestShort(t *testing.T) {
	if got := Short("apple"); got != "app" {
		t.Fatalf("Short(apple) = %q, want app", got)
	}
}
