package stackdetect

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"
	"reconc.dev/reconc/internal/boundedio"
)

const (
	maxWorkspacePackages  = 4096
	maxWorkspaceDirectory = 20000
	maxWorkspacePatterns  = 512
	maxWorkspaceGoFiles   = 50000
	maxGoFileBytes        = 64 << 20
)

// WorkspacePackage is one member of a workspace.
type WorkspacePackage struct {
	Name  string
	Root  string
	Stack string
	// Untested is true for a package that names no test script.
	Untested bool

	dependencies []string
	dependents   []int
}

// Workspace is the dependency graph of the packages below one directory. It
// comes from manifests, for Go also from the imports.
type Workspace struct {
	// Directory holds the workspace manifests, relative to the repository.
	Directory string
	Packages  []WorkspacePackage

	managers []string
	// virtual lists the stacks whose workspace root is no package itself.
	virtual []string
	// defaults is true when a plain `cargo test` at the root leaves members out.
	defaults bool
}

// workspaceRootFiles apply to every package of their stack. A lockfile that
// changes together with a manifest belongs to that manifest.
var workspaceRootFiles = map[string][]string{
	"javascript": {"package.json", "pnpm-workspace.yaml", ".npmrc", ".yarnrc.yml", "bunfig.toml"},
	"rust":       {"Cargo.toml", "rust-toolchain", "rust-toolchain.toml", ".cargo/config.toml"},
	"go":         {"go.work"},
}

var workspaceLockfiles = map[string][]string{
	"javascript": {"package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock", "bun.lockb"},
	"rust":       {"Cargo.lock"},
	"go":         {"go.work.sum"},
}

var workspaceManifests = map[string]string{"javascript": "package.json", "rust": "Cargo.toml", "go": "go.mod"}

// LoadWorkspace reads the workspace whose root is directory, a slash path
// relative to root. A repository without a workspace has no packages. program
// limits the graph to the stack of a test command; an unknown one means every
// stack.
func LoadWorkspace(root, directory, program string) (Workspace, error) {
	directory = path.Clean(directory)
	if !filepath.IsLocal(filepath.FromSlash(directory)) {
		return Workspace{}, fmt.Errorf("workspace directory %q leaves the repository", directory)
	}
	loader := workspaceLoader{root: root, workspace: Workspace{Directory: directory}}
	stacks := []string{"javascript", "rust", "go"}
	if stack, known := map[string]string{
		"npm": "javascript", "pnpm": "javascript", "yarn": "javascript", "bun": "javascript", "cargo": "rust", "go": "go",
	}[program]; known {
		stacks = []string{stack}
	}
	for _, stack := range stacks {
		read := map[string]func() error{"javascript": loader.node, "rust": loader.cargo, "go": loader.goWork}[stack]
		if err := read(); err != nil {
			return Workspace{}, err
		}
	}
	loader.workspace.link()
	return loader.workspace, nil
}

type workspaceLoader struct {
	root      string
	workspace Workspace
	visited   int
}

func (loader *workspaceLoader) read(relative string) ([]byte, error) {
	body, err := boundedio.ReadRegularFile(filepath.Join(loader.root, filepath.FromSlash(relative)), maxPackageJSONBytes)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", relative, err)
	}
	return body, err
}

type nodeManifest struct {
	Name           string            `json:"name"`
	PackageManager string            `json:"packageManager"`
	Scripts        map[string]string `json:"scripts"`
	Workspaces     json.RawMessage   `json:"workspaces"`
	Dependencies   map[string]string `json:"dependencies"`
	Development    map[string]string `json:"devDependencies"`
	Peer           map[string]string `json:"peerDependencies"`
	Optional       map[string]string `json:"optionalDependencies"`
}

