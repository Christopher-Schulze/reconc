package bootstrap

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/runtime"
)

func initWith(t *testing.T, request InitRequest) *InitReport {
	t.Helper()
	report, err := Initialize(request, "test-version")
	if err != nil || report.Status != InitComplete {
		t.Fatalf("init %+v: %v\n%+v", request, err, report)
	}
	verified, err := VerifyRepository(request.RepoRoot, "test-version")
	if err != nil || !verified.Valid {
		t.Fatalf("verify after %+v: %v\n%+v", request, err, verified)
	}
	return report
}

func loadReceiptOf(t *testing.T, repo string) *RepositoryReceipt {
	t.Helper()
	receipt, err := LoadRepositoryReceipt(repo)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func TestALaterInitAddsToTheSetup(t *testing.T) {
	repo := recordedRepository(t, "test-version")
	before := loadReceiptOf(t, repo)
	initWith(t, InitRequest{RepoRoot: repo, Hooks: []string{hooks.KindCodex}, HooksExplicit: true})
	after := loadReceiptOf(t, repo)
	if after.Generation != before.Generation+1 || !slices.Equal(after.Hooks, []string{hooks.KindClaudeCode, hooks.KindCodex, hooks.KindGitPreCommit}) {
		t.Fatalf("receipt: %+v", after)
	}
	owned := map[string]string{}
	for _, file := range after.ManagedFiles {
		owned[file.Path] = file.SHA256
	}
	for _, file := range before.ManagedFiles {
		if owned[file.Path] != file.SHA256 {
			t.Errorf("the later setup dropped %s", file.Path)
		}
	}
	if owned[hooks.CodexHooksPath] == "" {
		t.Errorf("the new hook has no owner: %+v", after.ManagedFiles)
	}
	tree := bootstrapTreeSnapshot(t, repo)
	for _, request := range []InitRequest{{RepoRoot: repo}, {RepoRoot: repo, NoHooks: true}, {RepoRoot: repo, Hooks: []string{hooks.KindCodex}, HooksExplicit: true}} {
		if report := initWith(t, request); report.Changed || !slices.Equal(tree, bootstrapTreeSnapshot(t, repo)) {
			t.Fatalf("%+v changed a finished setup: %+v", request, report)
		}
	}
	if report := initWith(t, InitRequest{RepoRoot: repo, Hooks: []string{"all"}, HooksExplicit: true}); len(report.Hooks) != len(hooks.BootstrapKinds()) {
		t.Fatalf("all hooks: %v", report.Hooks)
	}
}

func TestInitBringsBackWhatIsMissing(t *testing.T) {
	for _, missing := range []string{".git/hooks/pre-commit", ".reconc/policy.lock.json", hooks.WrapperPath, hooks.WrapperAttributesPath, "AGENTS.md", ".reconc.yml"} {
		t.Run(missing, func(t *testing.T) {
			repo := recordedRepository(t, "test-version")
			if err := os.Remove(filepath.Join(repo, missing)); err != nil {
				t.Fatal(err)
			}
			if report := initWith(t, InitRequest{RepoRoot: repo}); !report.Changed {
				t.Fatalf("report: %+v", report)
			}
			if _, err := os.Stat(filepath.Join(repo, missing)); err != nil {
				t.Fatal(err)
			}
			if err := runtime.ValidatePolicyLockfile(repo); err != nil {
				t.Fatalf("policy: %v", err)
			}
			if report := initWith(t, InitRequest{RepoRoot: repo}); report.Changed {
				t.Fatalf("a second init changed something: %+v", report)
			}
		})
	}
}

func TestInitKeepsAnUninstalledHookAway(t *testing.T) {
	repo := recordedRepository(t, "test-version")
	if _, err := hooks.Uninstall(hooks.KindClaudeCode, repo); err != nil {
		t.Fatal(err)
	}
	if removed, err := ReleaseUninstalledHook(repo, hooks.KindClaudeCode); err != nil || !removed {
		t.Fatalf("wrapper removed %t, %v", removed, err)
	}
	if report := initWith(t, InitRequest{RepoRoot: repo}); report.Changed || !slices.Equal(report.Hooks, []string{hooks.KindGitPreCommit}) {
		t.Fatalf("init: %+v", report)
	}
	for _, path := range []string{"tools", ".claude/settings.json"} {
		if _, err := os.Lstat(filepath.Join(repo, path)); !os.IsNotExist(err) {
			t.Errorf("%s is left behind: %v", path, err)
		}
	}
	// A hook outside of the receipt still needs the wrapper.
	other := recordedRepository(t, "test-version")
	if _, err := hooks.Install(hooks.KindCursor, other, false); err != nil {
		t.Fatal(err)
	}
	if _, err := hooks.Uninstall(hooks.KindClaudeCode, other); err != nil {
		t.Fatal(err)
	}
	if removed, err := ReleaseUninstalledHook(other, hooks.KindClaudeCode); err != nil || removed {
		t.Fatalf("wrapper of another hook removed %t, %v", removed, err)
	}
	initWith(t, InitRequest{RepoRoot: other})
}

// `git clean -fd` takes an uncommitted setup back but leaves its ignored records.
func TestInitStartsAgainAfterTheSetupWasTakenBack(t *testing.T) {
	repo := existingRepository(t, map[string]string{"go.mod": "module example.com/m\n"})
	testGit(t, repo, "add", "-A")
	testGit(t, repo, "commit", "-qm", "base")
	for round := range 3 {
		initWith(t, InitRequest{RepoRoot: repo})
		initWith(t, InitRequest{RepoRoot: repo})
		testGit(t, repo, "clean", "-fdq")
		testGit(t, repo, "checkout", "-q", "--", ".")
		if _, err := os.Stat(filepath.Join(repo, ".reconc.yml")); !os.IsNotExist(err) {
			t.Fatalf("round %d: the setup is still there: %v", round, err)
		}
	}
}

func TestInitNamesWhatAnExistingPolicyLacks(t *testing.T) {
	repo := recordedRepository(t, "test-version")
	policy := readTestFile(t, repo, ".reconc.yml")
	for _, test := range []struct {
		request InitRequest
		want    string
	}{
		{InitRequest{Packs: []string{"go-assurance"}}, "add `- go-assurance` below extends"},
		{InitRequest{Tests: "make check"}, "edit the rule tests-before-done"},
		{InitRequest{NoTests: true}, "delete the rule tests-before-done"},
	} {
		test.request.RepoRoot = repo
		tree := bootstrapTreeSnapshot(t, repo)
		if report, err := Initialize(test.request, "test-version"); err == nil || report.Status != InitRefused || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%+v: %v %+v", test.request, err, report)
		}
		if !slices.Equal(tree, bootstrapTreeSnapshot(t, repo)) {
			t.Errorf("%+v changed the repository", test.request)
		}
	}
	report := initWith(t, InitRequest{RepoRoot: repo, Profile: ProfileGoverned})
	note := strings.Join(report.Notes, "\n")
	_, section, found := strings.Cut(note, "`reconc refresh .`:\n")
	if !found || readTestFile(t, repo, ".reconc.yml") != policy {
		t.Fatalf("notes: %s", note)
	}
	writeBootstrapTestFile(t, repo, ".reconc.yml", policy+section+"\n", 0o644)
	if _, err := compiler.CompileRepoPolicy(repo, "test-version"); err != nil {
		t.Fatalf("the printed section does not compile: %v", err)
	}
	if report := initWith(t, InitRequest{RepoRoot: repo, Profile: ProfileGoverned}); strings.Contains(strings.Join(report.Notes, "\n"), "TASK section") {
		t.Fatalf("notes after the section is there: %v", report.Notes)
	}
	// The user deleted a document of the setup on purpose.
	if err := os.Remove(filepath.Join(repo, "start.md")); err != nil {
		t.Fatal(err)
	}
	initWith(t, InitRequest{RepoRoot: repo})
	if _, err := os.Lstat(filepath.Join(repo, "start.md")); !os.IsNotExist(err) {
		t.Fatalf("init brought start.md back: %v", err)
	}
}

