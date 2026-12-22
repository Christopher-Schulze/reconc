package runtime

import (
	"bytes"
	"context"
	"encoding/json"

	"reconc.dev/reconc/internal/action"

	stderrors "errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"reconc.dev/reconc/internal/compiler"

	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/policy"

	contractschema "reconc.dev/reconc/internal/schema"
)

func rewriteLockfileWithDigest(t *testing.T, repo string, mutate func(map[string]interface{})) {
	t.Helper()
	lockPath := filepath.Join(repo, compiler.LockfileRelativePath)
	data, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]interface{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil {
		t.Fatal(err)
	}
	mutate(payload)
	digest, err := compiler.ComputeLockDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	payload["lock_digest"] = digest
	updated, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, append(updated, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimePlanRejectsMalformedCurrentRulesAfterEnvelopeValidation(t *testing.T) {
	mutations := []struct {
		name   string
		mutate func(map[string]interface{})
	}{
		{name: "unknown field", mutate: func(rule map[string]interface{}) { rule["unexpected"] = true }},
		{name: "wrong type", mutate: func(rule map[string]interface{}) { rule["paths"] = "generated/**" }},
		{name: "unsupported kind", mutate: func(rule map[string]interface{}) { rule["kind"] = "future_rule" }},
		{name: "invalid shape", mutate: func(rule map[string]interface{}) { delete(rule, "paths") }},
		{name: "unsupported claims", mutate: func(rule map[string]interface{}) {
			rule["claims"] = []interface{}{"reviewed"}
		}},
		{name: "malformed template", mutate: func(rule map[string]interface{}) {
			rule["kind"] = "require_claim"
			rule["when_paths"] = []interface{}{"docs/{task-id}.md"}
		}},
		{name: "cross-kind assurance", mutate: func(rule map[string]interface{}) {
			rule["assurance"] = []interface{}{map[string]interface{}{
				"id": "layout", "type": "repository_layout", "required_root_entries": []interface{}{"go.mod"},
			}}
		}},
	}
	for _, test := range mutations {
		t.Run(test.name, func(t *testing.T) {
			withRECONCHome(t)
			repo := makeRepo(t, "# project\n", "", "rules:\n  - id: generated\n    kind: deny_write\n    paths: ['generated/**']\n    mode: block\n    message: generated\n")
			rewriteLockfileWithDigest(t, repo, func(payload map[string]interface{}) {
				rules := payload["rules"].([]interface{})
				test.mutate(rules[0].(map[string]interface{}))
			})
			if _, err := CheckRepoPolicy(repo, Empty()); err == nil || !strings.Contains(err.Error(), "refresh required") {
				t.Fatalf("malformed current rule was accepted: %v", err)
			}
		})
	}
}

func TestRuntimePlanRejectsInvalidAssuranceCommandPolicyAcrossAllLockFormats(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules:\n  - id: assurance\n    kind: require_assurance\n    when_paths: ['**']\n    assurance:\n      - id: live\n        type: live_verification\n        commands: ['go test ./...']\n    mode: block\n    message: assurance\n")
	body, err := os.ReadFile(filepath.Join(repo, compiler.LockfileRelativePath))
	if err != nil {
		t.Fatal(err)
	}
	var current map[string]interface{}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&current); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		for _, commandPolicy := range []interface{}{nil, "unknown"} {
			malformed := cloneRuntimeLockPayload(t, current)
			gate := malformed["rules"].([]interface{})[0].(map[string]interface{})["assurance"].([]interface{})[0].(map[string]interface{})
			if commandPolicy == nil {
				delete(gate, "command_policy")
			} else {
				gate["command_policy"] = commandPolicy
			}
			prepareRuntimeLockVersion(t, malformed, version)
			lock := decodeRuntimeLockPayload(t, malformed)
			if _, err := compileRuntimePlanWithParts(lock.payload, lock.rulesJSON, lock.actionsJSON, lock.actions); err == nil || !strings.Contains(err.Error(), "command_policy must be all or any") {
				t.Fatalf("format-%s command_policy=%v was accepted: %v", version, commandPolicy, err)
			}
		}
	}
}

func TestRuntimePlanPreservesExplicitZeroProofAgeFromCompiledPolicy(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules:\n  - id: assurance\n    kind: require_assurance\n    when_paths: ['**']\n    assurance:\n      - id: proof\n        type: substantive_proof\n        proof_file: proof.json\n        max_age_hours: 0\n    mode: block\n    message: assurance\n")
	plan, err := NewEvaluator().loadFreshRuntimePlan(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.rules) != 1 || len(plan.rules[0].Assurance) != 1 || plan.rules[0].Assurance[0].MaxAgeHours != 0 {
		t.Fatalf("compiled zero-age proof contract = %+v", plan.rules)
	}
	body, err := os.ReadFile(filepath.Join(repo, compiler.LockfileRelativePath))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), `"max_age_hours": 0`) {
		t.Fatal("zero-age proof emitted an unnecessary lockfile field instead of the canonical omitted-zero form")
	}
}

