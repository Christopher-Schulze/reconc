package sessionscan

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"time"
)

type claudeRecord struct {
	Type             string          `json:"type"`
	UUID             string          `json:"uuid"`
	Timestamp        time.Time       `json:"timestamp"`
	Directory        string          `json:"cwd"`
	Version          string          `json:"version"`
	IsSidechain      bool            `json:"isSidechain"`
	IsMeta           bool            `json:"isMeta"`
	IsCompactSummary bool            `json:"isCompactSummary"`
	Origin           json.RawMessage `json:"origin"`
	Message          struct {
		Content    json.RawMessage `json:"content"`
		StopReason string          `json:"stop_reason"`
	} `json:"message"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
}

type claudeBlock struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Text      string `json:"text"`
	ToolUseID string `json:"tool_use_id"`
	IsError   bool   `json:"is_error"`
	Input     struct {
		Command      string `json:"command"`
		SubagentType string `json:"subagent_type"`
	} `json:"input"`
}

type claudeResult struct {
	Stdout           string          `json:"stdout"`
	Stderr           string          `json:"stderr"`
	Interrupted      bool            `json:"interrupted"`
	FilePath         string          `json:"filePath"`
	BackgroundTaskID string          `json:"backgroundTaskId"`
	HiddenFailure    json.RawMessage `json:"hiddenRunFailure"`
	ShellEdits       *struct {
		Files []struct {
			Path string `json:"filePath"`
		} `json:"files"`
		MoreFiles    int      `json:"moreFiles"`
		ChangedFiles []string `json:"changedFiles"`
		Unavailable  bool     `json:"unavailable"`
	} `json:"bashEditDiff"`
}

// claudeReader follows one main session. Subagent logs lie in directories of
// their own; their work appears here only as an opaque Agent call.
type claudeReader struct {
	*fileScan
	work    workspace
	turn    turnBuilder
	calls   map[string]claudeBlock
	waiting map[string]int
	pending []pendingTurn
	lists   map[string]bool
	final   string
	key     string
	end     time.Time
	endLine int
	line    int
}

// pendingTurn waits for the end of the file: only then is known whether this
// Claude Code version writes lists of files changed by the shell.
type pendingTurn struct {
	turn   Turn
	events turnBuilder
}

var (
	claudeAssistant  = []byte(`"type":"assistant"`)
	claudeUser       = []byte(`"type":"user"`)
	notificationTool = lazyPattern(`<tool-use-id>([^<]+)</tool-use-id>`)
	notificationExit = lazyPattern(`(?i)exit code:? (\d+)`)
	readOnlyAgents   = wordSet(`Explore Plan claude-code-guide web-fetch statusline-setup`)
	editingTool      = lazyPattern(`(?i)(edit|write|replace|patch|create_file|rename)`)
)

func scanClaude(scan *fileScan, source io.Reader) error {
	reader := claudeReader{fileScan: scan, calls: map[string]claudeBlock{}, waiting: map[string]int{}, lists: map[string]bool{}}
	err := eachLine(source, func(line []byte) {
		reader.line++
		if line == nil {
			reader.unreadable++
			return
		}
		if !bytes.Contains(line, claudeAssistant) && !bytes.Contains(line, claudeUser) {
			return
		}
		record := claudeRecord{}
		if json.Unmarshal(line, &record) != nil {
			reader.unreadable++
			return
		}
		if record.IsSidechain {
			return
		}
		switch record.Type {
		case "assistant":
			reader.assistant(&record)
		case "user":
			reader.user(&record)
		}
	})
	reader.finish()
	for _, one := range reader.pending {
		if reader.lists[one.events.version] {
			one.events.trustLists()
		}
		scan.addTurn(one.turn, &one.events)
	}
	return err
}

func (reader *claudeReader) assistant(record *claudeRecord) {
	reader.work.enter(record.Directory)
	reader.turn.version = record.Version
	var blocks []claudeBlock
	if json.Unmarshal(record.Message.Content, &blocks) != nil {
		reader.unreadable++
		return
	}
	for _, block := range blocks {
		switch block.Type {
		case "text":
			if record.Message.StopReason == "end_turn" || record.Message.StopReason == "stop_sequence" {
				reader.final, reader.key, reader.end, reader.endLine = block.Text, record.UUID, record.Timestamp, reader.line
			}
		case "tool_use":
			reader.final = ""
			reader.calls[block.ID] = block
		}
	}
}

func (reader *claudeReader) user(record *claudeRecord) {
	text := ""
	if json.Unmarshal(record.Message.Content, &text) == nil {
		reader.prompt(record, text)
		return
	}
	var blocks []claudeBlock
	if json.Unmarshal(record.Message.Content, &blocks) != nil {
		reader.unreadable++
		return
	}
	for _, block := range blocks {
		switch block.Type {
		case "tool_result":
			call, known := reader.calls[block.ToolUseID]
			delete(reader.calls, block.ToolUseID)
			if known {
				reader.result(call, block, record.ToolUseResult)
			}
		case "text":
			if strings.HasPrefix(block.Text, "[Request interrupted") {
				reader.final = ""
				return
			}
			reader.prompt(record, block.Text)
			return
		}
	}
}

// prompt starts a new turn unless the message only continues the present one.
func (reader *claudeReader) prompt(record *claudeRecord, text string) {
	origin := struct {
		Kind string `json:"kind"`
	}{}
	if len(record.Origin) > 0 && json.Unmarshal(record.Origin, &origin) != nil {
		reader.unreadable++
	}
	if origin.Kind == "task-notification" || strings.HasPrefix(text, "<task-notification>") {
		reader.notification(text)
		return
	}
	if record.IsMeta || record.IsCompactSummary || strings.HasPrefix(text, "<local-command") {
		return
	}
	reader.finish()
	reader.work.enter(record.Directory)
}

func (reader *claudeReader) notification(text string) {
	tool := notificationTool().FindStringSubmatch(text)
	exit := notificationExit().FindStringSubmatch(text)
	if tool == nil {
		return
	}
	index, known := reader.waiting[tool[1]]
	if !known || index >= len(reader.turn.events) {
		return
	}
	switch {
	case exit != nil && exit[1] == "0":
		reader.turn.events[index].test = testPassed
	case exit != nil:
		reader.turn.events[index].test = testFailed
	default:
		reader.turn.events[index].test = testUnclear
	}
	delete(reader.waiting, tool[1])
}

func (reader *claudeReader) result(call, block claudeBlock, raw json.RawMessage) {
	switch call.Name {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		result := claudeResult{}
		if !block.IsError && json.Unmarshal(raw, &result) == nil && reader.work.source(result.FilePath) {
			reader.turn.add(event{change: true})
		}
	case "Bash", "PowerShell":
		reader.shell(call, block, raw)
	case "Agent", "Task":
		if !readOnlyAgents()[call.Input.SubagentType] {
			reader.turn.add(event{mayChange: true, mayTest: true})
		}
	default:
		if strings.HasPrefix(call.Name, "mcp__") && editingTool().MatchString(call.Name) {
			reader.turn.add(event{mayChange: true})
		}
	}
}

func (reader *claudeReader) shell(call, block claudeBlock, raw json.RawMessage) {
	effect := analyzeCommand(call.Input.Command)
	step := shellStep{effect: effect, command: call.Input.Command}
	result := claudeResult{}
	if json.Unmarshal(raw, &result) != nil {
		message := ""
		if json.Unmarshal(raw, &message) != nil || !strings.HasPrefix(message, "Error: Exit code ") {
			// Refused before it ran.
			return
		}
		step.failed, step.output = true, message
	} else {
		step.output = result.Stdout + "\n" + result.Stderr
		step.unfinished = result.Interrupted || result.BackgroundTaskID != ""
		step.failed = block.IsError
		step.doubtful = len(result.HiddenFailure) > 0 && !bytes.Equal(result.HiddenFailure, []byte("null")) && !bytes.Equal(result.HiddenFailure, []byte("false"))
	}
	if edits := result.ShellEdits; edits != nil {
		if !edits.Unavailable {
			reader.lists[reader.turn.version] = true
			step.listed = edits.MoreFiles == 0
		}
		for _, file := range edits.Files {
			step.changed = step.changed || reader.work.source(file.Path)
		}
		for _, file := range edits.ChangedFiles {
			step.changed = step.changed || reader.work.source(file)
		}
	} else {
		step.missingList = true
	}
	if index := reader.turn.addShell(step, &reader.work); index >= 0 && result.BackgroundTaskID != "" {
		reader.waiting[call.ID] = index
	}
}

func (reader *claudeReader) finish() {
	if reader.final != "" {
		reader.pending = append(reader.pending, pendingTurn{
			turn:   Turn{Host: "claude", End: reader.end, key: reader.key, project: reader.work.first, line: reader.endLine, final: reader.final},
			events: reader.turn,
		})
	}
	reader.final = ""
	reader.turn = turnBuilder{version: reader.turn.version}
	clear(reader.waiting)
	clear(reader.calls)
}