func TestInitRefusesADamagedReceipt(t *testing.T) {
	repo := recordedRepository(t, "test-version")
	writeBootstrapTestFile(t, repo, RepositoryReceiptRelativePath, "{", 0o644)
	tree := bootstrapTreeSnapshot(t, repo)
	report, err := Initialize(InitRequest{RepoRoot: repo}, "test-version")
	if err == nil || report.Status != InitRefused || !strings.Contains(err.Error(), "git checkout -- "+RepositoryReceiptRelativePath) {
		t.Fatalf("init: %v %+v", err, report)
	}
	if !slices.Equal(tree, bootstrapTreeSnapshot(t, repo)) {
		t.Fatal("a refused init changed the repository")
	}
}

// An older setup, whose files `reconc hook install --outdated` and `reconc refresh`
// renewed already, as the upgrade steps say.
func TestUpgradeAfterTheHooksWereRenewed(t *testing.T) {
	repo := recordedRepository(t, "test-version")
	receipt := loadReceiptOf(t, repo)
	for index, file := range receipt.ManagedFiles {
		if strings.HasPrefix(file.Component, "hook") {
			receipt.ManagedFiles[index].SHA256 = bytesSHA256([]byte("an older " + file.Path))
		}
	}
	receipt.ProductVersion = "older-version"
	writeReceiptOf(t, repo, receipt)
	if _, err := compiler.CompileRepoPolicy(repo, "test-version"); err != nil {
		t.Fatal(err)
	}
	plan, err := BuildSyncPlan(repo, "test-version")
	if err != nil || len(plan.BlockingIssues) > 0 {
		t.Fatalf("plan: %v %+v", err, plan)
	}
	if _, err := ApplySyncPlan(plan, plan.PlanDigest, "test-version"); err != nil {
		t.Fatal(err)
	}
	if verified, err := VerifyRepository(repo, "test-version"); err != nil || !verified.Valid {
		t.Fatalf("verify: %v %+v", err, verified)
	}
}

