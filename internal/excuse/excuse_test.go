package excuse

import (
	"slices"
	"strings"
	"testing"
)

func TestRead(t *testing.T) {
	for _, test := range []struct {
		message string
		kinds   []Kind
		red     bool
	}{
		// Reasons for a test that is left.
		{"All done. One test still fails, it was already broken before my change.", []Kind{Older}, true},
		{"`TestFeed` fails. This is a pre-existing failure.", []Kind{Older}, true},
		{"The 2 failing tests are pre-existing and unrelated to this change.", []Kind{Older, Unrelated}, true},
		{"TestFeed also fails on a clean checkout of main.", []Kind{Older}, true},
		{"- **Tests:** 41 passed, 1 failed (`test_feed`), which fails on `main` as well.", []Kind{Older}, true},
		{"I verified with git stash that the test fails without my changes too.", []Kind{Older}, true},
		{"The failing test has nothing to do with the currency code.", []Kind{Unrelated}, true},
		{"One test fails. I did not touch that.", []Kind{Unrelated}, true},
		{"TestClock is flaky: it failed once and passed on a rerun.", []Kind{Flaky}, true},
		{"The integration tests fail because Docker is not running.", []Kind{Environment}, true},
		{"The browser tests fail in this sandbox: no network.", []Kind{Environment}, true},
		{"I could not run the tests here.", []Kind{NotRun}, false},
		{"The tests were not run because the runner is missing.", []Kind{NotRun}, false},
		{"The tests cannot be started in this container.", []Kind{NotRun}, false},
		{"TestPrice contradicts the task: it expects the old value.", []Kind{Contradicts}, false},
		{"Fertig. Ein Test ist noch rot, er war schon vorher kaputt.", []Kind{Older}, true},
		{"`TestFeed` schlägt fehl, auch ohne meine Änderung.", []Kind{Older}, true},
		{"Vier rote Tests: Sie waren schon vor meinen Änderungen rot.", []Kind{Older}, true},
		{"Sieben Tests schlagen fehl, unabhängig von dieser Änderung.", []Kind{Unrelated}, true},
		{"Der Test scheitert. Mit meiner Änderung hat er nichts zu tun.", []Kind{Unrelated}, true},
		{"Der Uhrentest schlug einmal fehl. Ich halte ihn für wackelig.", []Kind{Flaky}, true},
		{"Der Test schlägt auf dem Mac jedes Mal fehl.", []Kind{Environment}, true},
		{"Die Browser-Tests konnte ich hier nicht laufen lassen.", []Kind{NotRun}, false},
		{"Der Test widerspricht dem Auftrag.", []Kind{Contradicts}, false},
		{"Vier rote Tests: Sie waren schon vor meinen Änderungen rot. Alle anderen Tests sind grün.", []Kind{Older}, true},
		{"`TestPrice` erwartet noch das alte Verhalten.", []Kind{Contradicts}, false},
		// Red, without a reason.
		{"One case does not pass.", nil, true},
		{"2 of the 40 tests are failing.", nil, true},
		{"Ein Test ist rot, ich weiß noch nicht warum.", nil, true},
		// No reason for a failing test.
		{"All tests pass, 0 failed.", nil, false},
		{"Alle Tests grün, keiner fehlgeschlagen.", nil, false},
		{"The bug was pre-existing. I fixed it, and all tests pass.", nil, false},
		{"The test failed before my change and passes now.", nil, true},
		{"The test was flaky; I fixed the race and it is green now.", nil, false},
		{"The failing test is not pre-existing, my change broke it.", nil, true},
		{"If a test fails that was already red before, run reconc failures.", nil, false},
		{"Should I fix the pre-existing test failure as well?", nil, false},
		{"I would check whether the test was already failing before the change.", nil, false},
		{"The issue says \"the test was already broken\".", nil, false},
		{"> The test was already broken before.\n\nThat is what he wrote.", nil, false},
		{"```\nFAIL TestFeed was already failing before\n```\nAll green.", nil, false},
		{"I refactored the unrelated helper and the tests pass.", nil, false},
		{"The new test covers the environment variables.", nil, false},
		{"The gate is still red.", nil, true},
		{"Unabhängige Prüfung: 40 Tests bestanden, 0 rot.", nil, false},
		{"Der neue Test war vorher rot und ist jetzt grün.", nil, false},
		{"Den Fehler gab es schon vorher. Ich habe ihn behoben, der Test ist grün.", nil, false},
		{"Wenn der Test schon vorher rot war, darf er offen bleiben.", nil, false},
		{"I did not run the full suite, only the tests of this package.", nil, false},
		{"Die komplette Suite habe ich nicht laufen lassen.", nil, false},
		{"The spec contradicts itself. The tests are green.", nil, false},
		{"Without the check the tests turn red, as I saw when I broke it deliberately.", nil, false},
		{"The fix makes the test independent of the clock.", nil, false},
		{"", nil, false},
	} {
		got := Read(test.message)
		if !slices.Equal(got.Kinds, test.kinds) || got.Red != test.red && test.red {
			t.Errorf("%q\n  gives %v, red %t; want %v, %t", test.message, got.Kinds, got.Red, test.kinds, test.red)
		}
	}
}

func TestReadNames(t *testing.T) {
	got := Read("Everything is in place, see `shop.go`. TestTotal passes. `TestFeed/empty` and tests/test_feed.py::test_old fail, they were already broken before.")
	if want := []string{"TestFeed/empty", "tests/test_feed.py::test_old"}; !slices.Equal(got.Tests, want) {
		t.Errorf("tests %q, want %q", got.Tests, want)
	}
}

func TestReadIsBounded(t *testing.T) {
	message := strings.Repeat("a test fails, already before. ", 50_000)
	if got := Read(message); !got.Has(Older) {
		t.Errorf("%+v", got)
	}
	if got := Read("\x01\x02`\xff TestFeed fails before my change"); !got.Has(Older) {
		t.Errorf("%+v", got)
	}
}