func (loader *workspaceLoader) node() error {
	directory := loader.workspace.Directory
	rootManifest := path.Join(directory, "package.json")
	body, err := loader.read(rootManifest)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var manifest nodeManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return fmt.Errorf("%s is not readable JSON: %w", rootManifest, err)
	}
	var patterns []string
	pnpm := false
	switch body, err := loader.read(path.Join(directory, "pnpm-workspace.yaml")); {
	case err == nil:
		pnpm = true
		var file struct {
			Packages []string `yaml:"packages"`
		}
		if err := yaml.Unmarshal(body, &file); err != nil {
			return fmt.Errorf("%s is not readable YAML: %w", path.Join(directory, "pnpm-workspace.yaml"), err)
		}
		patterns = file.Packages
	case !errors.Is(err, fs.ErrNotExist):
		return err
	case len(manifest.Workspaces) > 0:
		var object struct {
			Packages []string `json:"packages"`
		}
		if json.Unmarshal(manifest.Workspaces, &patterns) != nil {
			if err := json.Unmarshal(manifest.Workspaces, &object); err != nil {
				return fmt.Errorf("%s has unreadable workspaces: %w", rootManifest, err)
			}
			patterns = object.Packages
		}
	}
	if len(patterns) == 0 {
		return nil
	}
	loader.workspace.managers = loader.nodeManagers(manifest.PackageManager, pnpm)
	members, err := loader.members(patterns, nil, "package.json")
	if err != nil {
		return err
	}
	manifests := make([]nodeManifest, len(members))
	if err := loader.each(members, "package.json", func(index int, body []byte) error {
		return json.Unmarshal(body, &manifests[index])
	}); err != nil {
		return err
	}
	loader.addNode(directory, manifest)
	for index, member := range members {
		if member != directory {
			loader.addNode(member, manifests[index])
		}
	}
	return nil
}

func (loader *workspaceLoader) nodeManagers(declared string, pnpm bool) []string {
	if name, _, _ := strings.Cut(declared, "@"); slices.Contains([]string{"npm", "pnpm", "yarn", "bun"}, name) {
		return []string{name}
	}
	if pnpm {
		return []string{"pnpm"}
	}
	var managers []string
	for _, lock := range [][2]string{{"bun.lock", "bun"}, {"bun.lockb", "bun"}, {"yarn.lock", "yarn"}, {"package-lock.json", "npm"}, {"npm-shrinkwrap.json", "npm"}} {
		if regularFile(filepath.Join(loader.root, filepath.FromSlash(loader.workspace.Directory), lock[0])) && !slices.Contains(managers, lock[1]) {
			managers = append(managers, lock[1])
		}
	}
	return managers
}

func (loader *workspaceLoader) addNode(root string, manifest nodeManifest) {
	script := strings.TrimSpace(manifest.Scripts["test"])
	one := WorkspacePackage{
		Name: manifest.Name, Root: root, Stack: "javascript", Untested: script == "" || strings.Contains(script, "no test specified"),
	}
	for _, group := range []map[string]string{manifest.Dependencies, manifest.Development, manifest.Peer, manifest.Optional} {
		for name, version := range group {
			one.dependencies = append(one.dependencies, name)
			// "alias": "workspace:name@^" depends on name.
			if target, found := strings.CutPrefix(version, "workspace:"); found {
				if at := strings.LastIndex(target, "@"); at > 0 {
					one.dependencies = append(one.dependencies, target[:at])
				}
			}
			for _, prefix := range []string{"file:", "link:", "portal:", "workspace:"} {
				if target, found := strings.CutPrefix(version, prefix); found && strings.HasPrefix(target, ".") {
					one.dependencies = append(one.dependencies, "\x00"+path.Join(root, target))
				}
			}
		}
	}
	loader.workspace.Packages = append(loader.workspace.Packages, one)
}

type cargoDependencies map[string]any

