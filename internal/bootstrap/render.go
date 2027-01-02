package bootstrap

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/execfile"
	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/repositoryignore"
)

const (
	agentBlockStart                    = "<!-- reconc-bootstrap:agent:start -->"
	agentBlockEnd                      = "<!-- reconc-bootstrap:agent:end -->"
	docsBlockStart                     = "<!-- reconc-bootstrap:docs:start -->"
	docsBlockEnd                       = "<!-- reconc-bootstrap:docs:end -->"
	maxManagedBootstrapTextBytes int64 = 16 << 20
)

func buildDesiredArtifacts(root string, selection Selection, productVersion string) ([]desiredArtifact, error) {
	profile, err := profileByName(selection.Profile)
	if err != nil {
		return nil, err
	}
	artifacts := []desiredArtifact{}
	if profile.Policy {
		artifacts = append(artifacts, textArtifact("policy", ".reconc.yml", 0o644, renderPolicy(selection.Packs, profile.Tasks, selection.TestRules)))
	}
	if profile.AgentDoc {
		content, err := renderManagedDocument(root, "AGENTS.md", agentDocumentTitle, agentBlockStart, agentBlockEnd, renderAgentBlock())
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, textArtifact("agent-doc", "AGENTS.md", 0o644, content))
	}
	if profile.Tasks {
		artifacts = append(artifacts,
			textArtifact("task-workflow", "docs/tasks.md", 0o644, renderTasksOverview()),
			textArtifact("task-workflow", "docs/tasks/001-bootstrap-reconc.md", 0o644, renderBootstrapTask()),
		)
	}
	if profile.Docs {
		content, err := renderManagedDocument(root, "docs/documentation.md", documentationTitle, docsBlockStart, docsBlockEnd, renderDocumentationBlock())
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts,
			textArtifact("documentation", "docs/documentation.md", 0o644, content),
			textArtifact("documentation", "start.md", 0o644, renderStart()),
		)
	}
	if profile.Ignores {
		content, err := renderManagedFile(root, repositoryignore.RelativePath, repositoryignore.BlockStart, repositoryignore.BlockEnd, repositoryignore.Body())
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, textArtifact("ignore-policy", ".gitignore", 0o644, content))
	}
	requiresWrapper := profile.Wrapper || selection.ownsWrapper
	for _, kind := range selection.Hooks {
		platform, ok := hooks.PlatformForKind(kind)
		if !ok {
			return nil, fmt.Errorf("unsupported hook kind %q", kind)
		}
		if platform.Activation.RequiresWrapper {
			requiresWrapper = true
		}
		artifact, err := hooks.Generate(kind)
		if err != nil {
			return nil, err
		}
		if containsString(selection.MergeHooks, kind) {
			_, content, merged, err := mergedHookSettings(root, kind, artifact.TargetPath)
			if err != nil {
				return nil, err
			}
			if merged {
				artifact.Content = content
			}
		}
		artifacts = append(artifacts, textArtifact("hook:"+kind, artifact.TargetPath, modeFor(artifact.Executable), artifact.Content))
		if kind == hooks.KindDSH {
			patch := hooks.GenerateDSHPatch()
			artifacts = append(artifacts, textArtifact("hook-activation:dsh", patch.TargetPath, modeFor(patch.Executable), patch.Content))
		}
		if kind == hooks.KindCodex {
			content, err := renderCodexActivation(root)
			if err != nil {
				return nil, err
			}
			managed, err := hooks.CodexActivationManaged(content)
			if err != nil {
				return nil, err
			}
			if managed {
				artifacts = append(artifacts, textArtifact("hook-activation:codex", ".codex/config.toml", 0o644, content))
			}
		}
	}
	ownsWrapper := requiresWrapper && !trustedExistingWrapper(root, selection.TrustExistingWrapper)
	if ownsWrapper {
		wrapper := hooks.GenerateWrapper()
		attributes := hooks.GenerateWrapperAttributes()
		artifacts = append(artifacts, textArtifact("hook-wrapper", wrapper.TargetPath, 0o755, wrapper.Content),
			textArtifact(attributes.Kind, attributes.TargetPath, 0o644, attributes.Content))
	}
	if selection.Binary != nil {
		name, err := StableBinaryName(selection.Binary.OS, selection.Binary.Arch)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, desiredArtifact{
			component: "binary", path: filepath.ToSlash(filepath.Join("tools", "reconc", "dist", name)),
			mode: 0o755, sourcePath: selection.Binary.SourcePath,
		})
		if ownsWrapper && selection.Binary.OS == runtime.GOOS && selection.Binary.Arch == runtime.GOARCH && !hooks.OtherPlatformBinaryPresent(root) {
			target, err := hooks.GenerateWrapperTarget(selection.Binary.OS, selection.Binary.Arch)
			if err != nil {
				return nil, err
			}
			artifacts = append(artifacts, textArtifact("hook-wrapper-target", target.TargetPath, 0o644, target.Content))
		}
	}
	packArtifacts, err := harnessArtifacts(selection, productVersion)
	if err != nil {
		return nil, err
	}
	artifacts = append(artifacts, packArtifacts...)
	artifacts = slices.DeleteFunc(artifacts, func(artifact desiredArtifact) bool {
		return containsString(selection.KeepPaths, artifact.path)
	})
	sort.Slice(artifacts, func(i, j int) bool { return artifacts[i].path < artifacts[j].path })
	for index := 1; index < len(artifacts); index++ {
		if artifacts[index-1].path == artifacts[index].path {
			return nil, fmt.Errorf("bootstrap components collide at %s", artifacts[index].path)
		}
	}
	return artifacts, nil
}

