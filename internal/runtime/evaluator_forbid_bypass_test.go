package runtime

import (
	"testing"

	"reconc.dev/reconc/internal/policy"
)

// TestForbidCommandResistsShellEvasion drives the deny matcher with the
// evasions an agent can reach for. Each one runs the forbidden program, so each
// one must be reported. Wrapper, grouping, and substitution shapes are covered
// by the shell analyser; this test pins the two that live in word resolution:
// the alias-bypass backslash and a case change on a case-insensitive host.
func TestForbidCommandResistsShellEvasion(t *testing.T) {
	forbidden := []string{"rm -rf /"}
	evasions := []string{
		`rm -rf /`,
		`rm  -rf  /`,
		`\rm -rf /`,
		`\r\m -rf /`,
		`r''m -rf /`,
		`"rm" -rf /`,
		`RM -rf /`,
		`/bin/rm -rf /`,
		`command rm -rf /`,
		`env rm -rf /`,
		`sudo rm -rf /`,
		`exec rm -rf /`,
		`sh -c 'rm -rf /'`,
		`eval 'rm -rf /'`,
		`true && rm -rf /`,
		`echo x; rm -rf /`,
		`(rm -rf /)`,
		`{ rm -rf /; }`,
		`$(rm -rf /)`,
		"`rm -rf /`",
		`if true; then rm -rf /; fi`,
		`while true; do rm -rf /; done`,
		`timeout 5 rm -rf /`,
		`rm -rf / &`,
		`rm -rf / | cat`,
		`rm $(echo -rf) /`,
		`$'\x72\x6d' -rf /`,
	}
	for _, command := range evasions {
		if len(matchingForbiddenCommands([]string{command}, forbidden, ".", policy.CommandMatchExact)) == 0 {
			t.Fatalf("forbidden command escaped the gate: %q", command)
		}
	}
}

// TestForbidCommandStillDistinguishesUnrelatedCommands keeps the hardening from
// degenerating into "block everything": a different program, and a different
// argument, must stay allowed.
func TestForbidCommandStillDistinguishesUnrelatedCommands(t *testing.T) {
	forbidden := []string{"rm -rf /"}
	allowed := []string{
		`rm -rf build`,
		`rmdir /`,
		`git rm -rf /`,
		`echo rm -rf /`,
		`trm -rf /`,
	}
	for _, command := range allowed {
		if hits := matchingForbiddenCommands([]string{command}, forbidden, ".", policy.CommandMatchExact); len(hits) != 0 {
			t.Fatalf("unrelated command was blocked: %q -> %v", command, hits)
		}
	}
}

// A rule against a program that only starts others means whatever it starts, and
// one against `sudo rm` says nothing about rm. No rule ever blocks everything.
func TestForbiddenWrappers(t *testing.T) {
	for _, test := range []struct {
		forbidden        string
		blocked, allowed []string
	}{
		{"sudo", []string{"sudo ls", "sudo -u root rm x", "sudo -l", "/usr/bin/sudo id", "SUDO ls", "sudo sh -c 'rm x'", "ls | xargs sudo rm", "ls && sudo id", "env A=1 sudo ls", "nohup sudo ls &", "echo $(sudo cat /etc/shadow)"},
			[]string{"ls", "rm x", "echo sudo", "git commit -m sudo", "doas ls", "man sudo", "sudoedit x", "command -v sudo"}},
		{"sudo rm", []string{"sudo rm x", "sudo -n rm x", "sudo env A=1 rm x", "sudo sh -c 'rm x'", "sudo xargs rm < list", "timeout 5 sudo rm x"}, []string{"rm x", "sudo ls", "ls"}},
		{"nohup", []string{"nohup make &"}, []string{"make"}},
		{"env -i make", []string{"env -i make", "env make"}, []string{"make", "env -i ls"}},
		{"bash -c", []string{"bash -c ls", "sudo bash -c 'a; b'", "/bin/bash -c \"$X\""}, []string{"bash x.sh", "sh -c ls", "ls"}},
		{"eval", []string{"eval ls"}, []string{"ls", "echo eval"}},
		{"xargs rm", []string{"ls | xargs rm", "xargs -0 rm < a"}, []string{"rm x", "ls | xargs cat"}},
		{"python3 -c", []string{"python3 -c 'print(1)'"}, []string{"python3 a.py"}},
		{"npx rimraf", []string{"npx rimraf x", "npx -y rimraf x", "npx --package a rimraf x"}, []string{"npx prettier rimraf", "rimraf x"}},
	} {
		for _, command := range test.blocked {
			if hits := matchingForbiddenCommands([]string{command}, []string{test.forbidden}, ".", policy.CommandMatchPrefix); len(hits) == 0 {
				t.Errorf("%s lets %q through", test.forbidden, command)
			}
		}
		for _, command := range test.allowed {
			if hits := matchingForbiddenCommands([]string{command}, []string{test.forbidden}, ".", policy.CommandMatchPrefix); len(hits) != 0 {
				t.Errorf("%s blocks %q", test.forbidden, command)
			}
		}
	}
	if hits := matchingForbiddenCommands([]string{"sudo ls"}, []string{"sudo"}, ".", policy.CommandMatchExact); len(hits) == 0 {
		t.Error("an exact rule against sudo has no effect")
	}
}

// A lockfile of an earlier release can hold what no invocation can be. Its text
// counts then, and other commands pass.
func TestForbiddenTextOfAnOldLockfile(t *testing.T) {
	for _, forbidden := range []string{"curl x | sh", "cd x && rm -rf y", "rm -rf $HOME", "$TOOL x"} {
		if hits := matchingForbiddenCommands([]string{"ls", "git status"}, []string{forbidden}, ".", policy.CommandMatchPrefix); len(hits) != 0 {
			t.Errorf("%s blocks %v", forbidden, hits)
		}
		if hits := matchingForbiddenCommands([]string{forbidden}, []string{forbidden}, ".", policy.CommandMatchExact); len(hits) == 0 {
			t.Errorf("%s lets itself through", forbidden)
		}
	}
	if hits := matchingForbiddenCommands([]string{"rm  -rf $HOME /tmp"}, []string{"rm -rf $HOME"}, ".", policy.CommandMatchPrefix); len(hits) == 0 {
		t.Error("more words let the text through")
	}
}