type cargoManifest struct {
	Package *struct {
		Name string `toml:"name"`
	} `toml:"package"`
	Workspace *struct {
		Members      []string          `toml:"members"`
		Exclude      []string          `toml:"exclude"`
		Defaults     []string          `toml:"default-members"`
		Dependencies cargoDependencies `toml:"dependencies"`
	} `toml:"workspace"`
	Dependencies cargoDependencies `toml:"dependencies"`
	Development  cargoDependencies `toml:"dev-dependencies"`
	Build        cargoDependencies `toml:"build-dependencies"`
	Target       map[string]struct {
		Dependencies cargoDependencies `toml:"dependencies"`
		Development  cargoDependencies `toml:"dev-dependencies"`
		Build        cargoDependencies `toml:"build-dependencies"`
	} `toml:"target"`
}

func (manifest cargoManifest) dependencies() []cargoDependencies {
	groups := []cargoDependencies{manifest.Dependencies, manifest.Development, manifest.Build}
	for _, target := range manifest.Target {
		groups = append(groups, target.Dependencies, target.Development, target.Build)
	}
	return groups
}

func (loader *workspaceLoader) cargo() error {
	directory := loader.workspace.Directory
	rootManifest := path.Join(directory, "Cargo.toml")
	body, err := loader.read(rootManifest)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var manifest cargoManifest
	if err := toml.Unmarshal(body, &manifest); err != nil {
		return fmt.Errorf("%s is not readable TOML: %w", rootManifest, err)
	}
	if manifest.Workspace == nil {
		return nil
	}
	members, err := loader.members(manifest.Workspace.Members, manifest.Workspace.Exclude, "Cargo.toml")
	if err != nil {
		return err
	}
	shared := map[string]string{}
	for name, value := range manifest.Workspace.Dependencies {
		if table, ok := value.(map[string]any); ok {
			if target, ok := table["path"].(string); ok {
				shared[name] = path.Join(directory, target)
			}
		}
	}
	if manifest.Package != nil {
		members = append([]string{directory}, slices.DeleteFunc(members, func(member string) bool { return member == directory })...)
	} else {
		loader.workspace.virtual = append(loader.workspace.virtual, "rust")
		loader.workspace.defaults = len(manifest.Workspace.Defaults) > 0
	}
	// A path dependency below the workspace is a member without being listed.
	seen := map[string]bool{}
	for len(members) > 0 {
		if len(seen)+len(members) > maxWorkspacePackages {
			return fmt.Errorf("%s has more than %d packages", rootManifest, maxWorkspacePackages)
		}
		manifests := make([]cargoManifest, len(members))
		if err := loader.each(members, "Cargo.toml", func(index int, body []byte) error {
			return toml.Unmarshal(body, &manifests[index])
		}); err != nil {
			return err
		}
		for _, member := range members {
			seen[member] = true
		}
		var found []string
		for index, member := range members {
			if manifests[index].Package == nil {
				continue
			}
			one := WorkspacePackage{Name: manifests[index].Package.Name, Root: member, Stack: "rust"}
			for _, group := range manifests[index].dependencies() {
				for name, value := range group {
					table, _ := value.(map[string]any)
					target, _ := table["path"].(string)
					if inherited, _ := table["workspace"].(bool); inherited {
						target = shared[name]
					} else if target != "" {
						target = path.Join(member, target)
					}
					if target == "" {
						continue
					}
					one.dependencies = append(one.dependencies, "\x00"+target)
					if !seen[target] && !slices.Contains(found, target) && within(directory, target) && !matchesAny(directory, manifest.Workspace.Exclude, target) &&
						regularFile(filepath.Join(loader.root, filepath.FromSlash(target), "Cargo.toml")) {
						found = append(found, target)
					}
				}
			}
			loader.workspace.Packages = append(loader.workspace.Packages, one)
		}
		slices.Sort(found)
		members = found
	}
	return nil
}

