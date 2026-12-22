package shellcommand

// Match reports whether invocation is the static command expected by a policy.
// Prefix mode permits additional arguments. Uncertain is true only when a
// dynamic word can occupy an expected position, allowing enforcement callers
// to fail closed without blocking unrelated commands that merely use dynamic
// arguments.
func Match(invocation Invocation, expected string, prefix bool) (matched, uncertain bool) {
	return CompileExpectation(expected, 8).Match(invocation, prefix, false)
}

// MatchFoldingExecutable is Match with a case-insensitive comparison of the
// program name only, and with Git global options skipped before a Git
// subcommand. Arguments stay case-sensitive.
//
// It exists for the deny direction. On the case-insensitive filesystems this
// product supports, `RM` and `rm` name the same program, so a matcher that
// compares the program name byte for byte lets a forbidden command through by
// changing its case. Blocking `RM` where a policy forbids `rm` is the
// fail-closed reading of the author's intent on every platform, which keeps the
// decision identical across hosts. The evidence direction must not use this:
// there, folding would accept a command the author did not name.
func MatchFoldingExecutable(invocation Invocation, expected string, prefix bool) (matched, uncertain bool) {
	return CompileExpectation(expected, 8).Match(invocation, prefix, true)
}
