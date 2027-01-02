package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// scriptKey covers a run of Jest, Vitest, the runner of Node, or the TypeScript compiler, also
// through npm and npx, for a project that only computes. It returns an error for everything
// else. The compiler runs nothing of a project, so any project is fine for it.
func scriptKey(arguments []string) (string, error) {
	if len(arguments) == 0 {
		return "", real("command")
	}
	program, rest := path.Base(filepath.ToSlash(arguments[0])), arguments[1:]
	runs := true
	switch {
	case program == "jest" || program == "jest.js" || program == "vitest" || program == "vitest.mjs":
	case program == "npx" && len(rest) > 0 && (rest[0] == "jest" || rest[0] == "vitest"):
		rest = rest[1:]
	case program == "npm" && len(rest) > 0 && (rest[0] == "test" || rest[0] == "run"):
		rest = rest[1:]
	case arguments[0] == "--test":
	case program == "tsc":
		runs = false
	default:
		return "", real("command")
	}
	for _, argument := range rest {
		name, _, _ := strings.Cut(argument, "=")
		if filepath.IsAbs(argument) || strings.Contains(argument, "..") || slices.Contains([]string{"--watch", "--watchAll", "--config", "-c", "--globalSetup", "--import", "--require", "--outputFile", "--outDir", "-w", "--init", "--build", "-b"}, name) {
			return "", real("argument", argument)
		}
	}
	// Reconc notes entries through this setting, and what it loads writes files.
	if os.Getenv("NODE_OPTIONS") != "" {
		return "", real("NODE_OPTIONS")
	}
	root, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for above := root; above != filepath.Dir(above); above = filepath.Dir(above) {
		if isFile(filepath.Join(above, "package.json")) || isFile(filepath.Join(above, "tsconfig.json")) {
			root = above
		}
	}
	key := sha256.New()
	fmt.Fprintf(key, "script 1 %q %q\n", arguments, root)
	directory, err := os.Getwd()
	if err != nil {
		return "", err
	}
	fmt.Fprintf(key, "%q\n", directory)
	scriptEnvironment(key)
	// Of all that PATH names, these are the programs that a runner starts.
	for _, name := range []string{"node", "npm", "npx", "sh"} {
		program, err := exec.LookPath(name)
		if err == nil {
			program, err = filepath.EvalSymlinks(program)
		}
		fmt.Fprintf(key, "%s %q %t\n", name, program, err == nil)
	}
	if err := scriptTree(key, root, runs); err != nil {
		return "", err
	}
	return hex.EncodeToString(key.Sum(nil)[:20]), nil
}

// scriptEnvironment adds the settings that a runner or a project can read.
func scriptEnvironment(key io.Writer) {
	entries := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		// A runner of CI says in these which run it is. Vitest asks whether it is one, and where.
		if strings.HasPrefix(name, "GITHUB_") {
			return name != "GITHUB_ACTIONS" && name != "GITHUB_WORKSPACE"
		}
		if strings.HasPrefix(name, "RUNNER_") || strings.HasPrefix(name, "ACTIONS_") || strings.HasPrefix(name, "SYSTEMD_") || slices.Contains([]string{"INVOCATION_ID", "JOURNAL_STREAM", "ImageVersion"}, name) {
			return true
		}
		// The tests and their scripts read these and hand them to no project.
		if slices.Contains([]string{"RECONC_TEST_OTHER", "RECONC_TEST_SOURCE", "RECONC_TEST_USAGE", "RECONC_TEST_PART"}, name) {
			return true
		}
		// These change from one terminal to the next and no runner asks for them.
		return slices.Contains([]string{"_", "PATH", "OLDPWD", "SHLVL", "TMPDIR", "MANPATH", "INFOPATH", "TERMINFO", "TERM_PROGRAM_VERSION", "TERM_SESSION_ID", "WINDOWID", "SSH_AUTH_SOCK", "SECURITYSESSIONID", "GO", "GOFLAGS", "MAKE", "MAKEFLAGS", "MAKELEVEL", "MFLAGS", "MAKEFILES", "MAKE_TERMOUT", "MAKE_TERMERR", "MAKEOVERRIDES"}, name) || strings.HasPrefix(name, "CLAUDE_") || strings.HasPrefix(name, "ITERM_")
	})
	slices.Sort(entries)
	fmt.Fprintf(key, "%q\n", entries)
}