func writeReceiptOf(t *testing.T, repo string, receipt *RepositoryReceipt) {
	t.Helper()
	digest, err := computeRepositoryReceiptDigest(receipt)
	if err != nil {
		t.Fatal(err)
	}
	receipt.ReceiptDigest = digest
	body, err := encodeRepositoryReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	writeBootstrapTestFile(t, repo, RepositoryReceiptRelativePath, string(body), 0o644)
}

func TestEachDriftedFileHasItsOwnResolution(t *testing.T) {
	repo := recordedRepository(t, "test-version")
	policy := readTestFile(t, repo, ".reconc.yml")
	writeBootstrapTestFile(t, repo, ".reconc.yml", policy+"# a rule of the team\n", 0o644)
	if _, err := compiler.CompileRepoPolicy(repo, "test-version"); err != nil {
		t.Fatal(err)
	}
	if verified, err := VerifyRepository(repo, "test-version"); err != nil || !verified.Valid {
		t.Fatalf("verify after a refresh: %v %+v", err, verified)
	}
	agents := strings.Replace(readTestFile(t, repo, "AGENTS.md"), "Before implementation, read", "Before implementation, please read", 1)
	writeBootstrapTestFile(t, repo, "AGENTS.md", agents, 0o644)
	writeBootstrapTestFile(t, repo, hooks.WrapperPath, readTestFile(t, repo, hooks.WrapperPath)+"# note\n", 0o755)
	for path, strategy := range map[string]SyncResolutionStrategy{"AGENTS.md": SyncKeepCurrent, hooks.WrapperPath: SyncUseTarget} {
		plan, err := BuildSyncPlan(repo, "test-version")
		if err != nil {
			t.Fatal(err)
		}
		report, err := ResolveRepositorySync(SyncResolutionRequest{Plan: plan, ExactDigest: plan.PlanDigest, Path: path, Strategy: strategy}, "test-version")
		if err != nil || report.Status != SyncComplete {
			t.Fatalf("resolve %s: %v %+v", path, err, report)
		}
	}
	initWith(t, InitRequest{RepoRoot: repo})
	if readTestFile(t, repo, "AGENTS.md") != agents {
		t.Fatal("the kept file changed")
	}
}