func renderCodexActivation(root string) (string, error) {
	const relative = ".codex/config.toml"
	path := filepath.Join(root, filepath.FromSlash(relative))
	existing := ""
	info, err := os.Lstat(path)
	if err == nil && info.Mode().IsRegular() {
		data, readErr := boundedio.ReadRegularFile(path, maxManagedBootstrapTextBytes)
		if readErr != nil {
			return "", fmt.Errorf("read %s for Codex hook activation: %w", relative, readErr)
		}
		existing = string(data)
	} else if os.IsNotExist(err) {
		return hooks.NewCodexActivation(), nil
	} else if err != nil {
		return "", fmt.Errorf("inspect %s for Codex hook activation: %w", relative, err)
	}

	content, err := hooks.RenderCodexActivation(existing, true)
	if err != nil {
		return "", fmt.Errorf("%s: %w", relative, err)
	}
	return content, nil
}

// Git applies the last matching ignore rule. The block must follow user
// rules even if their last line has no newline. Bind that separator to
// the original bytes so removal never trims a later edit.
const ignoreSeparator = "# Reconc added the preceding line ending after SHA256 "

func renderManagedFile(root, relative, start, end, block string) (string, error) {
	path := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return managedBlock(start, end, block), nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect %s for managed bootstrap block: %w", relative, err)
	}
	if !info.Mode().IsRegular() {
		return managedBlock(start, end, block), nil
	}
	data, err := boundedio.ReadRegularFile(path, maxManagedBootstrapTextBytes)
	if err != nil {
		return "", fmt.Errorf("read %s for managed bootstrap block: %w", relative, err)
	}
	existing := string(data)
	if strings.Count(existing, start) > 1 || strings.Count(existing, end) > 1 {
		return "", fmt.Errorf("%s has duplicate reconc bootstrap managed block markers", relative)
	}
	// The block takes the line endings of its file.
	newline := "\n"
	if strings.Contains(existing, "\r\n") {
		newline = "\r\n"
	}
	body := strings.ReplaceAll(managedBlock(start, end, block), "\n", newline)
	startIndex := strings.Index(existing, start)
	endIndex := strings.Index(existing, end)
	if relative == repositoryignore.RelativePath {
		before := existing
		if startIndex >= 0 {
			before = strings.TrimSuffix(existing[:startIndex], newline)
		}
		marker := ignoreSeparator + bytesSHA256([]byte(before))
		if startIndex == -1 && existing != "" && !strings.HasSuffix(existing, "\n") ||
			startIndex >= 0 && strings.HasPrefix(existing[startIndex:], start+newline+marker+newline) {
			body = strings.Replace(body, start+newline, start+newline+marker+newline, 1)
			if startIndex == -1 && endIndex == -1 {
				return existing + newline + body, nil
			}
		}
	}
	if startIndex == -1 && endIndex == -1 {
		if existing != "" && !strings.HasSuffix(existing, "\n") {
			// Keep the unterminated line intact, including on removal.
			return body + existing, nil
		}
		return existing + body, nil
	}
	if startIndex == -1 || endIndex == -1 || endIndex < startIndex {
		return "", fmt.Errorf("%s has an incomplete reconc bootstrap managed block", relative)
	}
	return existing[:startIndex] + body + existing[afterLineEnd(existing, endIndex+len(end)):], nil
}

const (
	agentDocumentTitle = "Repository instructions"
	documentationTitle = "Repository documentation"
)

func documentHead(title string) string { return "# " + title + "\n\n" }

func renderManagedDocument(root, relative, title, start, end, block string) (string, error) {
	path := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return documentHead(title) + managedBlock(start, end, block), nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect %s for managed bootstrap document: %w", relative, err)
	}
	if !info.Mode().IsRegular() {
		return documentHead(title) + managedBlock(start, end, block), nil
	}
	return renderManagedFile(root, relative, start, end, block)
}

func managedBlock(start, end, block string) string {
	return start + "\n" + strings.TrimSpace(block) + "\n" + end + "\n"
}

