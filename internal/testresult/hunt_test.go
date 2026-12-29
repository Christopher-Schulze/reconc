package testresult

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestSeveralRunnersInOneOutput(t *testing.T) {
	read := func(name string) string {
		body, err := os.ReadFile("testdata/script/" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	both := Script(read("vitest3")+read("jest30-color"), false)
	if len(both.Failures()) != 10 || len(both.Gaps) != 0 {
		t.Errorf("%q %q", both.Failures(), both.Gaps)
	}
	if mixed := Script(read("vitest3")+"FAIL\tm.test\t0.1s\n", false); len(mixed.Gaps) == 0 {
		t.Error("a Go failure beside a JavaScript runner is lost")
	}
}

func TestNodeParentFailsByItself(t *testing.T) {
	const text = "▶ parent\n  ✔ child (1ms)\n✖ parent (2ms)\n✖ other (1ms)\nℹ tests 3\nℹ fail 2\n\n✖ failing tests:\n\ntest at a.mjs:1:1\n✖ parent (2ms)\n  Error: own\n      at x (file:///a.mjs:3:1)\n\ntest at a.mjs:9:1\n✖ other (1ms)\n  Error: other\n"
	got := Script(text, false)
	if !slices.Equal(got.Failures(), []string{"a.mjs::other", "a.mjs::parent"}) || len(got.Gaps) != 0 {
		t.Errorf("%q %q", got.Failures(), got.Gaps)
	}
}

func TestBunErrorKinds(t *testing.T) {
	const text = "bun test v1.5.0\n\na.test.js:\nnoise\n1 | x\n    ^\nTypeError: x is not a function\n      at <anonymous> (/a.test.js:1:1)\n(fail) t [1ms]\n\n 0 pass\n 1 fail\n"
	if item := Script(text, false).Cases["a.test.js::t"]; !strings.HasPrefix(item.Diagnostic, "TypeError: x is not") {
		t.Errorf("%+v", item)
	}
}

func TestMethodNamedLikeATest(t *testing.T) {
	item := goCrash("", "panic: bad", "m.test/p.(*Client).TestConnection(0x1)\n\t/tree/shop.go:2 +0x1\n")
	if item.State != Crashed || !strings.HasSuffix(item.Diagnostic, "shop.go:2\n\t/tree/a_test.go:4") {
		t.Errorf("%+v", item)
	}
}
