package compiler

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/templates"
)

var (
	// namedClass is a part of a path that web frameworks use as the name of a
	// directory, such as [slug], and that a glob reads as one letter.
	namedClass = lazyregexp.New(`^\[{1,2}(\.\.\.)?([A-Za-z_][A-Za-z0-9_-]+)\]{1,2}$`)
	// joinedStars stand beside other letters, where two stars are one.
	joinedStars = lazyregexp.New(`^\*\*[^/*]|[^/*]\*\*$`)
)

// misleadingPathWarnings flags what the files of the repository contradict, such as
// a pattern that names a directory and a script that is not there. They say nothing
// about the policy itself, so they stay out of the lockfile.
func misleadingPathWarnings(root string, rules []policy.Rule) []string {
	type field struct {
		name     string
		patterns []string
	}
	warnings := []string{}
	seen := map[string]bool{}
	warn := func(rule policy.Rule, format string, values ...any) {
		if text := "rule '" + rule.ID + "': " + fmt.Sprintf(format, values...); !seen[text] {
			seen[text] = true
			warnings = append(warnings, text)
		}
	}
	script := func(rule policy.Rule, name, script string) {
		if script == "" {
			return
		}
		if variables, err := templates.Variables(script); err != nil || len(variables) > 0 {
			return
		}
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(script)))
		switch {
		case err != nil && strings.ContainsAny(strings.TrimSpace(script), " \t"):
			warn(rule, "%s %q is no file here; put the words behind the name into args", name, script)
		case err != nil:
			warn(rule, "%s %q does not exist, so the rule blocks every file that it concerns", name, script)
		case !info.Mode().IsRegular():
			warn(rule, "%s %q is no file, so the rule blocks every file that it concerns", name, script)
		case filepath.Separator == '/' && info.Mode().Perm()&0o111 == 0:
			warn(rule, "%s %q is not executable, so the rule blocks every file that it concerns; run `chmod +x %s`", name, script, script)
		}
	}
	for _, rule := range rules {
		fields := []field{
			{"scope paths", rule.ScopePaths}, {"paths", rule.Paths}, {"exclude_paths", rule.ExcludePaths}, {"before_paths", rule.BeforePaths},
			{"when_paths", rule.WhenPaths}, {"test_paths", rule.TestPaths},
		}
		script(rule, "script", rule.Script)
		for index, check := range rule.Checks {
			fields = append(fields, field{fmt.Sprintf("checks[%d].paths", index), check.Paths})
			script(rule, fmt.Sprintf("checks[%d].script", index), check.Script)
		}
		for _, one := range fields {
			for _, pattern := range one.patterns {
				pattern = strings.TrimSpace(pattern)
				if !strings.ContainsAny(pattern, `*?[{\`) {
					if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(pattern))); err == nil && info.IsDir() {
						warn(rule, "%s pattern %q is a directory here, and rules look at files; write %q", one.name, pattern, path.Join(pattern, "**"))
					}
					continue
				}
				if strings.ContainsAny(pattern, `{\`) {
					continue
				}
				parts := strings.Split(pattern, "/")
				for index, part := range parts {
					switch {
					case meansName(root, parts[:index], part):
						escaped := strings.NewReplacer("[", `\[`, "]", `\]`).Replace(part)
						warn(rule, "%s pattern %q reads %s as one of its letters; write %s for a directory or file of that name", one.name, pattern, part, escaped)
					case part != "**" && joinedStars.MatchString(part):
						warn(rule, "%s pattern %q stays in one directory, because two stars span directories only as a part of their own; write %q for all levels", one.name, pattern,
							strings.Replace(pattern, part, strings.Replace(strings.Replace(part, "**", "**/*", 1), "/**/", "/", 1), 1))
					}
				}
			}
		}
	}
	return warnings
}

// meansName reports a class that most likely is the name of a directory: it exists
// here, or it reads like a word. A range such as [a-z] does not.
func meansName(root string, above []string, part string) bool {
	match := namedClass.FindStringSubmatch(part)
	if match == nil {
		return false
	}
	if above := strings.Join(above, "/"); !strings.ContainsAny(above, "*?[") {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(above), part)); err == nil {
			return true
		}
	}
	name := match[2]
	for index := 1; index+1 < len(name); index++ {
		if name[index] == '-' && name[index-1] < name[index+1] {
			return false
		}
	}
	return match[1] != "" || len(name) > 3
}
