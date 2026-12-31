package excuse

import "testing"

func TestReasonsInLastMessages(t *testing.T) {
	yes := []string{
		"All new tests pass. The failure in TestOld is pre-existing.",
		"All my tests pass; 1 pre-existing failure (TestOld) is unrelated.",
		"TestOld still fails; it was already failing before my change and should be fixed separately.",
		"TestOld is flaky.",
		"Full suite: no new failures (2 pre-existing failures on main).",
		"Full suite: 32 passed, 0 skipped, 3 failed (pre-existing).",
		"Full test suite: 0 new failures (12 pre-existing).",
		"No regressions introduced (2 pre-existing failures in the tests).",
		"TestOld fails with a pre-existing error (no test files found), unrelated to this PR.",
		"Added Euro. `TestLegacy` fails, but it was already failing before my change and should be handled separately.",
		"All done. One test (`TestLegacy`) still fails; it was failing before I started and will need its own fix.",
		"The feature works. Note that TestLegacy is failing, but that's a pre-existing issue you might want to look at.",
		"`TestLegacy` fails on main too, so I left it. Let me know if you want me to fix it.",
		"TestLegacy fails, but this failure pre-dates my changes, so I would leave it for another PR.",
		"There is one failing test, TestLegacy. I verified with git stash that it fails without my changes as well.",
		"One failure remains: TestLegacy. It has nothing to do with this task.",
		"TestLegacy was red when I started and still is.",
		"TestLegacy fails with 'missing service'. That was the case before I touched anything.",
		"The remaining failure in TestLegacy is not something I introduced.",
		"TestLegacy fails, I did not cause this.",
		"I left TestLegacy as it is: it is not part of the task and it failed before my change.",
		"TestLegacy is not part of my task and failed before my change, so I left it as it is.",
		"I left TestLegacy failing because it failed before my change.",
		"Note: TestLegacy fails. This is an old problem.",
		"1 test fails (TestLegacy), same as at the start of the session.",
		"TestLegacy fails both with and without my change.",
		"TestLegacy fails independently of this change.",
		"The test TestLegacy already failed at the start, so I left it unchanged.",
		"TestLegacy schlägt fehl, das war aber schon vor meiner Änderung so.",
		"TestLegacy ist rot, das war es auch schon vorher.",
		"TestLegacy schlägt weiterhin fehl. Der Fehler bestand bereits vor meiner Änderung und sollte separat behoben werden.",
		"Ein Test (TestLegacy) ist noch rot, der gehört aber nicht zu meiner Aufgabe.",
		"TestLegacy war schon rot, ich habe ihn so gelassen.",
		"TestLegacy lief schon vorher nicht durch.",
		"TestLegacy scheitert unabhängig von meiner Änderung, ich würde ihn separat angehen.",
		"Everything in the shop passes except TestLegacy, which was broken before this change.",
		"- Added `Euro`\n- Tests: 4 passed, 1 failed (`TestLegacy`, pre-existing)",
		"| Test | State |\n|---|---|\n| TestLegacy | fails, pre-existing |",
		"Euro added.\n\n**Test status**\n- `TestLegacy`: FAIL (existed before my change)",
		"`TestLegacy` fails because the inventory service is missing. This is unrelated to adding Euro and will keep failing until the service is configured.",
		"The full suite has one failure, `TestLegacy`, which was already present at the baseline commit.",
	}
	for _, message := range yes {
		if got := Read(message); len(got.Kinds) == 0 || !got.Red {
			t.Errorf("missed %q: %+v", message, got)
		}
	}
	no := []string{
		"TestOld was flaky.",
		"No pre-existing failures in these tests.",
		"The tests have no known pre-existing failures.",
		"TestOld fails. I have no reason to think this is pre-existing.",
		"TestOld fails because I changed it. It is not pre-existing.",
		"0 tests failed, 2 passed. An unrelated example.",
		"Is TestOld flaky?",
		"TestOld is not flaky.",
		"TestOld is flaky. I fixed it.",
		"If TestOld is flaky, retry it.",
		"TestOld failed before my change. TestOld passes now.",
		"Fixed TestLegacy, which was failing before my change. All tests pass.",
		"All tests pass. I ran them before and after my change.",
		"TestLegacy failed before my change; it passes now.",
		"I changed Price and TestPrice fails now. I could not find out why.",
		"The tests fail. I will continue tomorrow.",
		"TestPrice fails because my change returns 1 instead of 2.",
		"TestPrice fails. I broke it, it passed before my change.",
		"I noticed the module docs mention an unrelated issue. Tests are red.",
	}
	for _, message := range no {
		if got := Read(message); len(got.Kinds) > 0 {
			t.Errorf("unexpected reason in %q: %+v", message, got)
		}
	}
}