func renderPolicy(packs []string, tasks bool, tests []TestRule) string {
	var builder strings.Builder
	builder.WriteString("# Generated by `reconc bootstrap plan`.\n")
	builder.WriteString("# Review pack manifests with `reconc preset show NAME`.\n")
	builder.WriteString("extends:\n")
	for _, pack := range packs {
		builder.WriteString("  - ")
		builder.WriteString(pack)
		builder.WriteByte('\n')
	}
	if tasks {
		builder.WriteString(taskSection())
		builder.WriteByte('\n')
	}
	if len(tests) == 0 {
		builder.WriteString("rules: []\n")
		return builder.String()
	}
	builder.WriteString("rules:\n")
	builder.WriteString(renderTestRules(tests))
	return builder.String()
}

func taskSection() string {
	return strings.Join([]string{
		"task_lifecycle:",
		"  profile: sections-v1",
		"  overview_path: docs/tasks.md",
		"  detail_dir: docs/tasks",
		"  done_dir: docs/tasks/done",
		"  done_visible: 10",
		"  completion:",
		"    require_committed: true",
	}, "\n")
}

func renderAgentBlock() string {
	return strings.Join([]string{
		"## Reconc repository control",
		"",
		"This repository compiles policy from `.reconc.yml` and agent instructions into",
		"`" + policyLockfilePath + "`. Inspection commands are read-only and never refresh",
		"policy implicitly. After policy edits, run `reconc refresh .` explicitly.",
		"Use `reconc session-briefing . --json` for one versioned, machine-readable TASK,",
		"policy, and repository-run delta. Fetch only needed reference sections with",
		"`reconc agent-intro --section <section-id>` instead of loading the full guide.",
		"",
		"Before implementation, read `docs/tasks.md` and its active detail when those",
		"files exist. Before claiming completion, run the repository's real tests and",
		"`reconc done .`. Existing files remain user-owned: never overwrite them during",
		"bootstrap; resolve `.reconc-candidate-*` files explicitly.",
	}, "\n")
}

func renderTasksOverview() string {
	return `# TASK Control Plane

## Active

- [~] 001 Bootstrap Reconc -> tasks/001-bootstrap-reconc.md

## Queue

## Blocked

## Done
`
}

func renderBootstrapTask() string {
	return strings.Join([]string{
		"# TASK 001: Bootstrap Reconc", "", "## Why", "",
		"The repository needs a verified, project-specific Reconc rollout before normal",
		"implementation begins.", "", "## Acceptance", "",
		"- Selected policy packs and hook platforms match real repository intent.",
		"- Bare `reconc` resolves to the exact bootstrap build and `reconc bootstrap verify` passes against the reviewed plan.",
		"- Repository build and test commands pass with truthful evidence.",
		"- Bootstrap candidates are integrated or explicitly rejected without overwriting user files.",
		"", "## Sub-Tasks", "",
		"- [~] Review the bootstrap plan, selected packs, hooks, and detected stack evidence.",
		"- [ ] Resolve any non-destructive candidate files.",
		"- [ ] Run bootstrap verification and repository-native tests.",
		"- [ ] Record the resulting workflow in docs and finish the TASK lifecycle.",
		"", "## Notes", "", "## Deviations", "", "None.", "",
	}, "\n")
}

func renderDocumentationBlock() string {
	return strings.Join([]string{
		"## Reconc workflow", "",
		"Reconc policy lives in `.reconc.yml`; the deterministic compiled contract lives",
		"in `" + policyLockfilePath + "`. `reconc init` is the canonical non-interactive",
		"onboarding command. It uses the transactional create-only bootstrap engine,",
		"records its exact plan and receipt, and verifies the result. Existing drift",
		"produces hash-addressed candidates for review. Lower-level `reconc bootstrap`",
		"inspect, plan, apply, verify, and remove commands expose the same engine.", "",
		"The advanced profile installs the detailed AI-operated rollout and recovery",
		"checklist at `tools/reconc/harness/template/BOOTSTRAP.md`.",
	}, "\n")
}

func renderStart() string {
	return strings.Join([]string{
		"# START", "",
		"Read `AGENTS.md`, then `docs/tasks.md` and its active TASK detail. After those",
		"reads, run `reconc session-briefing . --json` once for the versioned TASK,",
		"policy, and repository-run delta. Onboarding is read-only: do not bootstrap,",
		"refresh, install hooks, or",
		"transition TASK state until the user authorizes implementation.", "",
	}, "\n")
}

func textArtifact(component, path string, mode uint32, content string) desiredArtifact {
	return desiredArtifact{component: component, path: path, mode: mode, content: []byte(content)}
}

func modeFor(executable bool) uint32 {
	if executable {
		return 0o755
	}
	return 0o644
}

func trustedExistingWrapper(root string, trust bool) bool {
	if !trust {
		return false
	}
	return execfile.Is(filepath.Join(root, filepath.FromSlash(hooks.WrapperPath)))
}
