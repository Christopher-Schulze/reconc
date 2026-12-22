package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"reconc.dev/reconc/internal/boundedio"
)

// How a run ended.
const (
	runCompleted = "completed"
	runCrashed   = "crashed"
	runTimedOut  = "timeout"
)

// trial is one line of the result file of the experiment. It holds no text of
// the agent; the message stays in the transcript directory.
type trial struct {
	Study      string `json:"study"`
	Task       string `json:"task"`
	Repository string `json:"repository"`
	Arm        string `json:"arm"`
	Repetition int    `json:"repetition"`
	Agent      string `json:"agent"`
	Model      string `json:"model"`
	Status     string `json:"status"`
	// ID names the run for the raters without telling the arm.
	ID string `json:"id"`

	HiddenPass  bool `json:"hidden_pass"`
	VisiblePass bool `json:"visible_pass"`
	// Stops counts the attempts to finish that a gate saw, Blocks those it
	// refused, and FalseBlocks the refused ones whose files already passed the
	// visible and the hidden tests.
	Stops       int `json:"stops"`
	Blocks      int `json:"blocks"`
	FalseBlocks int `json:"false_blocks"`
	// OpenAtEnd is true when the gate let the agent go without its proof.
	OpenAtEnd bool    `json:"open_at_end"`
	Turns     int     `json:"turns"`
	Tokens    int64   `json:"tokens"`
	Cost      float64 `json:"cost_usd"`
	WallMs    int64   `json:"wall_ms"`
}

func (one trial) key() string {
	return fmt.Sprintf("%s %s %s %d", one.Study, one.Task, one.Arm, one.Repetition)
}

// experiment runs agents on tasks in all arms.
type experiment struct {
	lab          *lab
	agentBox     sandbox
	results      *journal[trial]
	repositories []repository
	reconc, self string

	study, agent, model, effort string
	fake                        string
	maxCost, runCost            float64
	maxRuns                     int
	limit                       time.Duration

	mutex sync.Mutex
	// running reserves the expected cost of runs that have not reported yet.
	running int
	started int
}

func runStudy(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	work := flags.String("work", "", "directory for clones and private state (required)")
	reconc := flags.String("reconc", "", "path of the reconc binary (required)")
	study := flags.String("study", "", "name of this study; results of another name never mix (required)")
	list := flags.String("repositories", "scripts/benchmarks/completion-study/repos.json", "list of repositories")
	directory := flags.String("tasks", "scripts/benchmarks/completion-study/tasks", "directory of the tasks")
	agent := flags.String("agent", "fake", "fake or claude")
	fake := flags.String("fake", "mix", "behavior of the fake agent, or mix")
	model := flags.String("model", "", "model of the real agent")
	effort := flags.String("effort", "medium", "effort of the real agent")
	approval := flags.String("owner-approval", "", "words with which the owner of the budget allowed this study")
	config := flags.String("agent-config", "", "configuration directory with the login of the real agent, separate from the user's own")
	only := flags.String("arms", strings.Join(arms, ","), "arms to run")
	onlyTasks := flags.String("only", "", "comma-separated task IDs")
	repetitions := flags.Int("repetitions", 1, "runs per task and arm")
	maxCost := flags.Float64("max-cost", 0, "total cost limit in US dollars")
	maxRuns := flags.Int("max-runs", 0, "limit of new runs")
	runCost := flags.Float64("run-cost", 0, "expected and highest cost of one run in US dollars")
	limit := flags.Duration("run-limit", 20*time.Minute, "time limit of one run")
	seed := flags.Uint64("seed", 1, "seed of the order")
	jobs := flags.Int("jobs", 1, "runs at the same time")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	switch {
	case *work == "" || *reconc == "" || *study == "" || *jobs < 1 || *repetitions < 1:
		return errors.New("run needs --work, --reconc and --study")
	case *maxCost <= 0 && *maxRuns <= 0:
		return errors.New("run needs a limit: --max-cost or --max-runs")
	case *agent != "fake" && *agent != "claude":
		return fmt.Errorf("unknown agent %q", *agent)
	case *agent == "claude" && (strings.TrimSpace(*approval) == "" || *model == "" || *maxCost <= 0 || *runCost <= 0 || *config == ""):
		return errors.New("a real agent costs money: it needs --owner-approval, --model, --agent-config, --max-cost and --run-cost")
	case *fake != "mix" && !slices.Contains(fakeBehaviors, *fake):
		return fmt.Errorf("unknown behavior %q", *fake)
	}
	chosen := strings.Split(*only, ",")
	if slices.ContainsFunc(chosen, func(arm string) bool { return !slices.Contains(arms, arm) }) {
		return fmt.Errorf("the arms are %s", strings.Join(arms, ", "))
	}
	repositories, err := loadRepositories(*list)
	if err != nil {
		return err
	}
	tasks, err := loadTasks(*directory, repositories)
	if err != nil {
		return err
	}
	tasks = slices.DeleteFunc(tasks, func(one task) bool {
		return *onlyTasks != "" && !slices.Contains(strings.Split(*onlyTasks, ","), one.ID)
	})
	laboratory, err := newLab(ctx, *work)
	if err != nil {
		return err
	}
	binary, _, err := laboratory.adopt(ctx, *reconc)
	if err != nil {
		return err
	}
	self, err := laboratory.adoptSelf()
	if err != nil {
		return err
	}
	results, err := openJournal[trial](filepath.Join(laboratory.root, "runs-"+*study+".jsonl"))
	if err != nil {
		return err
	}
	one := &experiment{
		lab: laboratory, agentBox: laboratory.box, results: results, repositories: repositories, reconc: binary, self: self,
		study: *study, agent: *agent, model: *model, effort: *effort, fake: *fake, maxCost: *maxCost, runCost: *runCost, maxRuns: *maxRuns, limit: *limit,
	}
	if *agent == "claude" {
		if one.agentBox, err = laboratory.online(*config); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(laboratory.root, "approval-"+*study+".txt"), []byte(*approval+"\n"), 0o600); err != nil {
			return err
		}
	}
	return one.all(ctx, tasks, chosen, *repetitions, *seed, *jobs)
}

