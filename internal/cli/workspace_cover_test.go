package cli

import (
	"strings"
	"testing"
)

func workspaceMember(name, dependencies string) string {
	return `{"name":"` + name + `","scripts":{"test":"node --test"},"dependencies":{` + dependencies + `}}`
}

// workspaceFixtures holds one workspace per ecosystem: b depends on a, c on b,
// and d on nothing.
var workspaceFixtures = []struct {
	name    string
	files   map[string]string
	source  string
	root    string
	onlyA   string
	advice  string
	between string
	// lab prefixes of the directories.
}{
	{
		name: "pnpm", source: "p/a/x.js", root: "pnpm -r test", onlyA: "pnpm --filter a test", advice: "pnpm --filter b --filter c test", between: "cd p/a && pnpm test",
		files: map[string]string{
			"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": "packages: ['p/*']\n",
			"p/a/package.json": workspaceMember("a", ""), "p/b/package.json": workspaceMember("b", `"a":"workspace:*"`),
			"p/c/package.json": workspaceMember("c", `"b":"workspace:*"`), "p/d/package.json": workspaceMember("d", ""),
		},
	},
	{
		name: "npm", source: "p/a/x.js", root: "npm test --workspaces --if-present", onlyA: "npm test -w a", advice: "npm test -w b -w c", between: "cd p/a && npm test",
		files: map[string]string{
			"package.json": `{"name":"root","workspaces":["p/*"]}`, "package-lock.json": "{}",
			"p/a/package.json": workspaceMember("a", ""), "p/b/package.json": workspaceMember("b", `"a":"*"`),
			"p/c/package.json": workspaceMember("c", `"b":"*"`), "p/d/package.json": workspaceMember("d", ""),
		},
	},
	{
		name: "cargo", source: "p/a/src/lib.rs", root: "cargo test --workspace", onlyA: "cargo test -p a", advice: "cargo test -p b -p c", between: "cd p/a && cargo test",
		files: map[string]string{
			"Cargo.toml": "[package]\nname = \"root\"\n[workspace]\nmembers = [\"p/*\"]\n", "src/lib.rs": "",
			"p/a/Cargo.toml": "[package]\nname = \"a\"\n", "p/b/Cargo.toml": "[package]\nname = \"b\"\n[dependencies]\na = { path = \"../a\" }\n",
			"p/c/Cargo.toml": "[package]\nname = \"c\"\n[dev-dependencies]\nb = { path = \"../b\" }\n", "p/d/Cargo.toml": "[package]\nname = \"d\"\n",
		},
	},
	{
		name: "go.work", source: "p/a/x.go", root: "go test work", onlyA: "go test ./p/a/...", advice: "go test ./p/b/... ./p/c/...", between: "cd p/a && go test ./...",
		files: map[string]string{
			"go.work": "go 1.27\nuse (\n\t./p/a\n\t./p/b\n\t./p/c\n\t./p/d\n)\n", "p/a/go.mod": "module x/a\n", "p/d/go.mod": "module x/d\n",
			"p/b/go.mod": "module x/b\nrequire x/a v0.0.0\n", "p/c/go.mod": "module x/c\nrequire x/b v0.0.0\n",
		},
	},
}

