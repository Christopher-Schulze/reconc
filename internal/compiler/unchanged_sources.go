package compiler

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/presets"
	"reconc.dev/reconc/internal/schema"
	"reconc.dev/reconc/internal/templates"
)

// WritesLockfileIdentity reports whether stored names the exact lockfile
// contract this binary writes.
func WritesLockfileIdentity(stored map[string]interface{}) bool {
	formatVersion, _ := stored["format_version"].(string)
	schemaURL, _ := stored["$schema"].(string)
	return formatVersion == LockfileFormatVersion &&
		schema.AcceptsVersion(schema.PolicyLock, LockfileFormatVersion, schemaURL)
}

// policyInput is the part of one source record that decides which rules
// compile from it.
type policyInput struct {
	kind, path, block, digest string
}

// RenderForUnchangedSources compiles bundle in memory when stored describes
// exactly its policy. stored must carry a valid self-digest, and every policy
// text the repository or the user owns must be the one it was compiled from.
// Two things may differ: prose around the policy blocks of an entry document,
// and what the running binary supplies itself, which is the lockfile format,
// the compiler, and its bundled presets and templates. The result is what a
// refresh would write, so an update of the binary changes no decision that a
// refresh would not change. An edited policy source is never compiled here.
func RenderForUnchangedSources(stored map[string]interface{}, bundle *ingest.SourceBundle) ([]byte, error) {
	storedDigest, _ := stored["lock_digest"].(string)
	computedDigest, err := ComputeLockDigest(stored)
	if err != nil {
		return nil, fmt.Errorf("compute stored lockfile digest: %w", err)
	}
	if storedDigest == "" || storedDigest != computedDigest {
		return nil, errors.New("stored lockfile digest does not match its contents")
	}
	storedSources, ok := stored["sources"].([]interface{})
	if !ok {
		return nil, errors.New("stored lockfile sources must contain a list")
	}
	before, err := policyInputs(storedSources)
	if err != nil {
		return nil, err
	}
	currentSources := make([]interface{}, len(bundle.Sources))
	for index, source := range bundle.Sources {
		currentSources[index] = sourceToMap(source)
	}
	now, err := policyInputs(currentSources)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(before, now) {
		return nil, errors.New("policy sources changed since the lockfile was compiled")
	}
	version, _ := stored["compiler_version"].(string)
	_, body, err := renderPolicyBundle(bundle, version)
	if err != nil {
		return nil, err
	}
	var rendered struct {
		TemplateDependencies []templates.Dependency `json:"template_dependencies"`
	}
	if err := json.Unmarshal(body, &rendered); err != nil {
		return nil, fmt.Errorf("decode rendered template dependencies: %w", err)
	}
	if len(rendered.TemplateDependencies) > 0 && stored["template_dependencies"] == nil {
		return nil, errors.New("stored lockfile states no template provenance")
	}
	storedTemplates, err := storedUserTemplates(stored["template_dependencies"])
	if err != nil {
		return nil, err
	}
	if !slices.Equal(storedTemplates, userTemplates(rendered.TemplateDependencies)) {
		return nil, errors.New("user templates changed since the lockfile was compiled")
	}
	return body, nil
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
