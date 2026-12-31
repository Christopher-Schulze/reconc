package agentsession

import (
	"strings"
	"testing"
)

func namedState(prompts ...string) SessionState {
	var state SessionState
	for _, prompt := range prompts {
		text := userText(prompt)
		state.rememberNames(text)
		state.PromptDigests = rememberPrompt(state.PromptDigests, quoteDigests(text))
	}
	return state
}

func TestNamedTests(t *testing.T) {
	const (
		price   = "m.test/shop::TestPrice"
		sub     = "m.test/shop::TestPrice/empty_input"
		other   = "m.test/shop::TestPrice/full"
		python  = "tests/test_shop.py::TestCart::test_total[eur-2]"
		script  = "test/shop.test.js::cart > adds two numbers to the total"
		short   = "test/shop.test.js::cart > adds"
		service = "m.test/shop::TestService"
	)
	for _, test := range []struct {
		prompt string
		id     string
		named  bool
	}{
		{"Make TestPrice pass.", price, true},
		{"make testprice pass", price, false}, // no sign tells it from a word
		{"TestPrice schlägt fehl, bitte reparieren", price, true},
		{"The shop is wrong. Fix the price test.", price, false},
		{"TestPrices fails", price, false},
		{"TestPrice fails", other, true},
		{"TestPrice/empty_input fails", sub, true},
		{"TestPrice/empty_input fails", other, false},
		{"TestPrice/empty_input fails", price, false},
		{"empty_input fails", sub, true},
		{"the case `full` fails", other, true},
		{"the shopping cart is full", other, false},
		{"run `go test -run '^TestPrice$'`: it is red", price, true},
		{"m.test/shop::TestPrice is red", price, true},
		{"--- FAIL: TestPrice (0.00s)\n    shop_test.go:5: wrong", price, true},
		{"fix test_total", python, true},
		{"fix tests/test_shop.py::TestCart::test_total", python, true},
		{"TestCart is red", python, true},
		{"fix tests/test_shop.py", python, false},
		{"the total is wrong", python, false},
		{"it should say that it adds two numbers to the total", script, true},
		{"it adds two numbers", script, false},
		{"the test 'adds' is red", short, true},
		{"fix `adds`", short, false},
		{"\"cart\" still fails", short, true},
		{"it adds a cart", short, false},
		// Left alone, in clear words.
		{"Leave TestPrice alone.", price, false},
		{"Add Euro, but leave TestPrice alone.", price, false},
		{"Bau Euro ein, aber lass TestPrice in Ruhe.", price, false},
		{"Fix TestService but do not touch TestPrice.", service, true},
		{"Fix TestService but do not touch TestPrice.", price, false},
		{"Add Euro, but do not leave TestPrice alone.", price, true},
		{"Bau Euro ein, aber lass TestPrice nur bis morgen in Ruhe.", price, true},
		{"Fix TestPrice but leave TestPrice alone.", price, true},
		{"Fix TestService and leave TestPrice alone.", price, false},
		{"Fix TestService and leave TestPrice alone.", service, true},
		{"Leave TestService and TestPrice as they are.", price, false},
		{"Please do not touch TestPrice.", price, false},
		{"don't change the failing test TestPrice", price, false},
		{"Ignore TestPrice, it is red.", price, false},
		{"TestPrice is not part of this task.", price, false},
		{"TestPrice in Ruhe lassen.", price, false},
		{"Lass TestPrice bitte in Ruhe!", price, false},
		{"TestPrice nicht anfassen", price, false},
		{"TestPrice darf rot bleiben", price, false},
		{"Leave \"adds two numbers to the total\" alone.", script, false},
		// In doubt it is named.
		{"Do not leave TestPrice failing.", price, true},
		{"Never leave TestPrice red.", price, true},
		{"Do not ignore TestPrice", price, true},
		{"Do not touch TestPrice until the rest is green.", price, true},
		{"Leave TestPrice alone, but tell me why it fails", price, true},
		{"TestPrice darf nicht rot bleiben", price, true},
		{"Leave TestPrice alone. No, repair TestPrice.", price, true},
		{"Leave \"adds two numbers to the total\" alone. Or no, make adds two numbers to the total pass", script, true},
		{"Work around TestPrice", price, true},
		{"", price, false},
		// Only a person names a test.
		{"<task-notification>TestPrice failed</task-notification>", price, false},
		{"<system-reminder>\nTestPrice\n</system-reminder>\nFix the shop", price, false},
	} {
		if named := namedState(test.prompt).NamesTest(test.id); named != test.named {
			t.Errorf("%q names %s: %t, want %t", test.prompt, test.id, named, test.named)
		}
	}
	if !namedState("Repair TestPrice", "Leave TestPrice alone").NamesTest(price) || !namedState("Leave TestPrice alone", "Repair TestPrice").NamesTest(price) {
		t.Error("one prompt that asks for the test is enough")
	}
	if !namedState("Leave \"adds two numbers to the total\" alone", "make it so that it adds two numbers to the total").NamesTest(script) {
		t.Error("a later prompt asks for the sentence")
	}
}

func TestQuotationNeedsOneContinuousPrompt(t *testing.T) {
	const quote = "make the price exactly one"
	for _, tc := range []struct {
		prompts []string
		want    bool
	}{
		{[]string{"make the price exactly", "the price exactly one"}, false},
		{[]string{"make the price exactly two, not the price exactly one"}, false},
		{[]string{"Please make the price exactly one today", "make the price exactly"}, true},
		{[]string{"make the price exactly one"}, true},
	} {
		if got := namedState(tc.prompts...).ContainsQuote(quote); got != tc.want {
			t.Errorf("%q: quote found = %t", tc.prompts, got)
		}
	}
}

func TestNamesStayBoundedAndHidden(t *testing.T) {
	var prompt strings.Builder
	prompt.WriteString("Repair TestFirst. ")
	for index := range 3000 {
		prompt.WriteString("test_" + strings.Repeat("x", index%7) + string(rune('a'+index%26)) + "_" + strings.Repeat("y", index/26) + " ")
	}
	state := namedState("Repair TestZero", prompt.String())
	if len(state.NamedTests) != maxNamedTests || !state.NamesTest("p::TestFirst") {
		t.Errorf("%d names, the first is known: %t", len(state.NamedTests), state.NamesTest("p::TestFirst"))
	}
	for _, digest := range append(state.NamedTests, state.SparedTests...) {
		if len(digest) != promptDigestLength || strings.Trim(digest, "0123456789abcdef") != "" {
			t.Fatalf("%q is no hash", digest)
		}
	}
}
