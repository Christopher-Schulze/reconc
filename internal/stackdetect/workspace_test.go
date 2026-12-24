package stackdetect

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeWorkspace(t testing.TB, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func nodePackage(name, extra string) string {
	return `{"name":"` + name + `","scripts":{"test":"node --test"}` + extra + `}`
}

var pnpmWorkspace = map[string]string{
	"package.json":                         `{"name":"root","private":true}`,
	"pnpm-workspace.yaml":                  "packages:\n  - 'packages/*'\n  - 'apps/**'\n  - '!packages/ignored'\n",
	"packages/a/package.json":              nodePackage("@s/a", ""),
	"packages/b/package.json":              nodePackage("@s/b", `,"dependencies":{"@s/a":"workspace:*"}`),
	"packages/c/package.json":              nodePackage("@s/c", `,"devDependencies":{"renamed":"workspace:@s/b@^"},"private":true`),
	"packages/d/package.json":              `{"name":"@s/d","peerDependencies":{"@s/a":"*"}}`,
	"packages/e/package.json":              nodePackage("@s/e", `,"dependencies":{"@s/f":"*"}`),
	"packages/f/package.json":              nodePackage("@s/f", `,"dependencies":{"@s/e":"*"}`),
	"packages/ignored/package.json":        nodePackage("@s/ignored", `,"dependencies":{"@s/a":"*"}`),
	"apps/web/site/package.json":           nodePackage("site", `,"dependencies":{"local":"file:../../../packages/f"}`),
	"apps/web/node_modules/x/package.json": nodePackage("x", `,"dependencies":{"@s/a":"*"}`),
	"other/package.json":                   nodePackage("other", `,"dependencies":{"@s/a":"*"}`),
}

var cargoWorkspaceFiles = map[string]string{
	"Cargo.toml":                "[workspace]\nmembers = [\"crates/*\"]\nexclude = [\"crates/skipped\"]\n[workspace.dependencies]\ncore = { path = \"crates/core\" }\n",
	"crates/core/Cargo.toml":    "[package]\nname = \"core\"\n",
	"crates/api/Cargo.toml":     "[package]\nname = \"api\"\n[dependencies]\ncore = { workspace = true }\n",
	"crates/cli/Cargo.toml":     "[package]\nname = \"cli\"\n[target.'cfg(unix)'.dev-dependencies]\nrenamed = { path = \"../api\", package = \"api\" }\n",
	"crates/tool/Cargo.toml":    "[package]\nname = \"tool\"\n[dependencies]\nhidden = { path = \"../../hidden\" }\nserde = \"1\"\n",
	"hidden/Cargo.toml":         "[package]\nname = \"hidden\"\n",
	"crates/skipped/Cargo.toml": "[package]\nname = \"skipped\"\n[dependencies]\ncore = { path = \"../core\" }\n",
}

var goWorkspaceFiles = map[string]string{
	"go.work":        "go 1.27\n\nuse (\n\t./core\n\t./api\n\t./cli // tool\n)\n",
	"core/go.mod":    "module example.com/core\n\ngo 1.27\n",
	"api/go.mod":     "module example.com/api\n\nrequire example.com/core v0.0.0\n",
	"cli/go.mod":     "module example.com/cli\n\nrequire (\n\texample.com/api v0.0.0 // indirect\n)\nreplace example.com/api => ../api\n",
	"outside/go.mod": "module example.com/outside\n\nrequire example.com/core v0.0.0\n",
}

func TestWorkspaceAffectedPackages(t *testing.T) {
	for _, test := range []struct {
		name    string
		files   map[string]string
		program string
		paths   []string
		want    string
		outside string
	}{
		{"pnpm dependents", pnpmWorkspace, "pnpm", []string{"packages/a/index.js"}, "@s/a @s/b @s/c @s/d", ""},
		{"pnpm leaf", pnpmWorkspace, "pnpm", []string{"packages/c/index.js"}, "@s/c", ""},
		{"pnpm cycle", pnpmWorkspace, "pnpm", []string{"packages/e/index.js"}, "site @s/e @s/f", ""},
		{"pnpm outside", pnpmWorkspace, "pnpm", []string{"packages/ignored/index.js"}, "root", ""},
		{"pnpm lockfile alone", pnpmWorkspace, "pnpm", []string{"pnpm-lock.yaml"}, "root site @s/a @s/b @s/c @s/d @s/e @s/f", ""},
		{"pnpm lockfile with its manifest", pnpmWorkspace, "pnpm", []string{"pnpm-lock.yaml", "packages/c/package.json"}, "root @s/c", ""},
		{"cargo dependents", cargoWorkspaceFiles, "cargo", []string{"crates/core/src/lib.rs"}, "api cli core", ""},
		{"cargo path member", cargoWorkspaceFiles, "cargo", []string{"hidden/src/lib.rs"}, "tool hidden", ""},
		{"cargo shared manifest", cargoWorkspaceFiles, "cargo", []string{"Cargo.toml"}, "api cli core tool hidden", ""},
		{"cargo outside", cargoWorkspaceFiles, "cargo", []string{"crates/skipped/src/lib.rs"}, "", "crates/skipped/src/lib.rs"},
		{"go dependents", goWorkspaceFiles, "go", []string{"core/core.go"}, "example.com/api example.com/cli example.com/core", ""},
		{"go leaf", goWorkspaceFiles, "go", []string{"cli/main.go"}, "example.com/cli", ""},
		{"go import without require", map[string]string{
			"go.work": "use (\n./lib\n./app\n./tool\n./library\n)\n", "lib/go.mod": "module example.com/lib\n", "app/go.mod": "module example.com/app\n",
			"tool/go.mod": "module example.com/tool\n", "library/go.mod": "module example.com/library\n",
			"app/sub/app_test.go": "package app\n\nimport \"example.com/lib/part\"\n\nbroken {",
			"tool/tool.go":        "package tool\n\nimport _ \"example.com/library\"\n// example.com/lib\n",
			"tool/testdata/a.go":  "package a\n\nimport _ \"example.com/lib\"\n",
			"tool/other/go.mod":   "module example.com/other\n", "tool/other/a.go": "package a\n\nimport _ \"example.com/lib\"\n",
		}, "go", []string{"lib/part/part.go"}, "example.com/app example.com/lib", ""},
		{"go outside", goWorkspaceFiles, "go", []string{"outside/main.go"}, "", "outside/main.go"},
	} {
		t.Run(test.name, func(t *testing.T) {
			graph, err := LoadWorkspace(writeWorkspace(t, test.files), ".", test.program)
			if err != nil {
				t.Fatal(err)
			}
			affected, outside := graph.Affected(test.paths)
			if got := strings.Join(graph.Names(affected), " "); got != test.want || strings.Join(outside, " ") != test.outside {
				t.Errorf("affected = %q, outside = %q, want %q and %q", got, outside, test.want, test.outside)
			}
		})
	}
}

func TestWorkspaceCommandCoverage(t *testing.T) {
	const everything = "*"
	for _, test := range []struct {
		files   map[string]string
		command string
		// want is a list of names, * for all, or ? for an unknown reach.
		want string
	}{
		{pnpmWorkspace, "pnpm test", everything},
		{pnpmWorkspace, "pnpm -r test", "site @s/a @s/b @s/c @s/d @s/e @s/f"},
		{pnpmWorkspace, "pnpm --recursive run test --silent", "site @s/a @s/b @s/c @s/d @s/e @s/f"},
		{pnpmWorkspace, "pnpm --filter @s/b test", "@s/b"},
		{pnpmWorkspace, "pnpm --filter=b -F site run test", "site @s/b"},
		{pnpmWorkspace, "pnpm --filter '@s/*' test", "@s/a @s/b @s/c @s/d @s/e @s/f"},
		{pnpmWorkspace, "pnpm --filter ./packages/a test", "@s/a"},
		{pnpmWorkspace, "pnpm --filter '!@s/a' test", "site @s/b @s/c @s/d @s/e @s/f"},
		{pnpmWorkspace, "pnpm --filter '...@s/a' test", "?"},
		{pnpmWorkspace, "pnpm --filter '[origin/main]' test", "?"},
		{pnpmWorkspace, "pnpm --filter @s/b test --grep slow", "?"},
		{pnpmWorkspace, "pnpm --filter @s/b lint", "?"},
		{pnpmWorkspace, "pnpm -r --no-bail test", "?"},
		{pnpmWorkspace, "cd packages/b && pnpm test", "@s/b"},
		{pnpmWorkspace, "cd packages/b && pnpm test && cd ../a && CI=1 pnpm test", "@s/a @s/b"},
		{pnpmWorkspace, "(cd packages/b && pnpm test) && (cd packages/a && pnpm test)", "@s/a @s/b"},
		{pnpmWorkspace, "cd packages/b && pnpm test | tee log", "?"},
		{pnpmWorkspace, "cd packages/b && pnpm test || true", "?"},
		{pnpmWorkspace, "cd packages/b; pnpm test", "?"},
		{pnpmWorkspace, "! pnpm test", "?"},
		{pnpmWorkspace, "cd \"$DIR\" && pnpm test", "?"},
		{pnpmWorkspace, "ONLY=a pnpm test", "?"},
		{pnpmWorkspace, "turbo run test", "?"},
		{pnpmWorkspace, "npm test -w @s/b --workspace=packages/a", "@s/a @s/b"},
		{pnpmWorkspace, "npm test --workspaces --if-present", "site @s/a @s/b @s/c @s/d @s/e @s/f"},
		{pnpmWorkspace, "npm run test -w packages", "@s/a @s/b @s/c @s/d @s/e @s/f"},
		{pnpmWorkspace, "npm test -- -w @s/b", "?"},
		{pnpmWorkspace, "yarn workspace @s/b test", "@s/b"},
		{pnpmWorkspace, "yarn workspaces foreach -Apt run test", "?"},
		{pnpmWorkspace, "yarn workspaces foreach -A -pt run test", everything},
		{pnpmWorkspace, "yarn workspaces run test", "site @s/a @s/b @s/c @s/d @s/e @s/f"},
		{pnpmWorkspace, "bun run --filter '*' test", everything},
		{pnpmWorkspace, "cd packages && bun test", "@s/a @s/b @s/c @s/d @s/e @s/f"},
		{pnpmWorkspace, "bun test packages/a", "?"},
		{cargoWorkspaceFiles, "cargo test", everything},
		{cargoWorkspaceFiles, "cargo test --workspace --exclude api", "cli core tool hidden"},
		{cargoWorkspaceFiles, "cargo test -p api --package=cli --release", "api cli"},
		{cargoWorkspaceFiles, "cargo test -p api some_test", "?"},
		{cargoWorkspaceFiles, "cargo test --lib", "?"},
		{cargoWorkspaceFiles, "cd crates/api && cargo test", "api"},
		{cargoWorkspaceFiles, "cargo nextest run -p core", "core"},
		{goWorkspaceFiles, "go test work", everything},
		{goWorkspaceFiles, "go test ./core/... ./api/... -race", "example.com/api example.com/core"},
		{goWorkspaceFiles, "go test example.com/api/...", "example.com/api"},
		{goWorkspaceFiles, "go test ./...", ""},
		{goWorkspaceFiles, "go test ./core", ""},
		{goWorkspaceFiles, "cd core && go test ./...", "example.com/core"},
		{goWorkspaceFiles, "cd core && go test -run One ./...", "?"},
		{goWorkspaceFiles, "go vet work && go test work && git push", everything},
		{goWorkspaceFiles, "git stash && go test work", everything},
	} {
		graph, err := LoadWorkspace(writeWorkspace(t, test.files), ".", "")
		if err != nil {
			t.Fatal(err)
		}
		covered, known, _ := graph.Covered(test.command)
		got := strings.Join(graph.Names(covered), " ")
		if len(covered) == len(graph.Packages) {
			got = everything
		}
		if !known {
			got = "?"
		}
		if got != test.want {
			t.Errorf("%s covers %q, want %q", test.command, got, test.want)
		}
		if RunsPackageTests(test.command) != known {
			t.Errorf("%s: the hook and the evaluation disagree", test.command)
		}
	}
	graph, err := LoadWorkspace(writeWorkspace(t, goWorkspaceFiles), ".", "")
	if err != nil {
		t.Fatal(err)
	}
	if covered, known, _ := graph.Covered("git stash && go test work && git stash pop"); known || len(covered) > 0 {
		t.Errorf("tests of other content cover %v", graph.Names(covered))
	}
	for command, want := range map[string]bool{"go test work": true, "cd core && go test ./...": true, "go test work && git push": false} {
		if _, _, alone := graph.Covered(command); alone != want {
			t.Errorf("%s alone = %t, want %t", command, alone, want)
		}
	}
}

func TestWorkspaceTestCommandCoversWhatItNames(t *testing.T) {
	npm := map[string]string{"package-lock.json": "{}", "package.json": `{"workspaces":["p/*"]}`, "p/a/package.json": nodePackage("a", ""), "p/b/package.json": nodePackage("b", "")}
	with := func(manager string) map[string]string {
		return map[string]string{"package.json": `{"packageManager":"` + manager + `@1","workspaces":{"packages":["p/*"]}}`, "p/a/package.json": npm["p/a/package.json"], "p/b/package.json": npm["p/b/package.json"]}
	}
	nested := map[string]string{}
	for name, body := range goWorkspaceFiles {
		nested["back end/"+name] = body
	}
	for _, test := range []struct {
		directory string
		files     map[string]string
		paths     []string
		want      string
	}{
		{".", npm, []string{"p/a/x.js", "p/b/x.js"}, "npm test -w a -w b"},
		{".", with("yarn"), []string{"p/a/x.js", "p/b/x.js"}, "yarn workspace a test && yarn workspace b test"},
		{".", with("bun"), []string{"p/b/x.js"}, "bun run --filter b test"},
		{".", with("pnpm"), []string{"p/a/x.js", "p/b/x.js"}, "pnpm --filter a --filter b test"},
		{".", cargoWorkspaceFiles, []string{"crates/api/src/lib.rs"}, "cargo test -p api -p cli"},
		{".", goWorkspaceFiles, []string{"api/x.go"}, "go test ./api/... ./cli/..."},
		{"back end", nested, []string{"back end/cli/x.go"}, "cd 'back end' && go test ./cli/..."},
	} {
		graph, err := LoadWorkspace(writeWorkspace(t, test.files), test.directory, "")
		if err != nil {
			t.Fatal(err)
		}
		affected, _ := graph.Affected(test.paths)
		command := graph.TestCommand(affected)
		covered, known, _ := graph.Covered(command)
		if command != test.want || !known || !slices.Equal(graph.Names(covered), graph.Names(affected)) {
			t.Errorf("command = %q covering %v, want %q covering %v", command, graph.Names(covered), test.want, graph.Names(affected))
		}
	}
}

func TestWorkspaceRejectsUnreadableManifests(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"member":     {"package.json": `{"workspaces":["p/*"]}`, "p/a/package.json": `{"name":`},
		"root":       {"package.json": `{`},
		"yaml":       {"package.json": `{}`, "pnpm-workspace.yaml": "packages: [\n"},
		"workspaces": {"package.json": `{"workspaces":7}`},
		"pattern":    {"package.json": `{"workspaces":["p/[a"]}`},
		"oversized":  {"package.json": `{"workspaces":["p/*"]}`, "p/a/package.json": `{"name":"` + strings.Repeat("a", maxPackageJSONBytes) + `"}`},
		"cargo":      {"Cargo.toml": "[workspace\n"},
		"go.work":    {"go.work": "use (\n./a\n"},
		"go.mod":     {"go.work": "use ./a\n", "a/go.mod": "require (\n"},
		"missing":    {"go.work": "use ./a\n"},
	} {
		if graph, err := LoadWorkspace(writeWorkspace(t, files), ".", ""); err == nil || len(err.Error()) > 1000 {
			t.Errorf("%s: %d packages, %.200v", name, len(graph.Packages), err)
		}
	}
	for name, files := range map[string]map[string]string{
		"no manifest":    {"a.txt": ""},
		"single package": {"package.json": nodePackage("one", "")},
		"single crate":   {"Cargo.toml": "[package]\nname = \"one\"\n"},
		"outside member": {"package.json": `{"workspaces":["../elsewhere"]}`},
	} {
		graph, err := LoadWorkspace(writeWorkspace(t, files), ".", "")
		if err != nil || len(graph.Packages) > 1 {
			t.Errorf("%s: %d packages, %v", name, len(graph.Packages), err)
		}
	}
}

func largeWorkspace(t testing.TB, packages int) string {
	files := map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": "packages: ['packages/*']\n"}
	for index := range packages {
		dependencies := `,"dependencies":{"react":"^19.0.0","typescript":"^6.0.0","p` + fmt.Sprint(index/2) + `":"workspace:*"}`
		files[fmt.Sprintf("packages/p%d/package.json", index)] = nodePackage(fmt.Sprint("p", index), dependencies)
	}
	return writeWorkspace(t, files)
}

func TestWorkspaceGraphIsFast(t *testing.T) {
	root := largeWorkspace(t, 200)
	var times []time.Duration
	for range 21 {
		started := time.Now()
		graph, err := LoadWorkspace(root, ".", "pnpm")
		if err != nil || len(graph.Packages) != 201 {
			t.Fatalf("%d packages, %v", len(graph.Packages), err)
		}
		graph.Affected([]string{"packages/p0/index.js"})
		times = append(times, time.Since(started))
	}
	slices.Sort(times)
	t.Logf("median %s", times[10])
	// The budget is 5 ms on an idle machine; a loaded one needs room.
	if times[0] > 25*time.Millisecond {
		t.Errorf("fastest graph of 200 packages took %s", times[0])
	}
}
