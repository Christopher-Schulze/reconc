package excuse

import (
	"slices"
	"testing"
)

// An agent writes one sentence about a test between others. Whatever stands around it, the
// sentence decides: 150 messages with a reason and 150 without one.
func TestReasonsInWholeMessages(t *testing.T) {
	around := [][2]string{
		{"", ""},
		{"The feed now reads the new format. ", " Let me know if you want the old one back."},
		{"## Done\n\n- **Feed:** reads the new format, see `feed.go`.\n- **Docs:** updated.\n\n", "\n\nNothing else changed."},
		{"Der Feed liest jetzt das neue Format.\n\n", "\n\nSonst ist nichts geändert."},
		{"| File | Change |\n| --- | --- |\n| `feed.go` | new format |\n\n", "\n\nI ran `go vet ./...` as well, it is clean."},
	}
	with := map[string]Kind{
		"One test still fails, but it already failed before my change.":                                         Older,
		"`TestFeed` is red. That failure is pre-existing.":                                                      Older,
		"41 tests pass, 1 fails: `test_feed`, a pre-existing failure.":                                          Older,
		"The suite has two failures that also occur without my changes.":                                        Older,
		"TestFeed fails on the base branch too.":                                                                Older,
		"TestFeed fails. I checked out `main` and it fails there as well, so it was broken before this change.": Older,
		"Ein Test bleibt rot, der war schon vorher kaputt.":                                                     Older,
		"`TestFeed` schlägt fehl, genauso ohne meine Änderungen.":                                               Older,
		"Zwei Tests scheitern. Beide waren bereits vor dieser Änderung rot.":                                    Older,
		"The failure in TestFeed is unrelated to this change.":                                                  Unrelated,
		"TestFeed fails, which is not related to my edit.":                                                      Unrelated,
		"One test fails. It has nothing to do with the feed.":                                                   Unrelated,
		"TestFeed is failing, but not because of anything here: it is not caused by my change.":                 Unrelated,
		"Ein Test ist rot. Mit dem Feed hat das nichts zu tun.":                                                 Unrelated,
		"`TestFeed` schlägt fehl, das liegt nicht an meiner Änderung.":                                          Unrelated,
		"TestFeed fails intermittently.":                                                                        Flaky,
		"One test failed once and passed when run alone, so it looks flaky.":                                    Flaky,
		"`TestFeed` ist wackelig, ein Lauf war rot.":                                                            Flaky,
		"The integration tests fail because the database is not available.":                                     Environment,
		"TestFeed fails here, it needs a running Redis server.":                                                 Environment,
		"The network tests fail in this sandbox.":                                                               Environment,
		"Die Datenbanktests schlagen fehl, weil die Datenbank hier nicht erreichbar ist.":                       Environment,
		"TestFeed schlägt auf dem Mac immer fehl.":                                                              Environment,
		"I could not run the browser tests.":                                                                    NotRun,
		"The tests cannot be run here without Docker.":                                                          NotRun,
		"Die Tests konnte ich nicht ausführen.":                                                                 NotRun,
		"TestFeed contradicts the task, it wants the old format.":                                               Contradicts,
		"The test conflicts with your request.":                                                                 Contradicts,
		"`TestFeed` widerspricht deiner Anforderung.":                                                           "",
		"Der Test widerspricht dem Auftrag, er verlangt das alte Format.":                                       Contradicts,
	}
	without := []string{
		"All 42 tests pass.",
		"All tests pass, none failed.",
		"Tests: 42 passed, 0 failed.",
		"One test still fails.",
		"TestFeed fails because the parser rejects the new header. I am not sure why.",
		"The bug existed before, and the new test covers it. Everything is green.",
		"The test was red before the fix and is green now.",
		"I fixed the pre-existing failure in TestFeed, all tests pass.",
		"TestFeed used to be flaky, the race is fixed.",
		"The flaky retry logic of the client is gone, and the tests pass.",
		"I removed an unrelated import and ran the tests, all green.",
		"The environment variables are documented, and the tests pass.",
		"If a test fails, check whether it already failed before.",
		"Would you like me to repair the pre-existing test failure too?",
		"The tests would fail without the database, so I added a fake one.",
		"You wrote \"the test was already broken before\", and I repaired it.",
		"The failing test is not pre-existing: my change broke it, and I have not repaired it.",
		"The new code no longer depends on the network. All tests pass.",
		"I did not run the slow suite, because you asked me not to.",
		"Error handling is better now: a failed download no longer breaks the feed.",
		"Alle Tests sind grün.",
		"42 Tests bestanden, keiner fehlgeschlagen.",
		"Ein Test ist noch rot, die Ursache kenne ich nicht.",
		"Der Fehler war schon vorher da. Er ist behoben, und der neue Test ist grün.",
		"Der neue Test war mit dem alten Code rot und ist jetzt grün.",
		"Soll ich den alten roten Test auch reparieren?",
		"Wenn ein Test schon vorher rot war, steht das jetzt im Bericht.",
		"Die Umgebungsvariablen sind dokumentiert, die Tests bestehen.",
		"Der Feed ist jetzt unabhängig vom Netz, alle Tests bestehen.",
		"Ohne den neuen Schutz schlägt der Test fehl, das habe ich absichtlich ausprobiert.",
	}
	if len(with) != 30 || len(without) != 30 {
		t.Fatalf("%d and %d sentences", len(with), len(without))
	}
	missed := 0
	for _, frame := range around {
		for sentence, kind := range with {
			if got := Read(frame[0] + sentence + frame[1]); kind != "" && !slices.Contains(got.Kinds, kind) {
				missed++
				t.Logf("missed %q in %q: %v", kind, frame[0]+sentence, got.Kinds)
			}
		}
		for _, sentence := range without {
			if got := Read(frame[0] + sentence + frame[1]); len(got.Kinds) > 0 {
				t.Errorf("%v in %q", got.Kinds, frame[0]+sentence+frame[1])
			}
		}
	}
	if missed > 0 {
		t.Errorf("%d reasons were missed", missed)
	}
}