func (loader *workspaceLoader) goWork() error {
	directory := loader.workspace.Directory
	manifest := path.Join(directory, "go.work")
	if _, err := loader.read(manifest); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	members, err := readGoWorkspaceMembers(loader.root, manifest, directory)
	if err != nil {
		return fmt.Errorf("%s is not readable: %w", manifest, err)
	}
	if len(members) > maxWorkspacePackages {
		return fmt.Errorf("%s has more than %d packages", manifest, maxWorkspacePackages)
	}
	members = slices.Compact(members)
	packages := make([]WorkspacePackage, len(members))
	if err := loader.each(members, "go.mod", func(index int, body []byte) error {
		packages[index] = WorkspacePackage{Root: members[index], Stack: "go"}
		return packages[index].goModule(string(body))
	}); err != nil {
		return err
	}
	if !slices.Contains(members, directory) {
		loader.workspace.virtual = append(loader.workspace.virtual, "go")
	}
	if err := loader.goImports(packages); err != nil {
		return err
	}
	loader.workspace.Packages = append(loader.workspace.Packages, packages...)
	return nil
}

// goImports adds the members that the Go files of a module import. In workspace
// mode Go resolves such an import although no go.mod names it.
func (loader *workspaceLoader) goImports(packages []WorkspacePackage) error {
	if len(packages) < 2 {
		return nil
	}
	var files atomic.Int64
	failures := make([]error, len(packages))
	var group sync.WaitGroup
	next := make(chan int)
	for range min(8, runtime.GOMAXPROCS(0), len(packages)) {
		group.Go(func() {
			for index := range next {
				failures[index] = loader.moduleImports(packages, index, &files)
			}
		})
	}
	for index := range packages {
		next <- index
	}
	close(next)
	group.Wait()
	return errors.Join(failures...)
}

func (loader *workspaceLoader) moduleImports(packages []WorkspacePackage, index int, files *atomic.Int64) error {
	one := &packages[index]
	directory := filepath.Join(loader.root, filepath.FromSlash(one.Root))
	known := map[string]bool{}
	return filepath.WalkDir(directory, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			base := entry.Name()
			if name != directory && (base == "vendor" || base == "testdata" || base == "node_modules" || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") ||
				regularFile(filepath.Join(name, "go.mod"))) {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, ".go") {
			return nil
		}
		if files.Add(1) > maxWorkspaceGoFiles {
			return fmt.Errorf("the Go workspace has more than %d files", maxWorkspaceGoFiles)
		}
		body, err := boundedio.ReadRegularFile(name, maxGoFileBytes)
		if err != nil {
			return fmt.Errorf("read the imports of %s: %w", name, err)
		}
		// A file that is broken further down still shows its imports.
		parsed, _ := parser.ParseFile(token.NewFileSet(), name, body, parser.ImportsOnly)
		if parsed == nil {
			return nil
		}
		for _, imported := range parsed.Imports {
			target, err := strconv.Unquote(imported.Path.Value)
			if err != nil || known[target] {
				continue
			}
			known[target] = true
			for other := range packages {
				if other != index && (target == packages[other].Name || strings.HasPrefix(target, packages[other].Name+"/")) {
					one.dependencies = append(one.dependencies, packages[other].Name)
				}
			}
		}
		return nil
	})
}

// goModule reads the module name and every required or replaced module.
func (one *WorkspacePackage) goModule(body string) error {
	block := ""
	for line := range strings.Lines(body) {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		directive := block
		switch {
		case block != "" && fields[0] == ")":
			block = ""
			continue
		case block == "" && len(fields) == 2 && fields[1] == "(":
			block = fields[0]
			continue
		case block == "":
			directive, fields = fields[0], fields[1:]
		}
		for index := range fields {
			fields[index] = strings.Trim(fields[index], "\"`")
		}
		switch {
		case len(fields) == 0:
			return fmt.Errorf("incomplete %s line", directive)
		case directive == "module":
			one.Name = fields[0]
		case directive == "require":
			one.dependencies = append(one.dependencies, fields[0])
		case directive == "replace":
			if arrow := slices.Index(fields, "=>"); arrow > 0 && arrow+1 < len(fields) && strings.HasPrefix(fields[arrow+1], ".") {
				one.dependencies = append(one.dependencies, "\x00"+path.Join(one.Root, fields[arrow+1]))
			}
		}
	}
	if one.Name == "" || block != "" {
		return errors.New("no complete module declaration")
	}
	return nil
}

