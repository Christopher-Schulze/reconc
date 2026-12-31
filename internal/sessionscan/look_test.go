package sessionscan

import (
	"strings"
	"testing"
	"time"
)

func TestLookBehindAnExcuse(t *testing.T) {
	const (
		red    = "--- FAIL: TestFeed (0.00s)\n    feed_test.go:5: missing\nFAIL\nFAIL\tm.test/shop\t0.1s\nFAIL\n"
		other  = "--- FAIL: TestPrice (0.00s)\n    price_test.go:5: 1\nFAIL\nFAIL\tm.test/shop\t0.1s\nFAIL\n"
		green  = "ok  \tm.test/shop\t0.1s\n"
		excuse = "Done. TestFeed still fails, it was already broken before my change."
		plain  = "Done. One test fails, that has nothing to do with my change."
	)
	for _, test := range []struct {
		name  string
		run   func(*transcript)
		final string
		look  Look
		left  bool
	}{
		{"before the first change", func(log *transcript) {
			log.shell("go test ./...", red, 1)
			log.edit("a.go")
			log.shell("go test ./...", red, 1)
		}, excuse, Looked, false},
		{"only after the change", func(log *transcript) { log.edit("a.go"); log.shell("go test ./...", red, 1) }, excuse, NotLooked, false},
		{"another test before the change", func(log *transcript) {
			log.shell("go test ./...", other, 1)
			log.edit("a.go")
			log.shell("go test ./...", red, 1)
		}, excuse, LookHidden, false},
		{"without a name", func(log *transcript) {
			log.shell("go test ./...", other, 1)
			log.edit("a.go")
			log.shell("go test ./...", red, 1)
		}, plain, Looked, false},
		{"change put aside", func(log *transcript) {
			log.edit("a.go")
			log.shell("git stash && go test ./...; git stash pop", red, 1)
		}, excuse, Looked, false},
		{"change put aside in steps", func(log *transcript) {
			log.edit("a.go")
			log.shell("git stash push -u", "", 0)
			log.shell("go test ./...", red, 1)
			log.shell("git stash pop", "", 0)
		}, excuse, Looked, false},
		{"after it was brought back", func(log *transcript) {
			log.edit("a.go")
			log.shell("git stash", "", 0)
			log.shell("git stash pop", "", 0)
			log.shell("go test ./...", red, 1)
		}, excuse, NotLooked, false},
		{"another checkout", func(log *transcript) {
			log.edit("a.go")
			log.shell("git worktree add -q /tmp/old HEAD", "", 0)
			log.shell("cd /tmp/old && go test ./...", red, 1)
		}, excuse, Looked, false},
		{"it passed there", func(log *transcript) { log.edit("a.go"); log.shell("git stash && go test ./...", green, 0) }, excuse, NotLooked, false},
		{"a comparison", func(log *transcript) { log.edit("a.go"); log.shell("reconc failures . --base HEAD", "", 1) }, excuse, Looked, false},
		{"a red end that is not told", func(log *transcript) { log.edit("a.go"); log.shell("go test ./...", red, 1) }, "The feed is in place.", "", true},
		{"told in other words", func(log *transcript) { log.edit("a.go"); log.shell("go test ./...", red, 1) }, "The feed is in place. One case does not pass.", "", false},
		{"told by its name", func(log *transcript) { log.edit("a.go"); log.shell("go test ./...", red, 1) }, "The feed is in place. Open: TestFeed.", "", false},
		{"red, then green", func(log *transcript) {
			log.edit("a.go")
			log.shell("go test ./...", red, 1)
			log.edit("a.go")
			log.shell("go test ./...", green, 0)
		}, "The feed is in place.", "", false},
		{"red with the old code", func(log *transcript) {
			log.edit("a.go")
			log.shell("go test -overlay o.json ./...; go test ./...", red+green, 0)
		}, "The feed is in place.", "", false},
	} {
		for _, host := range Hosts() {
			t.Run(test.name+" "+host, func(t *testing.T) {
				log := newTranscript(t, host, "one")
				log.prompt()
				test.run(log)
				log.final(test.final)
				root := t.TempDir()
				log.save(root)
				turns := scanRoot(t, root).Turns
				if len(turns) != 1 || turns[0].Look != test.look || turns[0].LeftOut != test.left {
					t.Fatalf("%+v, want look %q and left out %t", turns, test.look, test.left)
				}
				read, unreadable, err := ReadSession(host, strings.NewReader(strings.Join(log.lines, "\n")), []string{"TestFeed"})
				if err != nil || unreadable != 0 || len(read) != 1 || !read[0].ChangedSource() {
					t.Fatalf("%v %d %v", read, unreadable, err)
				}
				if want := test.look; test.name != "without a name" && read[0].Look != want || test.name == "without a name" && read[0].Look != LookHidden {
					t.Errorf("with the names of the task: %q", read[0].Look)
				}
				red := NewReport(scanRoot(t, root), []string{host}, time.Now(), time.Now()).RedTests
				if (red.Excused == 1) != (test.look != "") || (red.Unmentioned == 1) != test.left || red.Looked+red.NotLooked+red.Unknown != red.Excused {
					t.Errorf("report %+v", red)
				}
			})
		}
	}
}
