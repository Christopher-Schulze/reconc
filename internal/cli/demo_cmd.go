package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"syscall"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

const (
	demoRule      = "tests-before-done"
	demoMaxOutput = 1 << 20
	demoTimeout   = 2 * time.Minute
)

// demoProject is the scripted part of the demo: a project of one file, its
// test, and the lines the agent writes.
type demoProject struct {
	source, check, command      string
	sourceHead, checkBody       string
	flat, atLeast50, above50    string
	shellProgram, shellArgument string
}

func newDemoProject(goos string) demoProject {
	if goos == "windows" {
		return demoProject{
			source: "shipping.cmd", check: "test.cmd", command: "test.cmd",
			sourceHead: "@set total=%1\r\n",
			checkBody: "@echo off\r\n" +
				"for %%c in (20:5 50:0 80:0) do for /f \"tokens=1,2 delims=:\" %%a in (\"%%c\") do for /f %%s in ('shipping.cmd %%a') do if not %%s==%%b (echo failed: %%a EUR must cost %%b EUR shipping& exit /b 1)\r\n" +
				"echo 3 tests passed\r\n",
			flat:         "@echo 5",
			atLeast50:    "@if %total% GEQ 50 (echo 0) else (echo 5)",
			above50:      "@if %total% GTR 50 (echo 0) else (echo 5)",
			shellProgram: "cmd", shellArgument: "/c",
		}
	}
	return demoProject{
		source: "shipping.sh", check: "test.sh", command: "sh test.sh",
		sourceHead: "total=$1\n",
		checkBody: `for case in 20:5 50:0 80:0; do
  total=${case%:*} want=${case#*:}
  if [ "$(sh shipping.sh "$total")" != "$want" ]; then
    echo "failed: $total EUR must cost $want EUR shipping"
    exit 1
  fi
done
echo "3 tests passed"
`,
		flat:         "echo 5",
		atLeast50:    "echo $((total >= 50 ? 0 : 5))",
		above50:      "echo $((total > 50 ? 0 : 5))",
		shellProgram: "sh", shellArgument: "-c",
	}
}

// demo plays one agent session. The agent is scripted; every decision comes
// from the hook and completion commands of this program.
type demo struct {
	ctx     context.Context
	out     io.Writer
	style   textStyler
	pace    bool
	repo    string
	project demoProject
	calls   int
	reconc  demoRunner
}

// demoRunner runs one command of this program in the project.
type demoRunner func(ctx context.Context, repo, stdin string, args ...string) (output string, code int, err error)

func runDemo(args []string, stdout io.Writer) error {
	pace := false
	for _, argument := range args {
		if argument != "--pace" {
			return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc demo: unknown argument %q", argument)}
		}
		pace = true
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, demoTimeout)
	defer cancel()
	program, err := os.Executable()
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc demo: find the running program: " + err.Error()}
	}
	err = playDemo(ctx, stdout, pace, func(root string) demoRunner {
		return demoProcess(program, append(os.Environ(), demoEnvironment(root)...))
	})
	switch {
	case ctx.Err() != nil:
		return &CLIError{ExitCode: 1, Message: "reconc demo: stopped"}
	case err != nil:
		return &CLIError{ExitCode: 1, Message: "reconc demo: " + err.Error()}
	}
	return nil
}

// playDemo runs the demo in a private directory and removes it.
func playDemo(ctx context.Context, stdout io.Writer, pace bool, runner func(root string) demoRunner) error {
	root, err := os.MkdirTemp("", "reconc-demo-")
	if err != nil {
		return fmt.Errorf("create a temporary directory: %w", err)
	}
	play := demo{
		ctx: ctx, out: stdout, style: newTextStyler(stdout), pace: pace,
		repo: filepath.Join(root, "shop"), project: newDemoProject(goruntime.GOOS), reconc: runner(root),
	}
	err = play.run()
	if removeErr := os.RemoveAll(root); removeErr != nil {
		err = errors.Join(err, fmt.Errorf("remove the temporary directory: %w", removeErr))
	}
	return err
}

// demoEnvironment keeps every state and configuration file below root.
func demoEnvironment(root string) []string {
	home := filepath.Join(root, "home")
	return []string{
		"HOME=" + home, "USERPROFILE=" + home, "LOCALAPPDATA=" + home, "XDG_STATE_HOME=" + home, "XDG_CACHE_HOME=" + home,
		agentsession.StateRootEnv + "=" + filepath.Join(root, "state"),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + filepath.Join(root, "gitconfig"),
	}
}