// Git for Windows checks out CRLF by default. sh runs no such script, and for everything
// else the line endings mean nothing.
func TestACheckoutWithCRLF(t *testing.T) {
	origin := recordedRepository(t, "test-version")
	clone := filepath.Join(t.TempDir(), "clone")
	testGit(t, origin, "clone", "-q", "-c", "core.autocrlf=true", origin, clone)
	if agents := readTestFile(t, clone, "AGENTS.md"); !strings.Contains(agents, "\r\n") {
		t.Skip("this Git does not convert line endings")
	}
	if wrapper := readTestFile(t, clone, hooks.WrapperPath); strings.Contains(wrapper, "\r") {
		t.Fatal("the wrapper has CRLF line endings")
	}
	initWith(t, InitRequest{RepoRoot: clone})
	if status := testGitOutput(t, clone, "status", "--porcelain"); status != "" {
		t.Fatalf("the clone differs from its origin:\n%s", status)
	}
	// An upgrade in either checkout records the same receipt.
	for _, repo := range []string{origin, clone} {
		if report, err := Initialize(InitRequest{RepoRoot: repo}, "next-version"); err != nil || report.Status != InitComplete {
			t.Fatalf("upgrade: %v %+v", err, report)
		}
	}
	left, right := loadReceiptOf(t, origin), loadReceiptOf(t, clone)
	left.PlanDigest, right.PlanDigest, left.ReceiptDigest, right.ReceiptDigest = "", "", "", ""
	leftDigest, _ := computeRepositoryReceiptDigest(left)
	if rightDigest, _ := computeRepositoryReceiptDigest(right); leftDigest != rightDigest {
		t.Fatalf("receipts differ:\n%+v\n%+v", left, right)
	}
	// An older setup has no attributes yet, so its wrapper can arrive with CRLF.
	writeBootstrapTestFile(t, clone, hooks.WrapperPath, strings.ReplaceAll(readTestFile(t, clone, hooks.WrapperPath), "\n", "\r\n"), 0o755)
	if report, err := Initialize(InitRequest{RepoRoot: clone}, "next-version"); err != nil || report.Status != InitComplete || strings.Contains(readTestFile(t, clone, hooks.WrapperPath), "\r") {
		t.Fatalf("init did not repair the wrapper: %v %+v", err, report)
	}
}

// Hooks without the files they call block the agent, so a failed setup leaves none.
func TestAFailedInitTakesItsHooksBack(t *testing.T) {
	if goruntime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a directory mode stops nobody here")
	}
	const own = "{\"model\":\"x\"}\n"
	repo := existingRepository(t, map[string]string{".claude/settings.json": own})
	// The wrapper has no place, which shows only after the settings were extended.
	if err := os.Mkdir(filepath.Join(repo, "tools"), 0o555); err != nil {
		t.Fatal(err)
	}
	report, err := Initialize(InitRequest{RepoRoot: repo}, "test-version")
	if err == nil || report.Changed || report.Status != InitRolledBack || strings.Contains(strings.Join(report.Notes, "\n"), "Added the Reconc entries") {
		t.Fatalf("init: %v %+v", err, report)
	}
	if settings := readTestFile(t, repo, ".claude/settings.json"); settings != own {
		t.Fatalf("settings after a failed init:\n%s", settings)
	}
	if _, err := os.Lstat(filepath.Join(repo, ".reconc.yml")); !os.IsNotExist(err) {
		t.Fatalf("policy after a failed init: %v", err)
	}
}