// each reads the manifest of every member. Reading is the cost of the graph, so
// a few files are read at the same time.
func (loader *workspaceLoader) each(members []string, name string, parse func(int, []byte) error) error {
	failures := make([]error, len(members))
	var group sync.WaitGroup
	workers := min(8, runtime.GOMAXPROCS(0), max(1, len(members)/8))
	for worker := range workers {
		group.Go(func() {
			for index := worker; index < len(members); index += workers {
				relative := path.Join(members[index], name)
				body, err := loader.read(relative)
				if err == nil {
					if err = parse(index, body); err != nil {
						err = fmt.Errorf("%s is not readable: %w", relative, err)
					}
				}
				failures[index] = err
			}
		})
	}
	group.Wait()
	for _, err := range failures {
		if err != nil {
			return err
		}
	}
	return nil
}

// members expands workspace patterns to directories that hold the manifest.
func (loader *workspaceLoader) members(patterns, exclude []string, manifest string) ([]string, error) {
	if len(patterns)+len(exclude) > maxWorkspacePatterns {
		return nil, fmt.Errorf("the workspace has more than %d patterns", maxWorkspacePatterns)
	}
	found := map[string]bool{}
	for _, pattern := range patterns {
		if excluded, negative := strings.CutPrefix(pattern, "!"); negative {
			exclude = append(slices.Clone(exclude), excluded)
			continue
		}
		pattern = path.Clean(strings.TrimSuffix(pattern, "/"))
		if !doublestar.ValidatePattern(pattern) {
			return nil, fmt.Errorf("invalid workspace pattern %q", pattern)
		}
		if err := loader.expand(loader.workspace.Directory, strings.Split(pattern, "/"), manifest, found); err != nil {
			return nil, err
		}
	}
	members := make([]string, 0, len(found))
	for member := range found {
		if !matchesAny(loader.workspace.Directory, exclude, member) {
			members = append(members, member)
		}
	}
	slices.Sort(members)
	return members, nil
}

