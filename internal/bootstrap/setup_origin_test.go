package bootstrap

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/hooks"
)

const earlierActivation = "[features]\n" + hooks.CodexActivationBlockStart + "\nhooks = true\n" + hooks.CodexActivationBlockEnd + "\n"

// asEarlierRelease gives a generated Codex configuration the bytes and the receipt entry
// that a setup of the earlier release leaves.
func asEarlierRelease(t *testing.T, root string) {
	t.Helper()
	receipt := loadReceiptOf(t, root)
	for index, block := range receipt.ManagedBlocks {
		if block.Path != ".codex/config.toml" {
			continue
		}
		if err := os.WriteFile(filepath.Join(root, block.Path), []byte(earlierActivation), 0o644); err != nil {
			t.Fatal(err)
		}
		managed, err := extractManagedBlock([]byte(earlierActivation), block.BlockStart, block.BlockEnd)
		if err != nil {
			t.Fatal(err)
		}
		receipt.ManagedBlocks[index].ManagedSHA256 = contentIdentity(block.Component, managed)
		receipt.ManagedBlocks[index].WholeFileSHA256 = contentIdentity(block.Component, []byte(earlierActivation))
	}
	digest, err := computeRepositoryReceiptDigest(receipt)
	if err != nil {
		t.Fatal(err)
	}
	receipt.ReceiptDigest = digest
	body, err := encodeRepositoryReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(RepositoryReceiptRelativePath)), body, 0o644); err != nil {
		t.Fatal(err)
	}
}

func setUpAs(t *testing.T, version, root string, kinds ...string) {
	t.Helper()
	request := InitRequest{RepoRoot: root, Profile: ProfileMinimal, Hooks: kinds, HooksExplicit: len(kinds) > 0, NoHooks: len(kinds) == 0}
	if result, err := Initialize(request, version); err != nil || result.Status != InitComplete {
		t.Fatalf("setup by %s: %v %+v", version, err, result)
	}
}

func removedSetup(t *testing.T, root string) {
	t.Helper()
	if result, err := RemoveSetup(root); err != nil || result.Status != RemovalComplete {
		t.Fatalf("remove: %v %+v", err, result)
	}
}

// An empty want says that the file must be gone.
func wantFiles(t *testing.T, root string, want map[string]string) {
	t.Helper()
	for path, body := range want {
		got, err := os.ReadFile(filepath.Join(root, path))
		if body == "" && os.IsNotExist(err) {
			continue
		}
		if body == "" || err != nil || string(got) != body {
			t.Errorf("%s: got %q, want %q (%v)", path, got, body, err)
		}
	}
}

func TestRemoveTakesBackTheSetupOfAnEarlierRelease(t *testing.T) {
	bootstrapTestHome(t)
	for _, later := range []string{"", "99.0.0"} {
		root := t.TempDir()
		setUpAs(t, lastSeparatedSetup, root, "codex")
		asEarlierRelease(t, root)
		if later != "" {
			if result, err := Initialize(InitRequest{RepoRoot: root}, later); err != nil || result.Status != InitComplete {
				t.Fatalf("upgrade: %v %+v", err, result)
			}
		}
		removedSetup(t, root)
		wantFiles(t, root, map[string]string{"AGENTS.md": "", ".gitignore": "", ".codex/config.toml": ""})
	}
}

