package usercli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	skillbundle "reconc.dev/reconc/skills/reconc"
)

// ClaudeSkillLinkState describes the entry through which Claude Code finds the
// portable skill. Claude Code reads only its own skill directory.
type ClaudeSkillLinkState string

const (
	ClaudeSkillLinkCreated   ClaudeSkillLinkState = "created"
	ClaudeSkillLinkCurrent   ClaudeSkillLinkState = "current"
	ClaudeSkillLinkPreserved ClaudeSkillLinkState = "preserved"
	ClaudeSkillLinkFailed    ClaudeSkillLinkState = "failed"
)

type ClaudeSkillLink struct {
	Path   string               `json:"path"`
	State  ClaudeSkillLinkState `json:"state"`
	Detail string               `json:"detail"`
}

// claudeDirectory returns the Claude Code configuration directory, or an empty
// path when this user has none.
func claudeDirectory() string {
	directory := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if directory == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		directory = filepath.Join(home, ".claude")
	}
	if info, err := os.Stat(directory); !filepath.IsAbs(directory) || err != nil || !info.IsDir() {
		return ""
	}
	return directory
}

// linkClaudeSkill links the installed skill into the Claude Code skill
// directory. It returns nil without Claude Code or with a custom skill
// destination. An existing entry always stays, and a failure never affects the
// installation: the skill itself is complete.
func linkClaudeSkill(skill string) *ClaudeSkillLink {
	directory := claudeDirectory()
	if defaultPath, err := resolveSkillDirectory(""); directory == "" || err != nil || !samePath(skill, defaultPath) {
		return nil
	}
	link := &ClaudeSkillLink{Path: filepath.Join(directory, "skills", skillbundle.Name)}
	existing := func() bool {
		if _, err := os.Lstat(link.Path); err != nil {
			return false
		}
		link.State, link.Detail = ClaudeSkillLinkPreserved, "another entry has this name and stays unchanged"
		if sameDirectory(link.Path, skill) {
			link.State, link.Detail = ClaudeSkillLinkCurrent, "leads to "+skill
		}
		return true
	}
	if existing() {
		return link
	}
	err := os.MkdirAll(filepath.Dir(link.Path), 0o755)
	if err == nil {
		err = os.Symlink(skill, link.Path)
	}
	switch {
	case err == nil:
		link.State, link.Detail = ClaudeSkillLinkCreated, "leads to "+skill
	case errors.Is(err, os.ErrExist) && existing():
	default:
		link.State, link.Detail = ClaudeSkillLinkFailed, err.Error()
	}
	return link
}

// removeClaudeSkillLink removes the link that linkClaudeSkill made to a removed
// skill and reports it, or returns nil. Every other entry stays: it is absent,
// not a link, or a link that somebody else made.
func removeClaudeSkillLink(skill string) *DiagnosticCheck {
	directory := claudeDirectory()
	if directory == "" || skill == "" {
		return nil
	}
	path := filepath.Join(directory, "skills", skillbundle.Name)
	if target, err := os.Readlink(path); err != nil || target != skill {
		return nil
	}
	if err := os.Remove(path); err != nil {
		return &DiagnosticCheck{Name: ClaudeSkillLinkCheck, Status: "warn", Detail: "the Claude Code skill link leads nowhere now and could not be removed: " + err.Error()}
	}
	return &DiagnosticCheck{Name: ClaudeSkillLinkCheck, Status: "pass", Detail: "removed " + path}
}

func sameDirectory(first, second string) bool {
	one, oneErr := os.Stat(first)
	other, otherErr := os.Stat(second)
	return oneErr == nil && otherErr == nil && os.SameFile(one, other)
}

// linkClaudeSkillAfterUpdate adds the link to an installation whose owned skill
// is current, also when the update itself had nothing to change.
func linkClaudeSkillAfterUpdate(report *LifecycleReport) {
	if report == nil || report.Skill == nil || report.Skill.State != SkillCurrent ||
		report.Status != LifecycleCurrent && report.Status != LifecycleUpdated {
		return
	}
	link := linkClaudeSkill(report.Skill.Path)
	if link == nil || link.State == ClaudeSkillLinkCurrent {
		return
	}
	check := DiagnosticCheck{Name: ClaudeSkillLinkCheck, Status: "warn", Detail: link.Path + ": " + link.Detail}
	if link.State == ClaudeSkillLinkCreated {
		check.Status = "pass"
		report.Changed = true
	}
	report.Checks = append(report.Checks, check)
}

// ClaudeSkillLinkCheck names the lifecycle check about the Claude Code link.
const ClaudeSkillLinkCheck = "claude-skill-link"