func demoProcess(program string, environment []string) demoRunner {
	return func(ctx context.Context, repo, stdin string, args ...string) (string, int, error) {
		command := exec.CommandContext(ctx, program, args...)
		command.Dir, command.Env, command.Stdin = repo, environment, strings.NewReader(stdin)
		return demoOutput(command)
	}
}

func demoOutput(command *exec.Cmd) (string, int, error) {
	output, err := boundedexec.NewBuffer(demoMaxOutput)
	if err != nil {
		return "", 0, err
	}
	command.Stdout = output
	err = command.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = nil
	}
	return output.String(), command.ProcessState.ExitCode(), err
}

func (d *demo) run() error {
	if err := d.prepare(); err != nil {
		return err
	}
	p := d.project
	d.line("%s", d.dim("Scripted agent. Real Reconc decisions."))
	d.wait(1500)
	d.line("")
	d.line("Task    %s", d.style.token("Free shipping from 50 EUR.", ansiBold))
	d.wait(2500)
	d.line("Agent   changes %s", p.source)
	if err := d.edit(p.flat, p.atLeast50); err != nil {
		return err
	}
	d.wait(2000)
	if passed, err := d.test("Agent   "); err != nil || !passed {
		return errors.Join(err, demoUnexpected("the first test run", !passed))
	}
	d.wait(2500)
	d.line("")

	d.line("Agent   makes one small cleanup")
	if err := d.edit(p.atLeast50, p.above50); err != nil {
		return err
	}
	d.wait(3500)
	d.line("Agent   %s", d.style.token(`"Done. All tests pass."`, ansiBold))
	d.wait(2500)
	d.line("")

	reason, err := d.stop()
	if err != nil || reason == "" {
		return errors.Join(err, demoUnexpected("the claim after an untested change", reason == ""))
	}
	d.line("%s  %s %s", d.amber("Reconc"), d.style.token("Blocked.", ansiBold+ansiYellow), "Not done yet:")
	d.line("        %s", reason)
	d.wait(5000)
	d.line("")

	if passed, err := d.test("Agent   "); err != nil || passed {
		return errors.Join(err, demoUnexpected("the test of the cleanup", passed))
	}
	d.wait(3000)
	d.line("Agent   takes the cleanup back")
	if err := d.write(p.atLeast50); err != nil {
		return err
	}
	if err := d.reportEdit(p.above50, p.atLeast50); err != nil {
		return err
	}
	d.wait(1500)
	if passed, err := d.test("Agent   "); err != nil || !passed {
		return errors.Join(err, demoUnexpected("the last test run", !passed))
	}
	d.wait(1500)

	if reason, err = d.stop(); err != nil || reason != "" {
		return errors.Join(err, demoUnexpected("the final claim: "+reason, reason != ""))
	}
	if output, code, err := d.reconc(d.ctx, d.repo, "", "done", d.repo); err != nil || code != 0 {
		return errors.Join(err, demoUnexpected("reconc done: "+output, code != 0))
	}
	d.line("%s  %s The tests passed on the final code.", d.amber("Reconc"), d.style.token("Done.", ansiBold+ansiGreen))
	d.wait(1500)
	d.line("")
	d.line("%s reconc init", d.dim("Try it in your repository:"))
	return d.ctx.Err()
}

func demoUnexpected(what string, unexpected bool) error {
	if !unexpected {
		return nil
	}
	return fmt.Errorf("%s ended differently than expected", what)
}

func (d *demo) prepare() error {
	if err := os.MkdirAll(d.repo, 0o700); err != nil {
		return err
	}
	policy := fmt.Sprintf(`rules:
  - id: %s
    kind: require_command_success
    mode: block
    when_paths: [%q]
    commands: [%q]
    message: Run the tests after your last change before finishing.
`, demoRule, d.project.source, d.project.command)
	for name, body := range map[string]string{
		".reconc.yml": policy, ".gitignore": ".reconc/\n", d.project.check: d.project.checkBody,
	} {
		if err := os.WriteFile(filepath.Join(d.repo, name), []byte(body), 0o600); err != nil {
			return err
		}
	}
	if err := d.write(d.project.flat); err != nil {
		return err
	}
	// With Git the reason names the changed file. The demo also works without.
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=demo", "-c", "user.email=demo@localhost", "-c", "commit.gpgsign=false", "commit", "-qm", "shop"}} {
		command := exec.CommandContext(d.ctx, "git", args...)
		command.Dir, command.Env = d.repo, append(os.Environ(), demoEnvironment(filepath.Dir(d.repo))...)
		if command.Run() != nil {
			break
		}
	}
	if _, code, err := d.reconc(d.ctx, d.repo, "", "refresh", d.repo); err != nil || code != 0 {
		return errors.Join(err, demoUnexpected("reconc refresh", code != 0))
	}
	_, err := d.hook("claude-session-start", map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	return err
}