// acts are words of a script that could do more than compute, or the same in another way next
// time. A word in a text counts as well, which only costs a run.
var acts = regexp.MustCompile(`\b(process|Date|performance|setTimeout|setInterval|setImmediate|nextTick|fetch|WebSocket|Worker|eval|Function|globalThis|global|require\.cache|Atomics|SharedArrayBuffer|FinalizationRegistry|WeakRef|Math\.random|randomUUID|import\.meta|useRealTimers|useFakeTimers|concurrent|__dirname|__filename|toMatchSnapshot|toMatchInlineSnapshot|Snapshot)\b|import\(`)

// loads finds what a script loads.
var loads = regexp.MustCompile(`(?:\bfrom\s*|\bimport\s*|\brequire\s*\(\s*|\bmock\s*\(\s*)["'` + "`]([^\"'`]+)[\"'`]")

var knownModules = []string{"vitest", "@jest/globals", "node:test", "node:assert", "node:assert/strict", "assert"}

// knownScripts holds if npm only starts these runners for a package.
func knownScripts(body []byte) bool {
	var manifest struct{ Scripts map[string]string }
	if json.Unmarshal(body, &manifest) != nil {
		return false
	}
	for _, script := range manifest.Scripts {
		for _, command := range strings.Split(script, "&&") {
			words := strings.Fields(command)
			if strings.ContainsAny(command, ";|&$`<>()'\"") || len(words) == 0 || !slices.Contains([]string{"jest", "vitest", "tsc"}, words[0]) &&
				(len(words) < 2 || words[0]+" "+words[1] != "node --test" && words[0]+" "+words[1] != "npm run") {
				return false
			}
		}
	}
	return true
}

func scriptTree(key interface{ Write([]byte) (int, error) }, root string, runs bool) error {
	files, size := 0, int64(0)
	return filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			// The packages of the tests lie in one fixed place, whose content has a version.
			target, err := filepath.EvalSymlinks(name)
			lock := ".package-lock.json"
			if filepath.Base(filepath.Dir(name)) == "node_modules" {
				lock = "package.json"
			} else if entry.Name() != "node_modules" {
				return real("link", relative)
			}
			if err != nil {
				return err
			}
			version, err := fileDigest(filepath.Join(target, lock))
			if err != nil {
				return real("packages", relative)
			}
			fmt.Fprintf(key, "packages %q %q %s\n", relative, target, version)
			return nil
		}
		if entry.IsDir() {
			if relative == ".git" || relative == ".reconc" {
				return fs.SkipDir
			}
			fmt.Fprintf(key, "directory %q\n", relative)
			return nil
		}
		if !entry.Type().IsRegular() {
			return real("file", relative)
		}
		body, err := readFile(name)
		if err != nil {
			return err
		}
		if files, size = files+1, size+int64(len(body)); files > maxTreeFiles || size > maxTreeBytes {
			return real("size")
		}
		fmt.Fprintf(key, "file %q %x\n", relative, sha256.Sum256(body))
		if path.Base(relative) == "package.json" && !knownScripts(body) {
			return real("scripts", relative)
		}
		if !runs || !slices.Contains([]string{".js", ".mjs", ".cjs", ".jsx", ".ts", ".mts", ".cts", ".tsx"}, path.Ext(relative)) {
			return nil
		}
		if word := acts.Find(body); word != nil {
			return real("script", relative, string(word))
		}
		for _, load := range loads.FindAllSubmatch(body, -1) {
			if module := string(load[1]); !strings.HasPrefix(module, "./") && !strings.HasPrefix(module, "../") && !slices.Contains(knownModules, module) {
				return real("module", module)
			}
		}
		return nil
	})
}
