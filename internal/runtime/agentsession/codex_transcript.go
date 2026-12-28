package agentsession

import (
	"bytes"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Read only the host's structured completion. Shell output, including text
// that looks like a completion, never participates in this decision.
func codexTranscriptExit(p *HookPayload) (int, string) {
	const unavailable = "session log unavailable"
	deadline := time.Now().Add(200 * time.Millisecond)
	path, _ := p.Raw["transcript_path"].(string)
	cwd, _ := p.Raw["cwd"].(string)
	if !filepath.IsAbs(path) || !filepath.IsAbs(cwd) || p.ToolUseID == "" || p.Command() == "" {
		return 0, "missing session log or command identity"
	}
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return 0, unavailable
		}
		home = filepath.Join(user, ".codex")
	}
	sessions := filepath.Join(home, "sessions")
	rel, err := filepath.Rel(sessions, path)
	if err != nil || !filepath.IsLocal(rel) {
		// Codex may name its home by the real path.
		if home, err = filepath.EvalSymlinks(home); err != nil {
			return 0, unavailable
		}
		sessions = filepath.Join(home, "sessions")
		if rel, err = filepath.Rel(sessions, path); err != nil || !filepath.IsLocal(rel) {
			return 0, "log outside Codex sessions"
		}
	}
	info, err := os.Lstat(sessions)
	if err != nil || !info.IsDir() {
		return 0, unavailable
	}
	root, err := os.OpenRoot(sessions)
	if err != nil {
		return 0, unavailable
	}
	defer root.Close()
	info, err = root.Stat(rel)
	if err != nil || !info.Mode().IsRegular() {
		return 0, unavailable
	}
	f, err := root.Open(rel)
	if err != nil {
		return 0, unavailable
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return 0, unavailable
	}
	const limit = 4 << 20
	offset := max(0, info.Size()-limit)
	// Records that arrive during the wait lie behind the present end.
	reader := io.NewSectionReader(f, offset, 2*limit)
	data := make([]byte, info.Size()-offset)
	if _, err := io.ReadFull(reader, data); err != nil {
		return 0, unavailable
	}
	if offset > 0 {
		_, data, _ = bytes.Cut(data, []byte{'\n'})
	}
	// Keep an incomplete last line across polls. Never reread the tail.
	for {
		end := bytes.LastIndexByte(data, '\n') + 1
		if code, reason, found := codexCompletion(data[:end], p, cwd); found {
			return code, reason
		}
		data = data[end:]
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return 0, "no matching completed command in log tail"
		}
		time.Sleep(min(20*time.Millisecond, remaining))
		more, err := io.ReadAll(reader)
		if err != nil {
			return 0, unavailable
		}
		if len(more) > 0 {
			data = append(data, more...)
		}
	}
}

func codexCompletion(data []byte, p *HookPayload, cwd string) (int, string, bool) {
	var code int
	found := false
	for line := range bytes.Lines(data) {
		if !bytes.Contains(line, []byte("item_completed")) {
			continue
		}
		var event struct {
			Type    string `json:"type"`
			Payload struct {
				Type  string `json:"type"`
				Turn  string `json:"turn_id"`
				Start int64  `json:"started_at_ms"`
				End   int64  `json:"completed_at_ms"`
				Item  struct {
					Type    string   `json:"type"`
					ID      string   `json:"id"`
					Status  string   `json:"status"`
					Command []string `json:"command"`
					CWD     string   `json:"cwd"`
					Exit    *int     `json:"exit_code"`
				} `json:"item"`
			} `json:"payload"`
		}
		err := json.Unmarshal(line, &event)
		e := event.Payload
		item := e.Item
		if event.Type != "event_msg" || e.Type != "item_completed" || item.ID != p.ToolUseID {
			continue
		}
		if found {
			return 0, "duplicate command completion", true
		}
		turn, _ := p.Raw["turn_id"].(string)
		command, _ := p.ToolInput["command"].(string)
		if command == "" {
			command, _ = p.ToolInput["cmd"].(string)
		}
		if err != nil || item.Type != "CommandExecution" || item.Exit == nil || e.Start <= 0 || e.End < e.Start ||
			(turn != "" && turn != e.Turn) || len(item.Command) == 0 || command == "" || item.Command[len(item.Command)-1] != command ||
			!codexDirectoryMatches(item.CWD, filepath.Clean(reportedDirectory(p))) {
			return 0, "inconsistent command identity or result", true
		}
		code = *item.Exit
		if code == 0 && item.Status != "completed" || code != 0 && item.Status != "failed" {
			return 0, "exit code disagrees with status", true
		}
		found = true
	}
	return code, "", found
}

func codexDirectoryMatches(raw, cwd string) bool {
	if raw == cwd {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "file" || u.Host != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	path := filepath.ToSlash(cwd)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return u.Path == path
}