func TestRemoveTakesOnlyTheSeparatorOfAnEarlierRelease(t *testing.T) {
	bootstrapTestHome(t)
	agentBlock := managedBlock(agentBlockStart, agentBlockEnd, renderAgentBlock())
	for _, tc := range []struct {
		name, version, agents, wantAgents, config, wantConfig string
	}{
		{"own text", lastSeparatedSetup, "# Mine\n\n" + agentBlock, "# Mine\n", "model = \"x\"\n\n" + earlierActivation, "model = \"x\"\n"},
		{"own blank line", lastSeparatedSetup, "# Mine\n\n\n" + agentBlock, "# Mine\n\n", "model = \"x\"\n\n\n" + earlierActivation, "model = \"x\"\n\n"},
		{"windows lines", lastSeparatedSetup, "# Mine\r\n\n" + strings.ReplaceAll(agentBlock, "\n", "\r\n"), "# Mine\r\n", earlierActivation + "other = 1\n", "[features]\nother = 1\n"},
		{"no blank line left", lastSeparatedSetup, "# Mine\n" + agentBlock, "# Mine\n", "[features]\nold = 1\n" + earlierActivation[len("[features]\n"):], "[features]\nold = 1\n"},
		{"text below", lastSeparatedSetup, "# Mine\n\n" + agentBlock + "More\n", "# Mine\nMore\n", "a = 1\n\n" + earlierActivation + "\n[other]\nb = 1\n", "a = 1\n\n[other]\nb = 1\n"},
		{"the title of the setup", lastSeparatedSetup, "# Repository instructions\n\n" + agentBlock + "More\n", "# Repository instructions\n\nMore\n", "# note\n\n" + earlierActivation + "# mine\n", "# note\n\n[features]\n# mine\n"},
		{"a release without separator", "99.0.0", "# Mine\n\n" + agentBlock, "# Mine\n\n", "a = 1\n\n" + earlierActivation, "a = 1\n\n[features]\n"},
		{"a development build", "test-version", "# Mine\n\n" + agentBlock, "# Mine\n\n", "a = 1\n\n" + earlierActivation, "a = 1\n\n[features]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeBootstrapTestFile(t, root, "AGENTS.md", tc.agents, 0o644)
			writeBootstrapTestFile(t, root, ".codex/config.toml", tc.config, 0o644)
			setUpAs(t, tc.version, root, "codex")
			removedSetup(t, root)
			wantFiles(t, root, map[string]string{"AGENTS.md": tc.wantAgents, ".codex/config.toml": tc.wantConfig})
		})
	}
}

// A later choice writes a second plan. The first one still proves what the setup created.
func TestRemoveKnowsTheFirstOfSeveralPlans(t *testing.T) {
	bootstrapTestHome(t)
	root := t.TempDir()
	setUpAs(t, "test-version", root)
	setUpAs(t, "test-version", root, "codex")
	removedSetup(t, root)
	wantFiles(t, root, map[string]string{"AGENTS.md": "", ".gitignore": "", ".codex/config.toml": ""})
}