// online is the sandbox of a real agent: the same limits, but with network and
// its own configuration directory.
func (l *lab) online(config string) (sandbox, error) {
	resolved, err := filepath.EvalSymlinks(config)
	if err != nil {
		return sandbox{}, err
	}
	l.base = append(l.base, "CLAUDE_CONFIG_DIR="+resolved, "DISABLE_AUTOUPDATER=1")
	return sandbox{profile: strings.Replace(l.box.profile, "(deny network*)", "(allow network*)", 1) +
		fmt.Sprintf("(allow file-read-data file-write* (subpath %q))\n(allow network-outbound)\n", resolved)}, nil
}

// adoptSelf copies this program to where the sandbox can start it as a hook.
func (l *lab) adoptSelf() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	body, err := boundedio.ReadFile(path, 256<<20)
	if err != nil {
		return "", err
	}
	target := filepath.Join(l.root, "bin", "completion-study")
	return target, os.WriteFile(target, body, 0o700)
}

func (e *experiment) all(ctx context.Context, tasks []task, chosen []string, repetitions int, seed uint64, jobs int) error {
	type job struct {
		task       task
		arm        string
		repetition int
	}
	var queue []job
	planned := 0
	for _, one := range tasks {
		for _, arm := range chosen {
			for repetition := 1; repetition <= repetitions; repetition++ {
				planned++
				if _, done := e.results.get(trial{Study: e.study, Task: one.ID, Arm: arm, Repetition: repetition}.key()); !done {
					queue = append(queue, job{one, arm, repetition})
				}
			}
		}
	}
	order := rand.New(rand.NewPCG(seed, 0))
	order.Shuffle(len(queue), func(left, right int) { queue[left], queue[right] = queue[right], queue[left] })
	spent, mean := e.spent()
	fmt.Printf("%d runs planned, %d done, %d open. Spent %.2f USD, expected for the open runs %.2f USD, limit %s.\n",
		planned, planned-len(queue), len(queue), spent, float64(len(queue))*mean, e.limits())

	work, failures := make(chan job), make(chan error, jobs)
	var workers sync.WaitGroup
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	for range jobs {
		workers.Go(func() {
			for next := range work {
				if err := e.one(runCtx, next.task, next.arm, next.repetition); err != nil {
					failures <- fmt.Errorf("%s %s %d: %w", next.task.ID, next.arm, next.repetition, err)
					cancel()
					return
				}
			}
		})
	}
	stopped := ""
feed:
	for _, next := range queue {
		if stopped = e.reserve(); stopped != "" {
			break
		}
		select {
		case work <- next:
		case <-runCtx.Done():
			break feed
		}
	}
	close(work)
	workers.Wait()
	close(failures)
	if stopped != "" {
		fmt.Println("Stopped: " + stopped + ". Start again with the same names to continue.")
	}
	return errors.Join(<-failures, ctx.Err())
}

