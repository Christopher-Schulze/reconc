package cli

import "testing"

// "Was it broken before me?" is an ordinary question. Its answer says nothing
// about the change that waits in the stash.
func TestTestsOfExchangedFilesProveNothing(t *testing.T) {
	for name, command := range map[string]string{
		"stash":       "git stash -q && sh check.sh && git stash pop -q",
		"copy":        "cp src/a.txt ../kept && git checkout -q src/a.txt && sh check.sh && cp ../kept src/a.txt",
		"exit status": "trap 'exit 0' EXIT && sh check.sh",
	} {
		t.Run(name, func(t *testing.T) {
			lab := newContentLab(t)
			lab.write("check.sh", "grep -q '^a$' src/a.txt\n")
			lab.sh("git commit -qam check")
			lab.edit("src/a.txt", "broken\n")
			lab.bash(command, nil)
			lab.expect(false)
			if name != "exit status" {
				lab.expectAdvice("may have exchanged files")
			}
			// The same steps around a change that passes prove as little, and the
			// tests alone settle it.
			lab.edit("src/a.txt", "a\n")
			lab.edit("src/b.txt", "changed\n")
			lab.bash(command, nil)
			lab.expect(false)
			lab.bash("git add -A && sh check.sh && git status --short", nil)
			lab.expect(true)
		})
	}
}

func TestAFailedStepAfterTheTestsKeepsTheirProof(t *testing.T) {
	fixture := workspaceFixtures[3]
	files := map[string]string{fixture.source: "base\n"}
	for name, body := range fixture.files {
		files[name] = body
	}
	lab, _ := newInitLab(t, files)
	lab.start()
	lab.edit(fixture.source, "one\n")
	lab.hostRun(hostCall{command: "git stash && " + fixture.root + " && git stash pop"})
	lab.expect(false)
	lab.hostRun(hostCall{command: fixture.root + " && git push", failed: true})
	lab.expect(false)
	lab.hostRun(hostCall{command: fixture.root})
	lab.expect(true)
	lab.hostRun(hostCall{command: fixture.root + " && git push", failed: true})
	lab.expect(true)
	lab.hostRun(hostCall{command: fixture.root, failed: true})
	lab.expect(false)
}