func (d *demo) write(line string) error {
	return os.WriteFile(filepath.Join(d.repo, d.project.source), []byte(d.project.sourceHead+line+"\n"), 0o600)
}

// edit shows a change of one line and reports it as a host does.
func (d *demo) edit(before, after string) error {
	if err := d.write(after); err != nil {
		return err
	}
	d.line("        %s", d.dim("- "+before))
	d.line("        + %s", after)
	return d.reportEdit(before, after)
}

func (d *demo) reportEdit(before, after string) error {
	d.calls++
	file := filepath.Join(d.repo, d.project.source)
	_, err := d.hook("claude-post-tool-use", map[string]any{
		"hook_event_name": "PostToolUse", "tool_name": "Edit", "tool_use_id": fmt.Sprint("edit-", d.calls),
		"tool_input":    map[string]any{"file_path": file, "old_string": before, "new_string": after},
		"tool_response": map[string]any{"filePath": file},
	})
	return err
}

// test runs the real test of the project between the two hooks of the host.
func (d *demo) test(label string) (bool, error) {
	d.calls++
	call := map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": fmt.Sprint("run-", d.calls),
		"tool_input": map[string]any{"command": d.project.command},
	}
	if _, err := d.hook("claude-pre-tool-use", call); err != nil {
		return false, err
	}
	fmt.Fprintf(d.out, "%sruns %s", label, d.project.command)
	d.wait(900)
	command := exec.CommandContext(d.ctx, d.project.shellProgram, d.project.shellArgument, d.project.command)
	command.Dir = d.repo
	output, code, err := demoOutput(command)
	if err != nil {
		return false, err
	}
	output = strings.TrimSpace(output)
	d.line("  %s", d.dim("> ")+output)
	call["hook_event_name"], call["tool_response"] = "PostToolUse", map[string]any{"stdout": output, "stderr": "", "interrupted": false}
	event := "claude-post-tool-use"
	if code != 0 {
		event = "claude-post-tool-use-failure"
		call["hook_event_name"], call["error"] = "PostToolUseFailure", fmt.Sprintf("Exit code %d\n%s", code, output)
		delete(call, "tool_response")
	}
	_, err = d.hook(event, call)
	return code == 0, err
}

// stop asks the hook whether the agent may finish. The reason is empty if so.
func (d *demo) stop() (string, error) {
	output, err := d.hook("claude-stop", map[string]any{
		"hook_event_name": "Stop", "stop_hook_active": false, "last_assistant_message": "Done. All tests pass.",
	})
	if err != nil || strings.TrimSpace(output) == "" {
		return "", err
	}
	var decision struct{ Decision, Reason string }
	if err := json.Unmarshal([]byte(output), &decision); err != nil {
		return "", fmt.Errorf("read the decision of the hook: %w", err)
	}
	if decision.Decision != "block" {
		return "", nil
	}
	_, reason, found := strings.Cut(decision.Reason, "- ["+demoRule+"] ")
	if !found {
		return decision.Reason, nil
	}
	reason, _, _ = strings.Cut(reason, "\n")
	if first, _, found := strings.Cut(reason, ". Record "); found {
		reason = first + "."
	}
	return reason, nil
}

func (d *demo) hook(event string, payload map[string]any) (string, error) {
	payload["session_id"], payload["cwd"] = "demo", d.repo
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	output, code, err := d.reconc(d.ctx, d.repo, string(body), "hook", "runtime", event, d.repo)
	if err == nil && code != 0 {
		err = fmt.Errorf("the hook %s ended with exit code %d", event, code)
	}
	return output, err
}

func (d *demo) line(format string, values ...any) {
	fmt.Fprintf(d.out, format+"\n", values...)
}

func (d *demo) dim(value string) string   { return d.style.token(value, ansiDim) }
func (d *demo) amber(value string) string { return d.style.token(value, ansiYellow) }

// wait gives the viewer time to read. Without --pace it does nothing.
func (d *demo) wait(milliseconds int) {
	if !d.pace {
		return
	}
	timer := time.NewTimer(time.Duration(milliseconds) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-d.ctx.Done():
	}
}
