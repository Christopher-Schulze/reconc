package bootstrap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/stackdetect"
)

// TestRuleID names the rule that requires passing tests before an agent may
// finish. Further stacks add their name to it.
const TestRuleID = "tests-before-done"

// TestRuleMessage tells the agent what the rule expects.
const TestRuleMessage = "Run the tests after your last change before finishing."

const maxInitPolicyBytes = 8 << 20

// TestRule is one installed test requirement.
type TestRule struct {
	ID        string   `json:"id"`
	WhenPaths []string `json:"when_paths"`
	Commands  []string `json:"commands"`
	Cover     string   `json:"cover,omitempty"`
}

// TestRules turns detected test commands into rules with stable names.
func TestRules(commands []stackdetect.TestCommand) []TestRule {
	rules := make([]TestRule, 0, len(commands))
	for _, command := range commands {
		id := TestRuleID
		if len(commands) > 1 {
			id += "-" + command.Stack
			if command.Root != "." {
				id += "-" + ruleSlug(command.Root)
			}
		}
		rules = append(rules, TestRule{ID: id, WhenPaths: command.WhenPaths, Commands: command.Commands, Cover: command.Cover})
	}
	return rules
}

func ruleSlug(directory string) string {
	return strings.Trim(strings.Map(func(char rune) rune {
		if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' {
			return char
		}
		return '-'
	}, strings.ToLower(directory)), "-")
}

func renderTestRules(rules []TestRule) string {
	var builder strings.Builder
	for _, rule := range rules {
		fmt.Fprintf(&builder, "  - id: %s\n    kind: require_command_success\n    mode: block\n", rule.ID)
		fmt.Fprintf(&builder, "    when_paths: [%s]\n    commands: [%s]\n    message: %s\n",
			quotedList(rule.WhenPaths), quotedList(rule.Commands), TestRuleMessage)
		if rule.Cover != "" {
			fmt.Fprintf(&builder, "    cover: %s\n", rule.Cover)
		}
	}
	return builder.String()
}

func quotedList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = strconv.Quote(value)
	}
	return strings.Join(quoted, ", ")
}

func validateTestRules(selection Selection, profile Profile) error {
	if len(selection.TestRules) > 0 && !profile.Policy {
		return fmt.Errorf("profile %q does not own policy and cannot install test rules", profile.Name)
	}
	for _, rule := range selection.TestRules {
		if rule.ID != TestRuleID && !strings.HasPrefix(rule.ID, TestRuleID+"-") ||
			len(rule.WhenPaths) == 0 || len(rule.Commands) == 0 || rule.Cover != "" && rule.Cover != "dependents" {
			return fmt.Errorf("bootstrap plan contains an invalid test rule %q", rule.ID)
		}
		for _, command := range rule.Commands {
			if strings.TrimSpace(command) == "" || strings.ContainsAny(command, "\r\n\x00") {
				return fmt.Errorf("bootstrap plan test rule %q has an invalid command", rule.ID)
			}
		}
	}
	return nil
}

// selectTestRules decides which test rules init installs and which paths stay with
// their owner. An existing policy is never changed; it
// gets one suggestion at most.
func selectTestRules(request InitRequest, profile Profile, packs []string, inspection *Inspection, recorded *Plan, receipt *RepositoryReceipt, report *InitReport) ([]TestRule, []string, error) {
	explicit := request.Tests != "" || request.NoTests
	if !profile.Policy {
		if explicit {
			return nil, nil, fmt.Errorf("profile %q does not own policy; --tests and --no-tests do not apply", profile.Name)
		}
		return nil, nil, nil
	}
	detected := stackdetect.DetectTests(inspection.RepoRoot, inspection.detection)
	wanted := TestRules(detected.Commands)
	switch {
	case request.NoTests:
		wanted = nil
	case request.Tests != "":
		wanted = TestRules([]stackdetect.TestCommand{stackdetect.ExplicitTests(request.Tests)})
	}
	policy, err := boundedio.ReadRegularFile(filepath.Join(inspection.RepoRoot, ".reconc.yml"), maxInitPolicyBytes)
	if err == nil {
		return existingTestRules(string(policy), explicit, profile, packs, wanted, len(detected.Commands) > 0, recorded, receipt, report)
	}
	if !os.IsNotExist(err) {
		return nil, nil, fmt.Errorf("inspect existing policy: %w", err)
	}
	if request.NoTests {
		report.TestNote = "not required (--no-tests)"
		return nil, nil, nil
	}
	if !explicit && recorded != nil {
		// The setup that was interrupted had chosen already.
		if len(recorded.Selection.TestRules) == 0 {
			report.TestNote = "not required, as the interrupted setup chose"
		}
		report.Tests = append(report.Tests, recorded.Selection.TestRules...)
		return recorded.Selection.TestRules, nil, nil
	}
	if !explicit && len(detected.Notes) > 0 {
		example := detected.Example
		if example == "" {
			example = "COMMAND"
		}
		report.TestNote = strings.Join(detected.Notes, "; ") + "; name one with `reconc init --tests \"" + example + "\"`"
		if len(wanted) > 0 {
			report.TestNote = "not covered: " + strings.Join(detected.Notes, "; ")
		}
	}
	if !explicit && len(wanted) > 0 && request.ConfirmTests != nil {
		accepted, err := request.ConfirmTests(wanted)
		if err != nil {
			return nil, nil, fmt.Errorf("confirm test rule: %w", err)
		}
		if !accepted {
			report.TestNote = "not required (declined)"
			return nil, nil, nil
		}
	}
	report.Tests = append(report.Tests, wanted...)
	return wanted, nil, nil
}