func TestWorkspaceChangeNeedsTheTestsOfDependents(t *testing.T) {
	for _, fixture := range workspaceFixtures {
		t.Run(fixture.name, func(t *testing.T) {
			fixture.files[fixture.source] = "base\n"
			lab, output := newInitLab(t, fixture.files)
			if policy := lab.policy(); !strings.Contains(policy, "cover: dependents") || !strings.Contains(policy, fixture.root) {
				t.Fatalf("init did not cover the workspace:\n%s\n%s", policy, output)
			}
			lab.start()
			lab.edit(fixture.source, "one\n")
			lab.expect(false)
			lab.hostRun(hostCall{command: fixture.onlyA})
			lab.expect(false)
			done, _ := lab.doneText()
			next, _, _ := runWithStdin(t, "", "next", lab.repo)
			for name, text := range map[string]string{"done": done, "next": next} {
				if !strings.Contains(text, fixture.advice) || !strings.Contains(text, "The change affects") {
					t.Errorf("%s does not name the missing packages and %q:\n%s", name, fixture.advice, text)
				}
			}
			if strings.Contains(done, "x/d") || strings.Contains(done, " d ") {
				t.Errorf("an independent package is asked for:\n%s", done)
			}
			lab.hostRun(hostCall{command: fixture.advice})
			lab.expect(true)

			// A later change of a leaf leaves the runs of the others valid.
			leaf := strings.Replace(fixture.source, "p/a/", "p/c/", 1)
			lab.edit(leaf, "leaf\n")
			lab.expect(false)
			lab.hostRun(hostCall{command: strings.Replace(fixture.between, "p/a", "p/c", 1)})
			lab.expect(true)

			lab.edit(fixture.source, "two\n")
			lab.expect(false)
			lab.hostRun(hostCall{command: fixture.root})
			lab.expect(true)

			lab.edit(fixture.source, "three\n")
			lab.hostRun(hostCall{command: fixture.between})
			lab.hostRun(hostCall{command: fixture.advice, failed: true})
			lab.expect(false)
			if text, _ := lab.doneText(); !strings.Contains(text, "The change affects") {
				t.Errorf("a failed run of the dependents: %s", text)
			}
		})
	}
}

func TestWorkspaceCoverEdges(t *testing.T) {
	pnpm := func(changes map[string]string) map[string]string {
		files := map[string]string{"p/a/x.js": "base\n"}
		for name, body := range workspaceFixtures[0].files {
			files[name] = body
		}
		for name, body := range changes {
			files[name] = body
		}
		return files
	}
	t.Run("untested dependent is a warning", func(t *testing.T) {
		lab, _ := newInitLab(t, pnpm(map[string]string{"p/c/package.json": `{"name":"c","dependencies":{"b":"workspace:*"}}`}))
		lab.start()
		lab.edit("p/a/x.js", "one\n")
		lab.hostRun(hostCall{command: "pnpm --filter a --filter b test"})
		lab.expect(true)
		if text, _ := lab.doneText(); strings.Count(text, "Untested package: c") != 1 || !strings.Contains(text, "warning:") {
			t.Errorf("done = %s", text)
		}
	})
	t.Run("custom script proves nothing", func(t *testing.T) {
		lab, _ := newInitLab(t, pnpm(nil))
		lab.start()
		lab.edit("p/a/x.js", "one\n")
		lab.hostRun(hostCall{command: "turbo run test"})
		lab.expect(false)
		if text, _ := lab.doneText(); !strings.Contains(text, "'pnpm --filter a --filter b --filter c test'\n") {
			t.Errorf("done does not name the missing tests:\n%s", text)
		}
	})
	t.Run("new dependency through the shell", func(t *testing.T) {
		lab, _ := newInitLab(t, pnpm(nil))
		lab.start()
		lab.edit("p/a/x.js", "one\n")
		lab.hostRun(hostCall{command: "pnpm --filter a --filter b --filter c test"})
		lab.expect(true)
		lab.write("p/d/package.json", workspaceMember("d", `"a":"workspace:*"`))
		lab.expect(false)
		if text, _ := lab.doneText(); !strings.Contains(text, "pnpm --filter d test") {
			t.Errorf("done = %s", text)
		}
	})
	t.Run("unreadable manifest", func(t *testing.T) {
		lab, _ := newInitLab(t, pnpm(nil))
		lab.start()
		lab.edit("p/b/package.json", `{"name":`)
		lab.hostRun(hostCall{command: "pnpm --filter b --filter c test"})
		lab.expect(false)
		if text, _ := lab.doneText(); !strings.Contains(text, "p/b/package.json is not readable") {
			t.Errorf("done = %s", text)
		}
		lab.hostRun(hostCall{command: "pnpm -r test"})
		lab.expect(true)
	})
	t.Run("root script covers everything", func(t *testing.T) {
		lab, _ := newInitLab(t, pnpm(map[string]string{"package.json": `{"name":"root","scripts":{"test":"turbo run test"}}`, "pnpm-lock.yaml": ""}))
		if policy := lab.policy(); strings.Contains(policy, "cover:") || !strings.Contains(policy, `"pnpm test"`) {
			t.Errorf("policy = %s", policy)
		}
	})
}