func TestTheHomeDirectoryIsNoRepository(t *testing.T) {
	bootstrapTestHome(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeBootstrapTestFile(t, home, ".claude/settings.json", "{}\n", 0o644)
	tree := bootstrapTreeSnapshot(t, home)
	if report, err := Initialize(InitRequest{RepoRoot: home}, "test-version"); err == nil || report.Status != InitRefused || !strings.Contains(err.Error(), "home directory") {
		t.Fatalf("init: %v %+v", err, report)
	}
	if _, err := BuildPlan(Request{RepoRoot: home, Profile: ProfileMinimal}, "test-version"); err == nil {
		t.Fatal("a plan for the home directory")
	}
	if !slices.Equal(tree, bootstrapTreeSnapshot(t, home)) {
		t.Fatal("a refused init wrote into the home directory")
	}

	// A dotfiles repository can have a setup, only not in the settings of the user.
	dotfiles := existingRepository(t, map[string]string{".claude/settings.json": "{\"model\":\"x\"}\n", ".cursor/hooks.json": "{}\n"})
	if err := os.Remove(filepath.Join(home, ".claude/settings.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dotfiles, ".claude/settings.json"), filepath.Join(home, ".claude/settings.json")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	report := initWith(t, InitRequest{RepoRoot: dotfiles})
	if slices.Contains(report.Hooks, hooks.KindClaudeCode) || !slices.Contains(report.Hooks, hooks.KindCursor) || !strings.Contains(strings.Join(report.Notes, "\n"), "Not connected: claude-code") ||
		readTestFile(t, dotfiles, ".claude/settings.json") != "{\"model\":\"x\"}\n" {
		t.Fatalf("init of the dotfiles: %+v", report)
	}
	if _, err := Initialize(InitRequest{RepoRoot: dotfiles, Hooks: []string{hooks.KindClaudeCode}, HooksExplicit: true}, "test-version"); err == nil {
		t.Fatal("an explicit hook went into the settings of the user")
	}
}

func TestInitSaysWhatIsWrongWithSettings(t *testing.T) {
	for body, want := range map[string]string{
		"{\n  // mine\n  \"model\": \"x\"\n}\n": "line 2",
		"{\"model\": \"x\",}\n":                 "line 1",
		"\xef\xbb\xbf{\"model\": \"x\"}\n":      "byte order mark",
		"{\"hooks\": []}\n":                     "hooks",
		"[]\n":                                  "no JSON object",
	} {
		repo := existingRepository(t, map[string]string{".claude/settings.json": body})
		report, err := Initialize(InitRequest{RepoRoot: repo}, "test-version")
		if err != nil || report.Status != InitDrift || !strings.Contains(report.NextAction, want) || !strings.Contains(report.NextAction, ".claude/settings.json") || strings.Contains(report.NextAction, os.TempDir()) {
			t.Errorf("%q: %v, next %q", body, err, report.NextAction)
		}
		if readTestFile(t, repo, ".claude/settings.json") != body {
			t.Errorf("%q changed", body)
		}
	}
}

func TestDetectionLeavesSharedDirectoriesAlone(t *testing.T) {
	repo := existingRepository(t, map[string]string{})
	writeBootstrapTestFile(t, repo, ".agents/skills/deploy/SKILL.md", "# Deploy\n", 0o644)
	writeBootstrapTestFile(t, repo, ".github/hooks/setup.sh", "echo\n", 0o755)
	if report := initWith(t, InitRequest{RepoRoot: repo}); !slices.Equal(report.Hooks, []string{hooks.KindClaudeCode, hooks.KindGitPreCommit}) {
		t.Fatalf("hooks: %v", report.Hooks)
	}
	other := existingRepository(t, map[string]string{})
	writeBootstrapTestFile(t, other, ".agents/hooks.json", "{}\n", 0o644)
	writeBootstrapTestFile(t, other, ".github/hooks/own.json", "{}\n", 0o644)
	if report := initWith(t, InitRequest{RepoRoot: other}); !slices.Contains(report.Hooks, hooks.KindAntigravity) || !slices.Contains(report.Hooks, hooks.KindGitHubCopilot) {
		t.Fatalf("hooks: %v", report.Hooks)
	}
}

// A clone has no plan file, and an ordinary refresh changed the lockfile since the setup.
func TestRemoveSetupNeedsOnlyTheCommittedReceipt(t *testing.T) {
	origin := recordedRepository(t, "test-version")
	clone := filepath.Join(t.TempDir(), "clone")
	testGit(t, origin, "clone", "-q", origin, clone)
	initWith(t, InitRequest{RepoRoot: clone})
	policy := readTestFile(t, clone, ".reconc.yml") + "# a rule of the team\n"
	writeBootstrapTestFile(t, clone, ".reconc.yml", policy, 0o644)
	if _, err := compiler.CompileRepoPolicy(clone, "test-version"); err != nil {
		t.Fatal(err)
	}
	removal, err := RemoveSetup(clone)
	if err != nil || removal.Status != RemovalComplete {
		t.Fatalf("remove: %v %+v", err, removal)
	}
	// The repository that ran the setup has private records as well.
	if removal, err := RemoveSetup(origin); err != nil || removal.Status != RemovalComplete {
		t.Fatalf("remove in the origin: %v %+v", err, removal)
	}
	if _, err := os.Lstat(filepath.Join(origin, ".reconc")); !os.IsNotExist(err) {
		t.Errorf("records are left behind in the origin: %v", err)
	}
	for _, path := range []string{".reconc", "tools", ".claude/settings.json", ".git/hooks/pre-commit"} {
		if _, err := os.Lstat(filepath.Join(clone, path)); !os.IsNotExist(err) {
			t.Errorf("%s is left behind: %v", path, err)
		}
	}
	if readTestFile(t, clone, ".reconc.yml") != policy || strings.Contains(readTestFile(t, clone, "AGENTS.md"), agentBlockStart) {
		t.Error("the policy changed, or the block is still there")
	}
	if _, err := RemoveSetup(clone); err == nil || !strings.Contains(err.Error(), "no setup") {
		t.Errorf("a second removal: %v", err)
	}
}

// A setup that dies while it takes over the settings leaves nothing that the next one
// does not pick up.
func TestAKilledInitLeavesNoCandidates(t *testing.T) {
	previous := beforeRemovalMutation
	t.Cleanup(func() { beforeRemovalMutation = previous })
	for _, survived := range []int{1, 3} {
		repo := existingRepository(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", "AGENTS.md": "# mine\n", ".claude/settings.json": "{\"model\": \"opus\"}\n"})
		mutations, died := 0, false
		beforeRemovalMutation = func(removalMutation) error {
			if mutations++; mutations > survived {
				panic("killed")
			}
			return nil
		}
		func() {
			defer func() { died = recover() != nil }()
			_, _ = Initialize(InitRequest{RepoRoot: repo}, "test-version")
		}()
		beforeRemovalMutation = previous
		if !died {
			t.Fatalf("the setup made only %d changes", mutations)
		}
		initWith(t, InitRequest{RepoRoot: repo})
		if left := testGitOutput(t, repo, "ls-files", "--others", "*.reconc-*"); left != "" {
			t.Errorf("left behind after %d changes:\n%s", survived, left)
		}
		if text := readTestFile(t, repo, ".claude/settings.json"); !strings.Contains(text, "\"opus\"") || !strings.Contains(text, hooks.WrapperPath) {
			t.Errorf("settings after %d changes:\n%s", survived, text)
		}
	}
}

func TestInitKeepsStagedFilesAtReservedNames(t *testing.T) {
	const stage = ".AGENTS.md.reconc-bootstrap-0123456789ab.tmp"
	root := existingRepository(t, map[string]string{stage: "user content"})
	testGit(t, root, "add", "--", stage)
	initWith(t, InitRequest{RepoRoot: root})
	if readTestFile(t, root, stage) != "user content" {
		t.Fatal("the staged file changed")
	}
}

// A setup that dies while it writes leaves files that no reader knows. The next one removes
// them, also the half of a file that it is about to write itself.
func TestInitRemovesWhatAKilledOneLeft(t *testing.T) {
	repo := existingRepository(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n"})
	// From the second time on the same start gives the same plan.
	digest := ""
	for range 2 {
		digest = (*initWith(t, InitRequest{RepoRoot: repo}).PlanDigest)[:12]
		testGit(t, repo, "clean", "-fdxq")
		if err := os.Remove(filepath.Join(repo, ".git/hooks/pre-commit")); err != nil {
			t.Fatal(err)
		}
	}
	const other, random = "0123456789ab", "0123456789abcdef0123456789abcdef"
	left := func(root string) []string {
		return []string{
			filepath.Join(root, ".AGENTS.md.reconc-bootstrap-"+digest+".tmp"),
			filepath.Join(root, "..gitignore.reconc-candidate-"+other+".reconc-bootstrap-"+other+".tmp"),
			filepath.Join(root, ".AGENTS.md."+random+".tmp"),
			filepath.Join(root, ".reconc", ".install.lock.json."+random+".tmp"),
		}
	}
	kept := func(root string) []string {
		return []string{
			filepath.Join(root, ".AGENTS.md.reconc-bootstrap-notes.tmp"),
			filepath.Join(root, ".go.mod."+random+".tmp"),
			filepath.Join(root, ".mine.reconc-bootstrap-"+other+".tmp"),
			filepath.Join(root, ".mine.reconc-candidate-"+other+".reconc-bootstrap-"+other+".tmp"),
		}
	}
	check := func(root string, unknown ...string) {
		t.Helper()
		unknown = append(unknown, left(root)...)
		for _, path := range append(slices.Clone(unknown), kept(root)...) {
			writeBootstrapTestFile(t, filepath.Dir(path), filepath.Base(path), "half a fi", 0o644)
		}
		initWith(t, InitRequest{RepoRoot: root})
		for _, path := range unknown {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Errorf("%s is left behind: %v", path, err)
			}
		}
		for _, path := range kept(root) {
			if _, err := os.Lstat(path); err != nil {
				t.Errorf("a file of somebody else is gone: %v", err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
	}
	check(repo, filepath.Join(repo, ".git/hooks/.pre-commit.reconc-bootstrap-"+other+".tmp"))
	testGit(t, repo, "add", "-A")
	testGit(t, repo, "-c", "core.hooksPath=/dev/null", "commit", "-qm", "setup")
	clone := filepath.Join(t.TempDir(), "clone")
	testGit(t, repo, "clone", "-q", repo, clone)
	check(clone)
}

// The private plan names the directory of its setup. After that one was renamed or copied it
// says nothing about the present one, and the committed receipt goes on.
func TestARenamedOrCopiedRepository(t *testing.T) {
	for _, original := range []bool{false, true} {
		repo := recordedRepository(t, "test-version")
		moved := filepath.Join(t.TempDir(), "moved")
		if original {
			if err := os.CopyFS(moved, os.DirFS(repo)); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Rename(repo, moved); err != nil {
			t.Fatal(err)
		}
		initWith(t, InitRequest{RepoRoot: moved})
		if removal, err := RemoveSetup(moved); err != nil || removal.Status != RemovalComplete || strings.Contains(removal.NextAction, "Local records stay") {
			t.Fatalf("remove with original=%t: %v %+v", original, err, removal)
		}
		if _, err := os.Lstat(filepath.Join(moved, ".reconc")); !os.IsNotExist(err) {
			t.Errorf("records are left behind with original=%t: %v", original, err)
		}
		if _, err := RemoveSetup(moved); err == nil || !strings.Contains(err.Error(), "no setup") {
			t.Errorf("a second removal with original=%t: %v", original, err)
		}
		initWith(t, InitRequest{RepoRoot: moved, Profile: ProfileMinimal})
	}
}

// An agent blocks while its hook calls a wrapper that is not there. A setup or a removal
// that dies halfway must not leave that behind.
func TestTheWrapperComesFirstAndGoesLast(t *testing.T) {
	bootstrapTestHome(t)
	repo := t.TempDir()
	testGit(t, repo, "init", "-q")
	plan, err := BuildPlan(Request{RepoRoot: repo, Profile: ProfileMinimal, Hooks: []string{hooks.KindClaudeCode, hooks.KindCodex}}, "test-version")
	if err != nil {
		t.Fatal(err)
	}
	report, err := apply(plan, "test-version", applyOptions{failAfter: 2})
	if err == nil || !slices.Equal(slices.Sorted(slices.Values(report.RolledBack)), []string{hooks.WrapperAttributesPath, hooks.WrapperPath}) {
		t.Fatalf("the first two files: %v %+v", err, report)
	}

	initWith(t, InitRequest{RepoRoot: repo, Hooks: []string{hooks.KindClaudeCode, hooks.KindCodex}, HooksExplicit: true})
	previous := beforeRemovalMutation
	t.Cleanup(func() { beforeRemovalMutation = previous })
	died := false
	beforeRemovalMutation = func(mutation removalMutation) error {
		if mutation.relative == hooks.WrapperPath {
			for _, platform := range hooks.RepositoryAgentPlatforms() {
				if callsWrapper(repo, platform.TargetPath) {
					t.Errorf("%s still calls the wrapper that goes now", platform.TargetPath)
				}
			}
		}
		if mutation.relative == RepositoryReceiptRelativePath {
			panic("killed")
		}
		return nil
	}
	func() {
		defer func() { died = recover() != nil }()
		_, _ = RemoveSetup(repo)
	}()
	beforeRemovalMutation = previous
	if !died {
		t.Fatal("the removal never came to the receipt")
	}
	left := filepath.Join(repo, ".AGENTS.md.0123456789abcdef0123456789abcdef.tmp")
	writeBootstrapTestFile(t, repo, filepath.Base(left), "half a fi", 0o644)
	if removal, err := RemoveSetup(repo); err != nil || removal.Status != RemovalComplete {
		t.Fatalf("the second removal: %v %+v", err, removal)
	}
	for _, path := range []string{left, filepath.Join(repo, "tools"), filepath.Join(repo, ".reconc")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s is left behind: %v", path, err)
		}
	}
}
