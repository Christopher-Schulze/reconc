package customruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"unicode/utf8"

	"reconc.dev/reconc/internal/strictjson"
)

// DecodeManifest strictly decodes, canonicalizes, and validates one manifest.
func DecodeManifest(body []byte) (Manifest, error) {
	if len(body) == 0 || len(body) > MaxManifestBytes || !utf8.Valid(body) {
		return Manifest{}, fmt.Errorf("custom runtime manifest must be non-empty UTF-8 within %d bytes", MaxManifestBytes)
	}
	if err := validateManifestShape(body); err != nil {
		return Manifest{}, err
	}
	var manifest Manifest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("decode custom runtime manifest: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Manifest{}, fmt.Errorf("custom runtime manifest must contain exactly one JSON object")
	}
	if manifest.Routes == nil {
		return Manifest{}, fmt.Errorf("custom runtime routes must not be null")
	}
	if err := validateManifest(manifest); err != nil {
		return Manifest{}, err
	}
	sort.Slice(manifest.Routes, func(left, right int) bool {
		return manifest.Routes[left].HostEvent < manifest.Routes[right].HostEvent
	})
	return manifest, nil
}

var (
	manifestFields = []string{"$schema", "format_version", "name", "display_name", "routes"}
	routeFields    = []string{
		"host_event", "event", "support", "response", "error_policy", "timeout_policy",
		"timeout_seconds", "max_output_bytes", "guarantees", "fields",
	}
	guaranteeFields = []string{
		"pre_execution", "synchronous_response", "authoritative_outcome",
		"continuation", "continuation_ack", "mcp_identity",
	}
	optionalMappingFields = []string{
		"tool_name", "tool_input", "tool_response", "tool_use_id", "error", "is_interrupt",
		"stop_hook_active", "strict_continuation", "exit_code", "mcp_tool",
		"mcp_server_fingerprint", "mcp_outcome",
	}
)

// validateManifestShape requires the exact field names and every required
// field, where encoding/json also accepts other letter cases and omissions.
func validateManifestShape(body []byte) error {
	if err := rejectDuplicateJSONKeys(body); err != nil {
		return err
	}
	manifest, err := exactObject(body, "custom runtime manifest", manifestFields)
	if err != nil {
		return err
	}
	var routes []json.RawMessage
	if json.Unmarshal(manifest["routes"], &routes) != nil {
		return fmt.Errorf("custom runtime routes must contain a list of objects")
	}
	for _, body := range routes {
		route, err := exactObject(body, "custom runtime route", routeFields, "max_continuations")
		if err != nil {
			return err
		}
		if _, err := exactObject(route["guarantees"], "custom runtime route.guarantees", guaranteeFields); err != nil {
			return err
		}
		if _, err := exactObject(route["fields"], "custom runtime route.fields", []string{"session_id"}, optionalMappingFields...); err != nil {
			return err
		}
	}
	return nil
}

func exactObject(body []byte, label string, required []string, optional ...string) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil || object == nil {
		return nil, fmt.Errorf("%s must contain an object", label)
	}
	for _, name := range slices.Sorted(maps.Keys(object)) {
		if !slices.Contains(required, name) && !slices.Contains(optional, name) {
			return nil, fmt.Errorf("%s contains unknown field %q", label, name)
		}
	}
	if err := requireJSONFields(object, required...); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	return object, nil
}

func requireJSONFields(document map[string]json.RawMessage, fields ...string) error {
	for _, field := range fields {
		value, ok := document[field]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("field %q is required and must not be null", field)
		}
	}
	return nil
}

func rejectDuplicateJSONKeys(body []byte) error {
	if !strictjson.IsObject(body) {
		return fmt.Errorf("custom runtime input must contain a JSON object")
	}
	err := strictjson.Validate(body, strictjson.Limits{Depth: maxHostJSONDepth, ReplaceInvalidText: true})
	if key, _, duplicate := strictjson.DuplicateKey(err); duplicate {
		return fmt.Errorf("custom runtime JSON contains duplicate key %q", key)
	}
	if err != nil {
		return fmt.Errorf("custom runtime input: %w", err)
	}
	return nil
}