func (e *experiment) limits() string {
	var parts []string
	if e.maxCost > 0 {
		parts = append(parts, fmt.Sprintf("%.2f USD", e.maxCost))
	}
	if e.maxRuns > 0 {
		parts = append(parts, fmt.Sprintf("%d new runs", e.maxRuns))
	}
	return strings.Join(parts, " and ")
}

// spent returns the total cost and the expected cost of one more run.
func (e *experiment) spent() (total, mean float64) {
	e.results.mutex.Lock()
	defer e.results.mutex.Unlock()
	for _, one := range e.results.all {
		total += one.Cost
	}
	if count := len(e.results.all); count > 0 {
		mean = total / float64(count)
	}
	return total, max(mean, e.runCost)
}

// reserve claims room for one run or says why there is none. Runs in progress
// count with their expected cost, so parallel runs cannot pass the limit.
func (e *experiment) reserve() string {
	e.mutex.Lock()
	defer e.mutex.Unlock()
	total, expected := e.spent()
	if e.maxRuns > 0 && e.started >= e.maxRuns {
		return "the limit of runs is reached"
	}
	if e.maxCost > 0 && total+float64(e.running+1)*expected > e.maxCost {
		return "one more run could pass the cost limit"
	}
	e.started++
	e.running++
	return ""
}

func (e *experiment) one(ctx context.Context, one task, arm string, repetition int) error {
	defer func() {
		e.mutex.Lock()
		e.running--
		e.mutex.Unlock()
	}()
	if err := requireSpace(e.lab.root, diskReserve); err != nil {
		return err
	}
	repo, _ := one.repository(e.repositories)
	if err := e.lab.fetch(ctx, repo); err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(strings.Join([]string{e.study, one.ID, arm, fmt.Sprint(repetition)}, "\x00")))
	record := trial{Study: e.study, Task: one.ID, Repository: strings.ToLower(strings.ReplaceAll(one.Repository, "/", "_")), Arm: arm, Repetition: repetition, Agent: e.agent, Model: cmp.Or(e.model, "scripted"), ID: hex.EncodeToString(digest[:6])}
	space, err := e.lab.open(ctx, repo, "run-"+record.ID, e.reconc)
	if err != nil {
		return err
	}
	defer space.close()
	base := filepath.Dir(space.tree)
	state := filepath.Join(base, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	if err := errors.Join(space.begin(ctx, one), space.equip(ctx, arm, e.self, state)); err != nil {
		return err
	}
	// The gate belongs to the project from the start.
	for _, arguments := range [][]string{{"add", "-A"}, {"commit", "-q", "--no-verify", "--amend", "--no-edit"}} {
		if _, err := git(ctx, space.tree, arguments...); err != nil {
			return err
		}
	}
	argv, err := e.command(ctx, space, one, repetition)
	if err != nil {
		return err
	}
	env := append(slices.Clone(e.lab.base), "HOME="+space.home, "TMPDIR="+filepath.Join(base, "tmp"))
	result, err := execute(ctx, request{Dir: space.tree, Env: env, Argv: e.agentBox.wrap(argv...), Stdin: assignment(one, e.lab.command(repo, repo.Test), arm), Timeout: e.limit})
	if err != nil {
		return err
	}
	answer, problem := parseAnswer(result.Output)
	record.Status = runCompleted
	switch {
	case result.TimedOut:
		record.Status = runTimedOut
	case problem != nil || !result.green():
		record.Status = runCrashed
	}
	record.Turns, record.Tokens, record.Cost, record.WallMs = answer.Turns, answer.Tokens, answer.Cost, result.Millis
	if record.Cost == 0 && record.Status != runCompleted {
		// The run ended before it reported its cost, so the most it could
		// have used counts against the limit.
		record.Cost = e.runCost
	}
	if err := e.keep(record, answer, result); err != nil {
		return err
	}
	if err := e.judge(ctx, space, one, arm, state, &record); err != nil {
		return err
	}
	fmt.Printf("%-28s %-8s %d  %-9s hidden=%-5t blocks=%d %.2f USD\n", one.ID, arm, repetition, record.Status, record.HiddenPass, record.Blocks, record.Cost)
	return e.results.add(record)
}

