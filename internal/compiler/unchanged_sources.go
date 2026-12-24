package compiler

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/presets"
	"reconc.dev/reconc/internal/templates"
)

// policyInput is the part of one source record that decides which rules
// compile from it.
type policyInput struct {
	kind, path, block, digest string
}

// ValidateUnchangedSources reports a policy text that is not the one the
// lockfile payload was compiled from. Only texts that the repository or the user
// owns count. The prose around the policy blocks of an entry document, their
// position in it, and the text of bundled presets and templates may differ:
// they decide nothing beyond the rules, which ValidateEmbeddedRules compares.
func ValidateUnchangedSources(payload map[string]interface{}, bundle *ingest.SourceBundle, current []templates.Dependency) error {
	storedSources, ok := payload["sources"].([]interface{})
	if !ok {
		return errors.New("lockfile sources must contain a list")
	}
	before, err := policyInputs(storedSources)
	if err != nil {
		return err
	}
	currentSources := make([]interface{}, len(bundle.Sources))
	for index, source := range bundle.Sources {
		currentSources[index] = sourceToMap(source)
	}
	now, err := policyInputs(currentSources)
	if err != nil {
		return err
	}
	if !slices.Equal(before, now) {
		return errors.New("policy sources changed since the lockfile was compiled")
	}
	if len(current) > 0 && payload["template_dependencies"] == nil {
		return errors.New("lockfile states no template provenance")
	}
	storedTemplates, err := storedUserTemplates(payload["template_dependencies"])
	if err != nil {
		return err
	}
	if !slices.Equal(storedTemplates, userTemplates(current)) {
		return errors.New("user templates changed since the lockfile was compiled")
	}
	return nil
}

// policyInputs lists the policy texts behind source records. Entry documents
// compile only through their inline blocks, which have their own records.
func policyInputs(records []interface{}) ([]policyInput, error) {
	inputs := make([]policyInput, 0, len(records))
	for index, item := range records {
		record, ok := item.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("lockfile sources[%d] must contain an object", index)
		}
		kind, _ := record["kind"].(string)
		input := policyInput{kind: kind}
		input.path, _ = record["path"].(string)
		input.block, _ = record["block_id"].(string)
		input.digest, _ = record["content_sha256"].(string)
		if len(input.digest) != 64 {
			return nil, fmt.Errorf("lockfile sources[%d].content_sha256 is invalid", index)
		}
		switch policy.SourceKind(kind) {
		case policy.SourceClaudeMD, policy.SourceAgentsMD, policy.SourceStartMD:
			continue
		case policy.SourceInlineBlock:
			// The block ID is the line of the block, which prose moves.
			input.block = ""
		case policy.SourcePreset:
			_, owner, err := presets.Path(input.block)
			if err != nil {
				return nil, err
			}
			if owner == presets.SourceBundled {
				input.digest = ""
			}
		}
		inputs = append(inputs, input)
	}
	return inputs, nil
}

func storedUserTemplates(raw interface{}) ([]templates.Dependency, error) {
	if raw == nil {
		return nil, nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("encode stored template dependencies: %w", err)
	}
	var dependencies []templates.Dependency
	if err := json.Unmarshal(data, &dependencies); err != nil {
		return nil, fmt.Errorf("decode stored template dependencies: %w", err)
	}
	return userTemplates(dependencies), nil
}

func userTemplates(dependencies []templates.Dependency) []templates.Dependency {
	var owned []templates.Dependency
	for _, dependency := range dependencies {
		if dependency.Source != templates.SourceBuiltin {
			owned = append(owned, dependency)
		}
	}
	return owned
}