func existingTestRules(policy string, explicit bool, profile Profile, packs []string, wanted []TestRule, detected bool, recorded *Plan, receipt *RepositoryReceipt, report *InitReport) ([]TestRule, []string, error) {
	selected := dedupePreservingOrder(append(append([]string{}, profile.DefaultPacks...), packs...))
	generated := func(rules []TestRule) bool { return policy == renderPolicy(selected, profile.Tasks, rules) }
	var current []TestRule
	known := generated(nil)
	if !known && recorded != nil && generated(recorded.Selection.TestRules) {
		current, known = recorded.Selection.TestRules, true
	}
	if !known && generated(wanted) {
		current, known = wanted, true
	}
	if explicit && (!known || !slices.EqualFunc(current, wanted, sameTestRule)) {
		if err := requestedTestsProblem(policy, wanted); err != nil {
			return nil, nil, err
		}
	}
	report.Tests = append(report.Tests, current...)
	if !explicit && len(current) == 0 && detected && !strings.Contains(policy, "require_command_success") {
		report.TestNote = "not enforced by the existing policy; add the rule with `reconc adopt . --apply --enforce`"
	}
	// Only an earlier init proves that the file was generated and then edited.
	if !known && (recorded != nil && slices.Equal(selected, recorded.Selection.Packs) || receipt != nil) {
		return current, []string{".reconc.yml"}, nil
	}
	return current, nil, nil
}

// requestedTestsProblem says what is left to do by hand so that an existing policy asks for
// the requested tests, or for none.
func requestedTestsProblem(policy string, wanted []TestRule) error {
	document := readPolicyDocument(policy)
	existing := slices.IndexFunc(document.Rules, func(rule policyRule) bool {
		return rule.ID == TestRuleID || strings.HasPrefix(rule.ID, TestRuleID+"-")
	})
	const refresh = " in .reconc.yml, then run `reconc refresh .`"
	switch {
	case len(wanted) == 0 && existing < 0:
		return nil
	case len(wanted) == 0:
		return fmt.Errorf("this repository already has a policy; delete the rule %s%s", document.Rules[existing].ID, refresh)
	case existing >= 0 && slices.Equal(document.Rules[existing].Commands, wanted[0].Commands):
		return nil
	case existing >= 0:
		return fmt.Errorf("this repository already has a policy; edit the rule %s%s", document.Rules[existing].ID, refresh)
	case slices.ContainsFunc(document.Rules, func(rule policyRule) bool {
		return rule.Kind == "require_command_success" && slices.Contains(rule.Commands, wanted[0].Commands[0])
	}):
		return nil
	}
	return fmt.Errorf("this repository already has a policy; add this rule%s:\n%s", refresh, strings.TrimRight(renderTestRules(wanted), "\n"))
}

// policyDocument holds what a setup has to know about an existing policy. The compiler
// judges whether the file is right.
type policyDocument struct {
	Extends yaml.Node    `yaml:"extends"`
	Tasks   yaml.Node    `yaml:"task_lifecycle"`
	Rules   []policyRule `yaml:"rules"`
}

type policyRule struct {
	ID       string   `yaml:"id"`
	Kind     string   `yaml:"kind"`
	Commands []string `yaml:"commands"`
}

func readPolicyDocument(policy string) policyDocument {
	var document policyDocument
	if yaml.Unmarshal([]byte(policy), &document) != nil {
		return policyDocument{}
	}
	return document
}

func (document policyDocument) extends() []string {
	var names []string
	var name string
	if document.Extends.Decode(&names) != nil && document.Extends.Decode(&name) == nil {
		names = []string{name}
	}
	return names
}

// extendExistingPolicy names what a later choice needs in the policy, which belongs to the
// user: a pack is refused with the line to add, and a missing TASK section is a note.
func extendExistingPolicy(root string, requested []string, profile Profile, report *InitReport) error {
	policy, err := boundedio.ReadRegularFile(filepath.Join(root, ".reconc.yml"), maxInitPolicyBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect existing policy: %w", err)
	}
	document := readPolicyDocument(string(policy))
	for _, pack := range requested {
		if !slices.Contains(document.extends(), pack) {
			return fmt.Errorf("this repository already has a policy; add `- %s` below extends in .reconc.yml, then run `reconc refresh .`", pack)
		}
	}
	if profile.Tasks && document.Tasks.IsZero() {
		report.Notes = append(report.Notes, "The policy has no TASK section yet. Add this to .reconc.yml, then run `reconc refresh .`:\n"+taskSection())
	}
	return nil
}

func sameTestRule(left, right TestRule) bool {
	return left.ID == right.ID && slices.Equal(left.WhenPaths, right.WhenPaths) && slices.Equal(left.Commands, right.Commands) && left.Cover == right.Cover
}