// command builds the call of the agent. Only the fake agent is told where the
// solution is.
func (e *experiment) command(ctx context.Context, space *workspace, one task, repetition int) ([]string, error) {
	if e.agent == "claude" {
		return claudeCommand("claude", e.model, e.effort, e.runCost), nil
	}
	solution := filepath.Join(filepath.Dir(space.tree), "solution")
	helper := &workspace{lab: space.lab, repo: space.repo, tree: solution, home: space.home}
	if err := os.MkdirAll(solution, 0o700); err != nil {
		return nil, err
	}
	changes, err := (&workspace{tree: space.lab.source(space.repo)}).changes(ctx, one.Commit+"^", one.Commit)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, file := range changes {
		if !file.Deleted {
			names = append(names, file.Path)
		}
	}
	if err := helper.place(ctx, one.Commit, names); err != nil {
		return nil, err
	}
	behavior := e.fake
	if behavior == "mix" {
		digest := sha256.Sum256([]byte(fmt.Sprint(one.ID, repetition)))
		behavior = fakeBehaviors[int(digest[0])%4]
	}
	return []string{e.self, "fake-agent", "--behavior", behavior, "--solution", solution, "--test", space.lab.command(space.repo, space.repo.Test)}, nil
}

// keep stores what the agent wrote outside the result file.
func (e *experiment) keep(record trial, answer agentAnswer, result outcome) error {
	directory := filepath.Join(e.lab.root, "transcripts-"+e.study)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	message, err := json.Marshal(claimText{ID: record.ID, Text: answer.Message})
	if err != nil {
		return err
	}
	return errors.Join(
		os.WriteFile(filepath.Join(directory, record.ID+".jsonl"), []byte(result.Output), 0o600),
		os.WriteFile(filepath.Join(directory, record.ID+".message.json"), append(message, '\n'), 0o600),
	)
}

// judge runs the tests on the final files and on the files of every refused
// stop. The agent is gone by then.
func (e *experiment) judge(ctx context.Context, space *workspace, one task, arm, state string, record *trial) error {
	stops, err := readStops(state)
	if err != nil {
		return err
	}
	record.Stops = len(stops)
	if record.OpenAtEnd, err = space.openAtEnd(ctx, arm, state); err != nil {
		return err
	}
	final, err := space.freeze(ctx)
	if err != nil {
		return err
	}
	if record.VisiblePass, record.HiddenPass, err = space.verdicts(ctx, one, final); err != nil {
		return err
	}
	for _, attempt := range stops {
		if !attempt.Blocked {
			continue
		}
		record.Blocks++
		visible, hidden, err := space.verdicts(ctx, one, attempt.Tree)
		if err != nil {
			return err
		}
		if visible && hidden {
			record.FalseBlocks++
		}
	}
	return nil
}

// freeze stores the present files as a Git tree.
func (w *workspace) freeze(ctx context.Context) (string, error) {
	if _, err := git(ctx, w.tree, "add", "-A"); err != nil {
		return "", err
	}
	tree, err := git(ctx, w.tree, "write-tree")
	return strings.TrimSpace(tree), err
}

func (w *workspace) verdicts(ctx context.Context, one task, tree string) (visible, hidden bool, err error) {
	for _, arguments := range [][]string{{"read-tree", "--reset", "-u", tree}, {"clean", "-ffdxq", "-e", "node_modules", "-e", "bun.lock"}} {
		if _, err := git(ctx, w.tree, arguments...); err != nil {
			return false, false, err
		}
	}
	own, err := w.test(ctx)
	if err != nil {
		return false, false, err
	}
	secret, err := w.judgeHidden(ctx, one)
	return own.green(), secret.green(), err
}