func TestRuntimePlanRejectsDeadCheckPathFieldsAcrossAllLockFormats(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules:\n  - id: gate\n    kind: all_of\n    when_paths: ['src/**']\n    checks:\n      - kind: require_claim\n        claims: [approved]\n    mode: block\n    message: gate\n")
	data, err := os.ReadFile(filepath.Join(repo, compiler.LockfileRelativePath))
	if err != nil {
		t.Fatal(err)
	}
	var current map[string]interface{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&current); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		version := version
		t.Run("format-"+version, func(t *testing.T) {
			valid := cloneRuntimeLockPayload(t, current)
			prepareRuntimeLockVersion(t, valid, version)
			lock := decodeRuntimeLockPayload(t, valid)
			if _, err := compileRuntimePlanWithParts(lock.payload, lock.rulesJSON, lock.actionsJSON, lock.actions); err != nil {
				t.Fatalf("valid format-%s lock failed: %v", version, err)
			}
			for _, field := range []string{"before_paths", "when_paths"} {
				malformed := cloneRuntimeLockPayload(t, current)
				check := malformed["rules"].([]interface{})[0].(map[string]interface{})["checks"].([]interface{})[0].(map[string]interface{})
				check[field] = []interface{}{"dead/**"}
				prepareRuntimeLockVersion(t, malformed, version)
				lock := decodeRuntimeLockPayload(t, malformed)
				if _, err := compileRuntimePlanWithParts(lock.payload, lock.rulesJSON, lock.actionsJSON, lock.actions); err == nil ||
					!strings.Contains(err.Error(), "unknown field") || !strings.Contains(err.Error(), field) {
					t.Fatalf("format-%s check.%s was accepted: %v", version, field, err)
				}
			}
		})
	}
}

func cloneRuntimeLockPayload(t testing.TB, payload map[string]interface{}) map[string]interface{} {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var clone map[string]interface{}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&clone); err != nil {
		t.Fatal(err)
	}
	return clone
}

func prepareRuntimeLockVersion(t testing.TB, payload map[string]interface{}, version string) {
	t.Helper()
	payload["$schema"] = contractschema.ResolveVersion(contractschema.PolicyLock, version)
	payload["format_version"] = version
	payload["sources"] = []interface{}{}
	payload["source_count"] = json.Number("0")
	payload["source_digest"] = strings.Repeat("0", 64)
	delete(payload, "lock_digest")
	if version == "1" {
		payload["repo_root"] = "/tmp/reconc-legacy"
		discovery := payload["discovery"].(map[string]interface{})
		discovery["repo_root"] = "/tmp/reconc-legacy"
		discovery["start_path"] = "/tmp/reconc-legacy"
		delete(payload, "actions")
		setLegacyV1SourceDigest(t, payload)
		return
	}
	if version == "2" || version == "3" || version == "4" {
		delete(payload, "actions")
	}
	if version == "5" {
		delete(payload["actions"].(map[string]interface{}), "ledger")
	}
	digest, err := compiler.ComputeLockDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	payload["lock_digest"] = digest
}

func decodeRuntimeLockPayload(t testing.TB, payload map[string]interface{}) *decodedLockfile {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := decodeLockfile(body)
	if err != nil {
		t.Fatal(err)
	}
	return lock
}

func TestRuntimePlanRejectsMalformedEvidenceContracts(t *testing.T) {
	mutations := []struct {
		name       string
		policyText string
		mutate     func(map[string]interface{})
	}{
		{
			name:       "escaping required file",
			policyText: "rules:\n  - id: proof\n    kind: require_fresh_file\n    when_paths: ['src/**']\n    required_files:\n      - path: proof.md\n    mode: block\n    message: proof\n",
			mutate: func(rule map[string]interface{}) {
				rule["required_files"].([]interface{})[0].(map[string]interface{})["path"] = "../proof.md"
			},
		},
		{
			name:       "assertion-free evidence",
			policyText: "rules:\n  - id: proof\n    kind: require_evidence\n    when_paths: ['src/**']\n    evidence:\n      - file: proof.md\n        must_exist: true\n    mode: block\n    message: proof\n",
			mutate: func(rule map[string]interface{}) {
				delete(rule["evidence"].([]interface{})[0].(map[string]interface{}), "must_exist")
			},
		},
	}
	for _, test := range mutations {
		t.Run(test.name, func(t *testing.T) {
			withRECONCHome(t)
			repo := makeRepo(t, "# project\n", "", test.policyText)
			rewriteLockfileWithDigest(t, repo, func(payload map[string]interface{}) {
				test.mutate(payload["rules"].([]interface{})[0].(map[string]interface{}))
			})
			if _, err := CheckRepoPolicy(repo, Empty()); err == nil || !strings.Contains(err.Error(), "refresh required") {
				t.Fatalf("malformed evidence contract was accepted: %v", err)
			}
		})
	}
}

func TestEvaluatorZeroValueIsUsable(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	var evaluator Evaluator
	if _, err := evaluator.CheckRepoPolicy(repo, Empty()); err != nil {
		t.Fatalf("zero-value evaluator failed: %v", err)
	}
}

func TestRuntimePlanRejectsUnknownEnvelopeAndSourceFields(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(map[string]interface{})
	}{
		{name: "envelope", mutate: func(payload map[string]interface{}) { payload["unexpected"] = true }},
		{name: "discovery", mutate: func(payload map[string]interface{}) {
			payload["discovery"].(map[string]interface{})["unexpected"] = true
		}},
		{name: "source", mutate: func(payload map[string]interface{}) {
			payload["sources"].([]interface{})[0].(map[string]interface{})["unexpected"] = true
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			withRECONCHome(t)
			repo := makeRepo(t, "# project\n", "", "rules: []\n")
			rewriteLockfileWithDigest(t, repo, test.mutate)
			if _, err := CheckRepoPolicy(repo, Empty()); err == nil || !strings.Contains(err.Error(), "unknown field") {
				t.Fatalf("unknown %s field was accepted: %v", test.name, err)
			}
		})
	}
}

