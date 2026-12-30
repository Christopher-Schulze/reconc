package challengerun

import (
	"context"
	"encoding/json"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/testresult"
)

// Files that say which packages a project installs. Go needs none of them,
// because it takes the packages of every revision from its own go.mod.
var (
	scriptLocks        = []string{"package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml", "bun.lock", "bun.lockb"}
	pythonLocks        = []string{"Pipfile", "Pipfile.lock", "poetry.lock", "uv.lock", "pdm.lock", "pylock.toml", "setup.py"}
	pythonRequirements = lazyregexp.New(`(?:^|/)(?:(?:[^/]*[-_.])?(?:requirements|constraints)(?:[-_.][^/]*)?|(?:requirements|constraints)/[^/]+)\.(?:txt|in)$|(?:^|/)environment[^/]*\.ya?ml$`)
	packageFields      = []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies", "bundleDependencies", "bundledDependencies", "overrides", "resolutions", "pnpm", "catalog", "catalogs", "workspaces"}
)

// judgeDependencies takes back what the earlier revision showed if the change
// names other packages. An earlier run has only the installed ones, so its
// failure can come from them.
func (c *comparison) judgeDependencies(ctx context.Context) {
	changed := ""
	for _, file := range c.changes {
		if c.changesDependencies(ctx, file) {
			changed = file.path
			break
		}
	}
	if changed == "" {
		return
	}
	for i := range c.report.Tests {
		row := &c.report.Tests[i]
		if row.Match == testresult.Same || row.Match == testresult.Different {
			row.Before, row.Match = testresult.Unknown, testresult.CannotTell
			row.Reason = changed + " may ask for other packages now, and the earlier run had only the installed ones"
		}
	}
}

func (c *comparison) changesDependencies(ctx context.Context, file changedFile) bool {
	name := path.Base(file.path)
	switch {
	case c.script && name == "package.json":
		return !reflect.DeepEqual(c.dependencyFields(ctx, file, packageDependencies))
	case c.script:
		return slices.Contains(scriptLocks, name)
	case c.python() && name == "pyproject.toml":
		return !reflect.DeepEqual(c.dependencyFields(ctx, file, projectDependencies))
	case c.python() && name == "setup.cfg":
		return !reflect.DeepEqual(c.dependencyFields(ctx, file, setupDependencies))
	case c.python():
		return slices.Contains(pythonLocks, name) || pythonRequirements.MatchString(file.path)
	}
	return false
}

// dependencyFields reads what both versions of a file say about packages.
func (c *comparison) dependencyFields(ctx context.Context, file changedFile, read func([]byte) any) (old, present any) {
	if file.inBase {
		if text, err := git(ctx, c.checkout, "show", c.report.Base+":"+file.path); err == nil {
			old = read([]byte(text))
		}
	}
	if body, err := boundedio.ReadRegularFile(filepath.Join(c.checkout, filepath.FromSlash(file.path)), maxSourceFile); err == nil {
		present = read(body)
	}
	return old, present
}

func packageDependencies(body []byte) any {
	var all map[string]any
	if json.Unmarshal(body, &all) != nil {
		// Unreadable versions count as different.
		return string(body)
	}
	found := map[string]any{}
	for _, field := range packageFields {
		if value, ok := all[field]; ok {
			found[field] = value
		}
	}
	return found
}

// setupDependencies keeps the sections of setup.cfg that name packages. The others
// are settings of all kinds of tools.
func setupDependencies(body []byte) any {
	var kept []string
	section := ""
	for line := range strings.Lines(string(body)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			section = strings.Trim(line, "[]")
		}
		if section == "options" || section == "options.extras_require" {
			kept = append(kept, line)
		}
	}
	return kept
}

// projectDependencies keeps every part of pyproject.toml whose name speaks of
// dependencies, because each tool has places of its own.
func projectDependencies(body []byte) any {
	var all map[string]any
	if toml.Unmarshal(body, &all) != nil {
		return string(body)
	}
	found := map[string]any{}
	var collect func(place string, values map[string]any)
	collect = func(place string, values map[string]any) {
		for name, value := range values {
			at := place + "/" + name
			if strings.Contains(name, "dependencies") || strings.Contains(name, "dependency-groups") || at == "/build-system/requires" || strings.HasSuffix(at, "/sources") || at == "/project/requires-python" {
				found[at] = value
			} else if inner, ok := value.(map[string]any); ok {
				collect(at, inner)
			}
		}
	}
	collect("", all)
	return found
}