func TestRemoveKeepsFilesWithoutProofOfCreation(t *testing.T) {
	bootstrapTestHome(t)
	root := t.TempDir()
	setUpAs(t, lastSeparatedSetup, root)
	plans, err := filepath.Glob(filepath.Join(root, ".reconc", "bootstrap-*.json"))
	if err != nil || len(plans) == 0 {
		t.Fatalf("local records: %v %v", plans, err)
	}
	for _, path := range plans {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	removedSetup(t, root)
	if body, err := os.ReadFile(filepath.Join(root, ".gitignore")); err != nil || len(body) != 0 {
		t.Errorf(".gitignore: %q %v", body, err)
	}
	wantFiles(t, root, map[string]string{"AGENTS.md": documentHead(agentDocumentTitle)})
}

func TestRemoveKeepsWhatAUserAddedToACreatedFile(t *testing.T) {
	bootstrapTestHome(t)
	root := t.TempDir()
	setUpAs(t, lastSeparatedSetup, root)
	for _, path := range []string{"AGENTS.md", ".gitignore"} {
		file := filepath.Join(root, path)
		body, err := os.ReadFile(file)
		if err != nil || os.WriteFile(file, bytes.Join([][]byte{body, []byte("mine\n")}, nil), 0o644) != nil {
			t.Fatal(err)
		}
	}
	removedSetup(t, root)
	wantFiles(t, root, map[string]string{"AGENTS.md": documentHead(agentDocumentTitle) + "mine\n", ".gitignore": "mine\n"})
	if strings.Contains(readTestFile(t, root, "AGENTS.md"), agentBlockStart) {
		t.Error("the block stayed")
	}
}

func remainingFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(root, path)
		files = append(files, filepath.ToSlash(relative))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A setup without hooks, and the hooks later through `reconc hook install`.
func TestRemoveLeavesNothingOfHooksInstalledLater(t *testing.T) {
	bootstrapTestHome(t)
	for _, platform := range hooks.RepositoryAgentPlatforms() {
		t.Run(platform.Kind, func(t *testing.T) {
			root := t.TempDir()
			setUpAs(t, "test-version", root)
			if _, err := hooks.Install(platform.Kind, root, false); err != nil {
				t.Fatal(err)
			}
			removedSetup(t, root)
			if files := remainingFiles(t, root); len(files) != 1 || files[0] != ".reconc.yml" {
				t.Errorf("left behind: %v", files)
			}
		})
	}
}

func TestRemoveKeepsTheUserPartOfHooksInstalledLater(t *testing.T) {
	bootstrapTestHome(t)
	root := t.TempDir()
	const mine = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}` + "\n"
	writeBootstrapTestFile(t, root, ".codex/config.toml", "model = \"x\"\n", 0o644)
	writeBootstrapTestFile(t, root, ".codex/hooks.json", mine, 0o644)
	writeBootstrapTestFile(t, root, ".claude/settings.json", "{}\n", 0o644)
	setUpAs(t, "test-version", root, "claude-code")
	if _, err := hooks.Install(hooks.KindCodex, root, false); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, filepath.FromSlash(hooks.WrapperPath))
	if _, err := os.Stat(wrapper); err != nil {
		t.Fatal(err)
	}
	removedSetup(t, root)
	wantFiles(t, root, map[string]string{".codex/config.toml": "model = \"x\"\n"})
	if body := readTestFile(t, root, ".codex/hooks.json"); !strings.Contains(body, "say done") || strings.Contains(body, "reconc") {
		t.Errorf("hooks of the user: %s", body)
	}
	if body := readTestFile(t, root, ".claude/settings.json"); !hooks.SaysNothing([]byte(body)) {
		t.Errorf("settings of the user: %s", body)
	}
}

func TestRemoveKeepsAWrapperThatSomebodyChanged(t *testing.T) {
	bootstrapTestHome(t)
	root := t.TempDir()
	setUpAs(t, "test-version", root)
	if _, err := hooks.Install(hooks.KindCodex, root, false); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, filepath.FromSlash(hooks.WrapperPath))
	body, err := os.ReadFile(wrapper)
	if err != nil || os.WriteFile(wrapper, append(body, "# mine\n"...), 0o755) != nil {
		t.Fatal(err)
	}
	removedSetup(t, root)
	if got := readTestFile(t, root, hooks.WrapperPath); !strings.HasSuffix(got, "# mine\n") {
		t.Errorf("wrapper: %q", got)
	}
}

func TestRemoveTellsAnEmptyCodexConfigFromAnInstalledOne(t *testing.T) {
	bootstrapTestHome(t)
	for _, tc := range []struct {
		name, version, config string
		kept                  bool
	}{
		{"installed by an earlier release", lastSeparatedSetup, earlierActivation, false},
		{"installed by another build", "test-version", earlierActivation, true},
		{"empty before this build", lastSeparatedSetup, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			setUpAs(t, tc.version, root)
			writeBootstrapTestFile(t, root, ".codex/config.toml", tc.config, 0o644)
			if _, err := hooks.Install(hooks.KindCodex, root, false); err != nil {
				t.Fatal(err)
			}
			removedSetup(t, root)
			if _, err := os.Stat(filepath.Join(root, ".codex/config.toml")); (err == nil) != tc.kept {
				t.Errorf("kept = %t (%v)", err == nil, err)
			}
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(hooks.WrapperPath))); !os.IsNotExist(err) {
				t.Errorf("wrapper: %v", err)
			}
		})
	}
}