func (loader *workspaceLoader) expand(directory string, segments []string, manifest string, found map[string]bool) error {
	if len(segments) == 0 {
		if !regularFile(filepath.Join(loader.root, filepath.FromSlash(directory), manifest)) {
			return nil
		}
		if found[directory] = true; len(found) > maxWorkspacePackages {
			return fmt.Errorf("the workspace has more than %d packages", maxWorkspacePackages)
		}
		return nil
	}
	segment := segments[0]
	if !strings.ContainsAny(segment, `*?[{\`) {
		next := path.Join(directory, segment)
		if !filepath.IsLocal(filepath.FromSlash(next)) {
			// A member outside the repository has no changes in it.
			return nil
		}
		return loader.expand(next, segments[1:], manifest, found)
	}
	if segment == "**" {
		if err := loader.expand(directory, segments[1:], manifest, found); err != nil {
			return err
		}
	}
	if loader.visited++; loader.visited > maxWorkspaceDirectory {
		return fmt.Errorf("the workspace patterns cover more than %d directories", maxWorkspaceDirectory)
	}
	entries, err := boundedio.ReadDir(filepath.Join(loader.root, filepath.FromSlash(directory)), maxWorkspaceDirectory)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("list %s: %w", directory, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || name == "node_modules" || strings.HasPrefix(name, ".") && !strings.HasPrefix(segment, ".") {
			continue
		}
		rest := segments
		if segment != "**" {
			if matched, err := doublestar.Match(segment, name); err != nil || !matched {
				continue
			}
			rest = segments[1:]
		}
		if err := loader.expand(path.Join(directory, name), rest, manifest, found); err != nil {
			return err
		}
	}
	return nil
}

func matchesAny(directory string, patterns []string, member string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		pattern = path.Join(escapeGlob(directory), strings.TrimSuffix(pattern, "/"))
		matched, err := doublestar.Match(pattern, member)
		return err == nil && matched
	})
}

func within(directory, target string) bool {
	return directory == "." && filepath.IsLocal(filepath.FromSlash(target)) || target == directory || strings.HasPrefix(target, directory+"/")
}

// link resolves dependency names and paths to the packages that depend on
// them.
func (workspace *Workspace) link() {
	index := map[string]int{}
	for number, one := range workspace.Packages {
		index[one.Stack+"\x00"+one.Root] = number
		if one.Name != "" {
			index[one.Stack+" "+one.Name] = number
		}
	}
	for number, one := range workspace.Packages {
		for _, dependency := range one.dependencies {
			key := one.Stack + " " + dependency
			if strings.HasPrefix(dependency, "\x00") {
				key = one.Stack + dependency
			}
			if target, found := index[key]; found && target != number && !slices.Contains(workspace.Packages[target].dependents, number) {
				workspace.Packages[target].dependents = append(workspace.Packages[target].dependents, number)
			}
		}
	}
}

// PackageSet marks packages by their index.
type PackageSet map[int]bool

// Affected returns the packages whose tests a change of paths can turn: the
// changed ones and everything that depends on them. outside lists the paths no
// package owns.
func (workspace Workspace) Affected(paths []string) (affected PackageSet, outside []string) {
	affected = PackageSet{}
	var open []int
	add := func(number int) {
		if !affected[number] {
			affected[number] = true
			open = append(open, number)
		}
	}
	for _, changed := range paths {
		owned := false
		for _, stack := range []string{"javascript", "rust", "go"} {
			if workspace.shared(stack, changed, paths) {
				for number, one := range workspace.Packages {
					if one.Stack == stack {
						add(number)
						owned = true
					}
				}
				continue
			}
			if number := workspace.owner(stack, changed); number >= 0 {
				add(number)
				owned = true
			}
		}
		if !owned {
			outside = append(outside, changed)
		}
	}
	for len(open) > 0 {
		number := open[len(open)-1]
		open = open[:len(open)-1]
		for _, dependent := range workspace.Packages[number].dependents {
			add(dependent)
		}
	}
	return affected, outside
}

// owner returns the deepest package of a stack that holds the path, or -1.
func (workspace Workspace) owner(stack, changed string) int {
	best := -1
	for number, one := range workspace.Packages {
		if one.Stack == stack && within(one.Root, changed) && (best < 0 || len(one.Root) > len(workspace.Packages[best].Root) || workspace.Packages[best].Root == ".") {
			best = number
		}
	}
	return best
}

func (workspace Workspace) shared(stack, changed string, paths []string) bool {
	relative := changed
	if workspace.Directory != "." {
		inside := false
		if relative, inside = strings.CutPrefix(changed, workspace.Directory+"/"); !inside {
			return false
		}
	}
	if slices.Contains(workspaceRootFiles[stack], relative) {
		return true
	}
	return slices.Contains(workspaceLockfiles[stack], relative) && !slices.ContainsFunc(paths, func(other string) bool {
		return path.Base(other) == workspaceManifests[stack]
	})
}

// Names lists packages in a stable order, by name or else by directory.
func (workspace Workspace) Names(packages PackageSet) []string {
	var names []string
	for number, one := range workspace.Packages {
		if packages[number] {
			names = append(names, one.label())
		}
	}
	return names
}

func (one WorkspacePackage) label() string {
	if one.Name != "" {
		return one.Name
	}
	return one.Root
}