func TestCurrentLockfilePlaceholderEnvelopeRejectsMalformedFields(t *testing.T) {
	for _, test := range []struct {
		name    string
		mutate  func(map[string]interface{})
		wantErr string
	}{
		{name: "compiler version type", mutate: func(payload map[string]interface{}) {
			payload["compiler_version"] = true
		}, wantErr: "typed envelope is invalid"},
		{name: "source precedence type", mutate: func(payload map[string]interface{}) {
			payload["source_precedence"] = "global"
		}, wantErr: "typed envelope is invalid"},
		{name: "missing rules", mutate: func(payload map[string]interface{}) {
			delete(payload, "rules")
		}, wantErr: "missing canonical rules or actions"},
		{name: "missing actions", mutate: func(payload map[string]interface{}) {
			delete(payload, "actions")
		}, wantErr: "missing canonical rules or actions"},
	} {
		t.Run(test.name, func(t *testing.T) {
			withRECONCHome(t)
			repo := makeRepo(t, "# project\n", "", "rules: []\n")
			rewriteLockfileWithDigest(t, repo, test.mutate)
			if _, err := CheckRepoPolicy(repo, Empty()); err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("malformed current envelope error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestRuntimePlanCacheInvalidatesOnSourceAndLockChanges(t *testing.T) {
	withRECONCHome(t)
	policyText := "rules:\n  - id: generated\n    kind: deny_write\n    paths: ['generated/**']\n    mode: block\n    message: generated\n"
	repo := makeRepo(t, "# project\n", "", policyText)
	evaluator := NewEvaluator()
	first, err := evaluator.loadFreshRuntimePlan(repo)
	if err != nil {
		t.Fatal(err)
	}
	second, err := evaluator.loadFreshRuntimePlan(repo)
	if err != nil || first != second {
		t.Fatalf("unchanged plan was not reused: first=%p second=%p err=%v", first, second, err)
	}

	policyPath := filepath.Join(repo, "policies", "rules.yml")
	if err := os.WriteFile(policyPath, []byte(strings.Replace(policyText, "generated/**", "dist/**", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := evaluator.loadFreshRuntimePlan(repo); err == nil || !strings.Contains(err.Error(), "source_digest") {
		t.Fatalf("source drift did not invalidate the plan: %v", err)
	}
	if err := os.WriteFile(policyPath, []byte(policyText), 0o644); err != nil {
		t.Fatal(err)
	}
	restored, err := evaluator.loadFreshRuntimePlan(repo)
	if err != nil || restored == first {
		t.Fatalf("restored source did not rebuild the invalidated plan: plan=%p err=%v", restored, err)
	}

	lockPath := filepath.Join(repo, compiler.LockfileRelativePath)
	originalLock, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	rewriteLockfileWithDigest(t, repo, func(payload map[string]interface{}) {
		payload["rules"].([]interface{})[0].(map[string]interface{})["unexpected"] = true
	})
	if _, err := evaluator.loadFreshRuntimePlan(repo); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("lock drift did not invalidate and reject the plan: %v", err)
	}
	if err := os.WriteFile(lockPath, originalLock, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := evaluator.loadFreshRuntimePlan(repo); err != nil {
		t.Fatalf("restored lockfile did not rebuild: %v", err)
	}
}

func TestRuntimePlanConcurrentSameRootPublishesOnePlan(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	evaluator := NewEvaluator()
	const workers = 16
	plans := make(chan *runtimePlan, workers)
	errors := make(chan error, workers)
	var group sync.WaitGroup
	group.Add(workers)
	for range workers {
		go func() {
			defer group.Done()
			plan, err := evaluator.loadRuntimePlan(repo)
			plans <- plan
			errors <- err
		}()
	}
	group.Wait()
	close(plans)
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	var first *runtimePlan
	for plan := range plans {
		if first == nil {
			first = plan
			continue
		}
		if plan != first {
			t.Fatalf("same-root concurrent load published multiple plans: first=%p other=%p", first, plan)
		}
	}
	if len(evaluator.loads) != 0 || len(evaluator.plans) != 1 {
		t.Fatalf("load state leaked: active=%d cached=%d", len(evaluator.loads), len(evaluator.plans))
	}
}

func TestRuntimePlanCanceledWaiterReturnsWithoutStoppingOwner(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	evaluator := NewEvaluator()
	hookEntered := make(chan struct{})
	release := make(chan struct{})
	var hookOnce sync.Once
	evaluator.loadHook = func(stage runtimePlanLoadStage) {
		if stage != runtimePlanLoadAfterSourceSnapshot {
			return
		}
		hookOnce.Do(func() {
			close(hookEntered)
			<-release
		})
	}
	type loadResult struct {
		plan *runtimePlan
		err  error
	}
	ownerDone := make(chan loadResult, 1)
	go func() {
		plan, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
		ownerDone <- loadResult{plan: plan, err: err}
	}()
	select {
	case <-hookEntered:
	case <-time.After(time.Second):
		t.Fatal("runtime plan owner did not reach deterministic load hook")
	}
	waiterContext, cancelWaiter := context.WithCancel(context.Background())
	waiterDone := make(chan error, 1)
	go func() {
		_, err := evaluator.loadRuntimePlanWithContext(waiterContext, repo)
		waiterDone <- err
	}()
	cancelWaiter()
	select {
	case err := <-waiterDone:
		if !stderrors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled waiter remained blocked behind owner")
	}
	close(release)
	select {
	case result := <-ownerDone:
		if result.err != nil || result.plan == nil {
			t.Fatalf("owner load = %+v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("owner load did not complete after release")
	}
	evaluator.mu.Lock()
	defer evaluator.mu.Unlock()
	if len(evaluator.loads) != 0 || len(evaluator.plans) != 1 {
		t.Fatalf("load state after canceled waiter = active %d cached %d", len(evaluator.loads), len(evaluator.plans))
	}
}

func TestRuntimePlanCanceledOwnerDoesNotStopSurvivingWaiter(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	evaluator := NewEvaluator()
	hookEntered := make(chan struct{})
	release := make(chan struct{})
	var hookOnce sync.Once
	evaluator.loadHook = func(stage runtimePlanLoadStage) {
		if stage != runtimePlanLoadAfterSourceSnapshot {
			return
		}
		hookOnce.Do(func() {
			close(hookEntered)
			<-release
		})
	}
	ownerContext, cancelOwner := context.WithCancel(context.Background())
	ownerDone := make(chan error, 1)
	go func() {
		_, err := evaluator.loadRuntimePlanWithContext(ownerContext, repo)
		ownerDone <- err
	}()
	select {
	case <-hookEntered:
	case <-time.After(time.Second):
		t.Fatal("runtime plan owner did not reach deterministic load hook")
	}
	joined := make(chan struct{})
	evaluator.joinHook = func(root string, callers int, gen uint64) {
		if callers == 2 {
			select {
			case <-joined:
			default:
				close(joined)
			}
		}
	}
	waiterDone := make(chan error, 1)
	go func() {
		_, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
		waiterDone <- err
	}()
	select {
	case <-joined:
	case <-time.After(time.Second):
		t.Fatal("surviving waiter did not join shared load")
	}
	cancelOwner()
	select {
	case err := <-ownerDone:
		if !stderrors.Is(err, context.Canceled) {
			t.Fatalf("canceled owner error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled owner did not return while waiter survived")
	}
	close(release)
	select {
	case err := <-waiterDone:
		if err != nil {
			t.Fatalf("surviving waiter error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("surviving waiter did not receive shared plan")
	}
	evaluator.mu.Lock()
	defer evaluator.mu.Unlock()
	if len(evaluator.loads) != 0 || len(evaluator.plans) != 1 {
		t.Fatalf("shared load state after owner cancellation: active %d cached %d", len(evaluator.loads), len(evaluator.plans))
	}
}

func TestRuntimePlanCanceledOwnerLeavesNoPartialLoad(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	evaluator := NewEvaluator()
	hookEntered := make(chan struct{})
	release := make(chan struct{})
	evaluator.loadHook = func(stage runtimePlanLoadStage) {
		if stage != runtimePlanLoadAfterSourceSnapshot {
			return
		}
		close(hookEntered)
		<-release
	}
	ownerContext, cancelOwner := context.WithCancel(context.Background())
	ownerDone := make(chan error, 1)
	go func() {
		_, err := evaluator.loadRuntimePlanWithContext(ownerContext, repo)
		ownerDone <- err
	}()
	select {
	case <-hookEntered:
	case <-time.After(time.Second):
		t.Fatal("runtime plan owner did not reach deterministic load hook")
	}
	evaluator.mu.Lock()
	load := evaluator.loads[repo]
	evaluator.mu.Unlock()
	if load == nil {
		close(release)
		cancelOwner()
		t.Fatal("paused worker has no registered load")
	}
	cancelOwner()
	// Caller cancellation reaches the separately owned worker asynchronously.
	select {
	case <-load.ctx.Done():
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("last caller did not cancel the shared worker")
	}
	close(release)
	select {
	case err := <-ownerDone:
		if !stderrors.Is(err, context.Canceled) {
			t.Fatalf("canceled owner error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled owner did not terminate")
	}
	evaluator.mu.Lock()
	active, cached := len(evaluator.loads), len(evaluator.plans)
	evaluator.mu.Unlock()
	if active != 0 || cached != 0 {
		t.Fatalf("canceled owner leaked load state: active %d cached %d", active, cached)
	}
	evaluator.loadHook = nil
	if _, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo); err != nil {
		t.Fatalf("uncanceled retry after owner cancellation: %v", err)
	}
}

func TestRuntimePlanLastCallerDoesNotJoinDrainingGeneration(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	evaluator := NewEvaluator()
	aEntered := make(chan struct{})
	aRelease := make(chan struct{})
	evaluator.loadHook = func(stage runtimePlanLoadStage) {
		if stage != runtimePlanLoadAfterSourceSnapshot {
			return
		}
		evaluator.mu.Lock()
		gen := uint64(0)
		if load := evaluator.loads[repo]; load != nil {
			gen = load.gen
		}
		evaluator.mu.Unlock()
		if gen == 1 {
			close(aEntered)
			<-aRelease
		}
	}
	drainEntered := make(chan struct{})
	allowDrain := make(chan struct{})
	bDone := make(chan error, 1)
	evaluator.drainHook = func(root string, gen uint64) {
		if gen != 1 {
			return
		}
		close(drainEntered)
		<-allowDrain
		go func() {
			_, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
			bDone <- err
		}()
	}
	ownerContext, cancelOwner := context.WithCancel(context.Background())
	ownerDone := make(chan error, 1)
	go func() {
		_, err := evaluator.loadRuntimePlanWithContext(ownerContext, repo)
		ownerDone <- err
	}()
	select {
	case <-aEntered:
	case <-time.After(time.Second):
		t.Fatal("generation A did not reach snapshot hook")
	}
	cancelOwner()
	select {
	case <-drainEntered:
	case <-time.After(time.Second):
		t.Fatal("last caller did not mark generation A non-joinable")
	}
	evaluator.mu.Lock()
	draining := evaluator.loads[repo]
	evaluator.mu.Unlock()
	if draining != nil && draining.gen == 1 && draining.joinable {
		close(allowDrain)
		close(aRelease)
		t.Fatal("draining generation remained joinable")
	}
	close(allowDrain)
	select {
	case err := <-bDone:
		if err != nil {
			t.Fatalf("replacement generation inherited draining cancellation: %v", err)
		}
	case <-time.After(5 * time.Second):
		close(aRelease)
		t.Fatal("replacement generation did not complete")
	}
	close(aRelease)
	select {
	case err := <-ownerDone:
		if !stderrors.Is(err, context.Canceled) {
			t.Fatalf("generation A error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("generation A did not return")
	}
	evaluator.mu.Lock()
	defer evaluator.mu.Unlock()
	if len(evaluator.loads) != 0 || len(evaluator.plans) != 1 {
		t.Fatalf("overlapping generation state: active %d cached %d", len(evaluator.loads), len(evaluator.plans))
	}
}

func TestRuntimePlanCanceledFreshnessKeepsValidatedCache(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	evaluator := NewEvaluator()
	first, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
	if err != nil || first == nil {
		t.Fatalf("initial load: %v", err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	evaluator.cacheObserveHook = func(root string, gen uint64) {
		close(entered)
		<-release
	}
	callerContext, cancelCaller := context.WithCancel(context.Background())
	callerDone := make(chan error, 1)
	go func() {
		_, err := evaluator.loadRuntimePlanWithContext(callerContext, repo)
		callerDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("cache hit did not reach freshness observation")
	}
	cancelCaller()
	close(release)
	select {
	case err := <-callerDone:
		if !stderrors.Is(err, context.Canceled) {
			t.Fatalf("canceled cache hit error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled cache hit did not return")
	}
	evaluator.cacheObserveHook = nil
	second, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
	if err != nil || second != first {
		t.Fatalf("validated cache was dropped: plan=%p err=%v", second, err)
	}
}

func TestRuntimePlanDeadlineFreshnessKeepsValidatedCache(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	evaluator := NewEvaluator()
	first, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
	if err != nil || first == nil {
		t.Fatalf("initial load: %v", err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	evaluator.cacheObserveHook = func(root string, gen uint64) {
		close(entered)
		<-release
	}
	callerContext, cancelCaller := context.WithDeadline(context.Background(), time.Now().Add(time.Hour))
	callerDone := make(chan error, 1)
	go func() {
		_, err := evaluator.loadRuntimePlanWithContext(callerContext, repo)
		callerDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("cache hit did not reach freshness observation")
	}
	cancelCaller()
	close(release)
	select {
	case err := <-callerDone:
		if !stderrors.Is(err, context.Canceled) && !stderrors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("deadline cache hit error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deadline cache hit did not return")
	}
	evaluator.cacheObserveHook = nil
	second, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
	if err != nil || second != first {
		t.Fatalf("validated cache was dropped after deadline: plan=%p err=%v", second, err)
	}
}

func TestRuntimePlanOldWorkerDoesNotInvalidateNewerCache(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	evaluator := NewEvaluator()
	aEntered := make(chan struct{})
	aRelease := make(chan struct{})
	evaluator.loadHook = func(stage runtimePlanLoadStage) {
		if stage != runtimePlanLoadAfterSourceSnapshot {
			return
		}
		evaluator.mu.Lock()
		gen := uint64(0)
		if load := evaluator.loads[repo]; load != nil {
			gen = load.gen
		}
		evaluator.mu.Unlock()
		if gen == 1 {
			close(aEntered)
			<-aRelease
		}
	}
	bPlan := make(chan *runtimePlan, 1)
	evaluator.drainHook = func(root string, gen uint64) {
		if gen != 1 {
			return
		}
		plan, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
		if err != nil {
			bPlan <- nil
			return
		}
		bPlan <- plan
	}
	ownerContext, cancelOwner := context.WithCancel(context.Background())
	ownerDone := make(chan error, 1)
	go func() {
		_, err := evaluator.loadRuntimePlanWithContext(ownerContext, repo)
		ownerDone <- err
	}()
	select {
	case <-aEntered:
	case <-time.After(time.Second):
		t.Fatal("generation A did not reach snapshot hook")
	}
	cancelOwner()
	var published *runtimePlan
	select {
	case published = <-bPlan:
		if published == nil {
			close(aRelease)
			t.Fatal("replacement generation failed")
		}
	case <-time.After(5 * time.Second):
		close(aRelease)
		t.Fatal("replacement generation did not publish")
	}
	close(aRelease)
	select {
	case err := <-ownerDone:
		if !stderrors.Is(err, context.Canceled) {
			t.Fatalf("generation A error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("generation A did not return")
	}
	evaluator.loadHook = nil
	evaluator.drainHook = nil
	kept, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
	if err != nil || kept != published {
		t.Fatalf("old worker mutated newer cache: plan=%p want=%p err=%v", kept, published, err)
	}
}

func TestRuntimePlanCallerAbortRecognizesCancellationAndDeadlines(t *testing.T) {
	if runtimePlanCallerAbort(nil) {
		t.Fatal("nil error treated as caller abort")
	}
	if !runtimePlanCallerAbort(context.Canceled) {
		t.Fatal("context.Canceled must abort")
	}
	if !runtimePlanCallerAbort(context.DeadlineExceeded) {
		t.Fatal("context.DeadlineExceeded must abort")
	}
	if !runtimePlanCallerAbort(fmt.Errorf("observe: %w", context.DeadlineExceeded)) {
		t.Fatal("wrapped deadline must abort")
	}
	if !runtimePlanCallerAbort(&rerrors.LockfileError{Message: "observe runtime source freshness", Cause: context.Canceled}) {
		t.Fatal("lockfile-wrapped cancellation must abort")
	}
	if runtimePlanCallerAbort(os.ErrNotExist) {
		t.Fatal("persistent IO error treated as caller abort")
	}
}

func TestRuntimePlanDeadlineExceededOwnedLoadKeepsValidatedCache(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	evaluator := NewEvaluator()
	first, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
	if err != nil || first == nil {
		t.Fatalf("initial load: %v", err)
	}
	deadline, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := evaluator.loadRuntimePlanOwned(deadline, repo, 1, nil); !stderrors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired owned load error = %v", err)
	}
	second, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
	if err != nil || second != first {
		t.Fatalf("deadline abort dropped validated cache: plan=%p err=%v", second, err)
	}
}

func TestRuntimePlanCanceledFreshLoadDoesNotRequireLockfileRefresh(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	evaluator := NewEvaluator()
	hookEntered := make(chan struct{})
	release := make(chan struct{})
	evaluator.loadHook = func(stage runtimePlanLoadStage) {
		if stage != runtimePlanLoadAfterSourceSnapshot {
			return
		}
		close(hookEntered)
		<-release
	}
	callerContext, cancelCaller := context.WithCancel(context.Background())
	callerDone := make(chan error, 1)
	go func() {
		_, err := evaluator.loadFreshRuntimePlanWithContext(callerContext, repo)
		callerDone <- err
	}()
	select {
	case <-hookEntered:
	case <-time.After(time.Second):
		t.Fatal("fresh load did not reach snapshot hook")
	}
	cancelCaller()
	close(release)
	select {
	case err := <-callerDone:
		if !stderrors.Is(err, context.Canceled) {
			t.Fatalf("canceled fresh load error = %v", err)
		}
		if strings.Contains(err.Error(), "explicit refresh required") {
			t.Fatalf("caller cancellation wrapped as lockfile refresh: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled fresh load did not return")
	}
	evaluator.mu.Lock()
	active, cached := len(evaluator.loads), len(evaluator.plans)
	evaluator.mu.Unlock()
	if active != 0 {
		t.Fatalf("canceled fresh load leaked in-flight state: active %d cached %d", active, cached)
	}
}

func TestRuntimePlanSlotWaiterCancelDoesNotStopOccupants(t *testing.T) {
	withRECONCHome(t)
	evaluator := NewEvaluator()
	entered := make(chan struct{}, maxRuntimePlanConcurrentLoads)
	release := make(chan struct{})
	evaluator.loadHook = func(stage runtimePlanLoadStage) {
		if stage != runtimePlanLoadAfterSourceSnapshot {
			return
		}
		entered <- struct{}{}
		<-release
	}
	occupantDone := make(chan error, maxRuntimePlanConcurrentLoads)
	occupants := make([]string, maxRuntimePlanConcurrentLoads)
	for index := range occupants {
		occupants[index] = makeRepo(t, "# project\n", "", "rules: []\n")
		go func(root string) {
			_, err := evaluator.loadRuntimePlanWithContext(context.Background(), root)
			occupantDone <- err
		}(occupants[index])
	}
	for range occupants {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("occupant did not acquire a compilation slot")
		}
	}
	fifth := makeRepo(t, "# project\n", "", "rules: []\n")
	waitSlot := make(chan struct{})
	allowWait := make(chan struct{})
	evaluator.slotWaitHook = func(root string) {
		if root != fifth {
			return
		}
		close(waitSlot)
		<-allowWait
	}
	fifthContext, cancelFifth := context.WithCancel(context.Background())
	fifthDone := make(chan error, 1)
	go func() {
		_, err := evaluator.loadRuntimePlanWithContext(fifthContext, fifth)
		fifthDone <- err
	}()
	select {
	case <-waitSlot:
	case <-time.After(time.Second):
		t.Fatal("fifth root did not wait for a compilation slot")
	}
	cancelFifth()
	close(allowWait)
	select {
	case err := <-fifthDone:
		if !stderrors.Is(err, context.Canceled) {
			t.Fatalf("slot waiter error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled slot waiter remained blocked")
	}
	close(release)
	for range occupants {
		select {
		case err := <-occupantDone:
			if err != nil {
				t.Fatalf("occupant load: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("occupant did not complete after slot waiter cancellation")
		}
	}
	evaluator.loadHook = nil
	evaluator.slotWaitHook = nil
	if _, err := evaluator.loadRuntimePlanWithContext(context.Background(), fifth); err != nil {
		t.Fatalf("retry after slot contention: %v", err)
	}
	evaluator.mu.Lock()
	defer evaluator.mu.Unlock()
	if len(evaluator.loads) != 0 {
		t.Fatalf("slot contention leaked in-flight loads: %d", len(evaluator.loads))
	}
}

func TestNilEvaluatorLoadRuntimePlanUsesIsolatedOwner(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules: []\n")
	var evaluator *Evaluator
	plan, err := evaluator.loadRuntimePlanWithContext(context.Background(), repo)
	if err != nil {
		t.Fatalf("nil evaluator load: %v", err)
	}
	if plan == nil {
		t.Fatal("nil evaluator returned no runtime plan")
	}
}

func TestTypedEvaluatorMatchesOneShotReports(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "default_mode: warn\n", `rules:
  - id: generated
    kind: deny_write
    paths: ['generated/**']
    mode: block
    message: generated
  - id: tests
    kind: require_command_success
    when_paths: ['src/**']
    commands: ['go test ./...']
    mode: warn
    message: tests
  - id: shell
    kind: all_of
    when_paths: ['src/**']
    checks:
      - kind: require_claim
        claims: ['reviewed']
      - kind: forbid_command
        commands: ['rm -rf']
    mode: warn
    message: shell
`)
	inputs := []ExecutionInputs{
		Empty(),
		{WritePaths: []string{"generated/out.go"}},
		{WritePaths: []string{"src/main.go"}, Claims: []string{"reviewed"}, CommandResults: []CommandResult{{Command: "go test ./...", Outcome: CommandOutcomeSuccess}}},
	}
	evaluator := NewEvaluator()
	for index, input := range inputs {
		oneShot, err := CheckRepoPolicy(repo, input)
		if err != nil {
			t.Fatalf("one-shot case %d: %v", index, err)
		}
		reused, err := evaluator.CheckRepoPolicy(repo, input)
		if err != nil {
			t.Fatalf("reused case %d: %v", index, err)
		}
		if !reflect.DeepEqual(oneShot, reused) {
			t.Fatalf("case %d report drift:\none-shot=%+v\nreused=%+v", index, oneShot, reused)
		}
	}
}

func TestMigratedRuntimePlanRetainsEmbeddedRuleParityCheck(t *testing.T) {
	withRECONCHome(t)
	policyText := "rules:\n  - id: r\n    kind: deny_write\n    paths: ['x']\n    mode: block\n    message: x\n"
	repo := makeRepo(t, "# project\n", "", policyText)
	rewriteLockfile(t, repo, func(payload map[string]interface{}) {
		payload["$schema"] = compiler.LegacyLockfileSchemaV1
		payload["format_version"] = "1"
		delete(payload, "actions")
		payload["repo_root"] = repo
		payload["sources"] = []interface{}{
			map[string]interface{}{"kind": "agents_md", "path": "AGENTS.md", "content": "# project\n"},
			map[string]interface{}{"kind": "policy_file", "path": "policies/rules.yml", "content": policyText},
		}
		setLegacyV1SourceDigest(t, payload)
		discovery := payload["discovery"].(map[string]interface{})
		discovery["repo_root"] = repo
		discovery["start_path"] = repo
		payload["rules"].([]interface{})[0].(map[string]interface{})["mode"] = "observe"
	})
	if _, err := CheckRepoPolicy(repo, Empty()); err == nil || !strings.Contains(err.Error(), "rules do not match") {
		t.Fatalf("migrated embedded-rule drift was accepted: %v", err)
	}
}

// TestRuntimePlanRejectsUnbindableCacheInputs re-checks the declared script
// inputs against the shape the Stop fingerprint can bind, so a hand-edited
// lockfile cannot smuggle a glob or an escaping path past the compiler.
func TestRuntimePlanRejectsUnbindableCacheInputs(t *testing.T) {
	const policyText = "rules:\n  - id: gate\n    kind: require_script\n    when_paths: ['src/**']\n    script: 'scripts/check.sh'\n    cache_inputs: ['build/report.json']\n    mode: block\n    message: gate\n"
	for _, test := range []struct {
		name  string
		value []interface{}
	}{
		{name: "glob", value: []interface{}{"build/**/*.json"}},
		{name: "escaping path", value: []interface{}{"../outside.json"}},
		// Both rooting conventions, because the same policy file must be
		// refused on Unix and on Windows.
		{name: "absolute path", value: []interface{}{"/etc/passwd"}},
		{name: "windows drive path", value: []interface{}{`C:\Windows\hosts`}},
		{name: "windows unc path", value: []interface{}{`\\server\share\report.json`}},
		{name: "backslash rooted path", value: []interface{}{`\etc\passwd`}},
		{name: "backslash escaping path", value: []interface{}{`..\outside.json`}},
		{name: "duplicate", value: []interface{}{"build/report.json", "build/report.json"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			withRECONCHome(t)
			repo := makeRepo(t, "# project\n", "", policyText)
			rewriteLockfileWithDigest(t, repo, func(payload map[string]interface{}) {
				rule := payload["rules"].([]interface{})[0].(map[string]interface{})
				rule["cache_inputs"] = test.value
			})
			if _, err := CheckRepoPolicy(repo, Empty()); err == nil || !strings.Contains(err.Error(), "refresh required") {
				t.Fatalf("unbindable cache_inputs was accepted: %v", err)
			}
		})
	}
}

// TestRuntimePlanCarriesDeclaredCacheInputs guards the accepted side so the
// rejection cases cannot pass by refusing everything.
func TestRuntimePlanCarriesDeclaredCacheInputs(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "",
		"rules:\n  - id: gate\n    kind: require_script\n    when_paths: ['src/**']\n    script: 'scripts/check.sh'\n    cache_inputs: ['build/report.json', 'STATUS.md']\n    mode: block\n    message: gate\n")
	if _, err := CheckRepoPolicy(repo, Empty()); err != nil {
		t.Fatalf("declared cache_inputs was rejected: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(repo, ".reconc", "policy.lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Rules []struct {
			CacheInputs []string `json:"cache_inputs"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(body, &lock); err != nil {
		t.Fatal(err)
	}
	if len(lock.Rules) != 1 || len(lock.Rules[0].CacheInputs) != 2 ||
		lock.Rules[0].CacheInputs[0] != "build/report.json" || lock.Rules[0].CacheInputs[1] != "STATUS.md" {
		t.Fatalf("compiled lockfile did not carry the declaration: %s", body)
	}
}

// TestRuntimePlanRejectsUnbindableCacheInputsInComposites is the sub-check half
// of the same contract: a composite carries its own script entries, and a
// hand-edited lockfile must not smuggle an unbindable declaration through them.
func TestRuntimePlanRejectsUnbindableCacheInputsInComposites(t *testing.T) {
	const policyText = "rules:\n  - id: gate\n    kind: all_of\n    when_paths: ['src/**']\n    checks:\n      - kind: require_script\n        script: 'scripts/check.sh'\n        cache_inputs: ['build/report.json']\n    mode: block\n    message: gate\n"
	for _, test := range []struct {
		name  string
		value []interface{}
	}{
		{name: "glob", value: []interface{}{"build/**/*.json"}},
		{name: "escaping path", value: []interface{}{"../outside.json"}},
		{name: "duplicate", value: []interface{}{"build/report.json", "build/report.json"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			withRECONCHome(t)
			repo := makeRepo(t, "# project\n", "", policyText)
			rewriteLockfileWithDigest(t, repo, func(payload map[string]interface{}) {
				rule := payload["rules"].([]interface{})[0].(map[string]interface{})
				check := rule["checks"].([]interface{})[0].(map[string]interface{})
				check["cache_inputs"] = test.value
			})
			if _, err := CheckRepoPolicy(repo, Empty()); err == nil || !strings.Contains(err.Error(), "refresh required") {
				t.Fatalf("unbindable composite cache_inputs was accepted: %v", err)
			}
		})
	}
}

func TestRuntimePlanReusesImmutableCommandExpectationsAcrossEvaluations(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", "rules:\n  - id: tests\n    kind: require_command_success\n    when_paths: ['src/**']\n    commands: ['go test ./...']\n    mode: block\n    message: tests\n  - id: shell\n    kind: forbid_command\n    commands: ['rm -rf']\n    mode: block\n    message: shell\n")
	evaluator := NewEvaluator()
	plan, err := evaluator.loadFreshRuntimePlan(repo)
	if err != nil {
		t.Fatal(err)
	}
	expectations := plan.commandExpectations
	if expectations == nil || expectations.repoRoot != repo || len(expectations.expected) != 2 {
		t.Fatalf("prepared command expectations = %#v", expectations)
	}

	firstCache := newCommandInvocationCache(expectations)
	secondCache := newCommandInvocationCache(expectations)
	firstCache.observedInvocations("go test ./...")
	if firstCache.commandExpectationPlan != secondCache.commandExpectationPlan || len(secondCache.observed) != 0 {
		t.Fatal("immutable expectations were not shared independently of evaluation-local observed state")
	}

	inputs := ExecutionInputs{
		WritePaths: []string{"src/main.go"},
		CommandResults: []CommandResult{{
			Command: "go test ./...", Outcome: CommandOutcomeSuccess,
		}},
	}
	firstReport, err := evaluateRuntimePlan(repo, plan, inputs, nil, evaluationComplete)
	if err != nil {
		t.Fatal(err)
	}
	secondReport, err := evaluateRuntimePlan(repo, plan, inputs, nil, evaluationComplete)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := evaluator.loadFreshRuntimePlan(repo)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(firstReport, secondReport) || reloaded != plan || reloaded.commandExpectations != expectations {
		t.Fatal("repeated evaluation rebuilt command expectations or changed decisions")
	}
}

func TestRuntimePlanIndexesForReusesSelectionsAndPreservesOrder(t *testing.T) {
	t.Parallel()
	plan := &runtimePlan{
		rules: []policy.Rule{
			{Kind: policy.KindDenyWrite},
			{Kind: policy.KindRequireRead},
			{Kind: policy.KindDenyWrite},
		},
		rulesByKind: map[policy.Kind][]int{
			policy.KindDenyWrite:   {0, 2},
			policy.KindRequireRead: {1},
		},
		preCommandRules: []int{2},
		preWriteRules:   []int{0, 1, 2},
	}
	if got := plan.indexesFor(nil, evaluationComplete); got != nil {
		t.Fatalf("unfiltered indexes = %#v, want nil", got)
	}
	preCommand := plan.indexesFor(nil, evaluationPreCommand)
	if !reflect.DeepEqual(preCommand, []int{2}) || &preCommand[0] != &plan.preCommandRules[0] {
		t.Fatalf("pre-command indexes were not reused: %#v", preCommand)
	}
	preWrite := plan.indexesFor(nil, evaluationPreWrite)
	if !reflect.DeepEqual(preWrite, []int{0, 1, 2}) || &preWrite[0] != &plan.preWriteRules[0] {
		t.Fatalf("pre-write indexes were not reused: %#v", preWrite)
	}
	deny := plan.indexesFor(map[policy.Kind]struct{}{policy.KindDenyWrite: {}}, evaluationComplete)
	if !reflect.DeepEqual(deny, []int{0, 2}) || &deny[0] != &plan.rulesByKind[policy.KindDenyWrite][0] {
		t.Fatalf("single-kind indexes were not reused: %#v", deny)
	}
	mixed := plan.indexesFor(map[policy.Kind]struct{}{
		policy.KindDenyWrite:   {},
		policy.KindRequireRead: {},
	}, evaluationComplete)
	if mixed != nil {
		t.Fatalf("all-rule selection = %#v, want nil", mixed)
	}
	for name, kinds := range map[string]map[policy.Kind]struct{}{
		"empty":   {},
		"unknown": {policy.Kind("future"): {}},
	} {
		if got := plan.indexesFor(kinds, evaluationComplete); got == nil || len(got) != 0 {
			t.Fatalf("%s selection = %#v, want non-nil empty", name, got)
		}
	}
}

func TestRuntimePlanCommandExpectationsPreserveRootAnchoredPolicySemantics(t *testing.T) {
	withRECONCHome(t)
	repo := t.TempDir()
	writeFile(t, repo, "AGENTS.md", "# project\n")
	writeFile(t, repo, "policies/rules.yml", "rules:\n  - id: tests\n    kind: require_command_success\n    when_paths: ['src/**']\n    commands: ['cd "+repo+" && go test ./...']\n    mode: block\n    message: tests\n")
	if _, err := compiler.CompileRepoPolicy(repo, "0.1.0-test"); err != nil {
		t.Fatal(err)
	}
	report, err := NewEvaluator().CheckRepoPolicy(repo, ExecutionInputs{
		WritePaths: []string{"src/main.go"},
		CommandResults: []CommandResult{{
			Command: "go test ./...", Outcome: CommandOutcomeSuccess,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Decision != DecisionPass {
		t.Fatalf("root-anchored prepared expectation decision = %s, violations=%+v", report.Decision, report.Violations)
	}
}

func (e *Evaluator) loadRuntimePlan(root string) (*runtimePlan, error) {
	return e.loadRuntimePlanWithContext(context.Background(), root)
}

func compileRuntimePlan(payload map[string]interface{}) (*runtimePlan, error) {
	return compileRuntimePlanWithParts(payload, nil, nil, nil)
}

func compileRuntimePlanWithParts(payload map[string]interface{}, rulesJSON, actionsJSON []byte, compiledActions *action.CompiledPlan) (*runtimePlan, error) {
	return compileRuntimePlanPrepared(payload, nil, rulesJSON, actionsJSON, nil, compiledActions, "")
}

func decodeRuntimeRules(raw interface{}) ([]policy.Rule, error) {
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "encode compiled rules for typed runtime plan", Cause: err}
	}
	return decodeRuntimeRulesJSON(data)
}
