package sessionscan

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"time"
)

type codexRecord struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Payload   struct {
		Type      string          `json:"type"`
		TurnID    string          `json:"turn_id"`
		Last      string          `json:"last_agent_message"`
		Directory string          `json:"cwd"`
		Thread    string          `json:"thread_source"`
		Name      string          `json:"name"`
		CallID    string          `json:"call_id"`
		Arguments string          `json:"arguments"`
		Input     string          `json:"input"`
		Output    json.RawMessage `json:"output"`
		Item      struct {
			Type      string                     `json:"type"`
			Status    string                     `json:"status"`
			Command   []string                   `json:"command"`
			Directory string                     `json:"cwd"`
			ExitCode  *int                       `json:"exit_code"`
			Output    string                     `json:"aggregated_output"`
			Changes   map[string]json.RawMessage `json:"changes"`
			Tool      string                     `json:"tool"`
		} `json:"item"`
	} `json:"payload"`
}

// codexReader follows one session. Newer versions log every finished command
// as an item; older ones only the call of the model and the text it got back.
// Both are collected, and a turn uses the items if it has any.
type codexReader struct {
	*fileScan
	work     workspace
	items    turnBuilder
	calls    turnBuilder
	hasItems bool
	open     map[string]string
	skip     bool
	line     int
}

var (
	codexExit    = lazyPattern(`Process exited with code (\d+)`)
	codexRunning = []byte("Process running with session ID")
	codexWanted  = [][]byte{
		[]byte(`"item_completed"`), []byte(`"task_started"`), []byte(`"task_complete"`), []byte(`"turn_aborted"`),
		[]byte(`"session_meta"`), []byte(`"turn_context"`), []byte(`"function_call`), []byte(`"custom_tool_call`),
	}
	// codexSkipped are frequent items that say nothing about files or tests.
	codexSkipped = [][]byte{[]byte(`"type":"Reasoning"`), []byte(`"type":"ImageView"`), []byte(`"type":"AgentMessage"`)}
)

func scanCodex(scan *fileScan, source io.Reader) error {
	reader := codexReader{fileScan: scan, open: map[string]string{}}
	return eachLine(source, func(line []byte) {
		reader.line++
		if line == nil {
			reader.unreadable++
			return
		}
		head := line[:min(len(line), 400)]
		contains := func(part []byte) bool { return bytes.Contains(head, part) }
		wanted := false
		for _, part := range codexWanted {
			wanted = wanted || contains(part)
		}
		for _, part := range codexSkipped {
			wanted = wanted && !contains(part)
		}
		if reader.skip || !wanted {
			return
		}
		record := codexRecord{}
		if json.Unmarshal(line, &record) != nil {
			reader.unreadable++
			return
		}
		reader.record(&record)
	})
}

func (reader *codexReader) record(record *codexRecord) {
	payload := &record.Payload
	switch record.Type {
	case "session_meta":
		reader.skip = payload.Thread != "" && payload.Thread != "user"
		reader.work.enter(payload.Directory)
	case "turn_context":
		reader.work.enter(payload.Directory)
	case "response_item":
		reader.call(record)
	case "event_msg":
		switch payload.Type {
		case "task_started", "turn_aborted":
			reader.reset()
		case "item_completed":
			reader.item(record)
		case "task_complete":
			events := &reader.calls
			if reader.hasItems {
				events = &reader.items
			}
			if payload.Last != "" {
				reader.addTurn(Turn{Host: "codex", End: record.Timestamp, key: payload.TurnID, project: reader.work.first, line: reader.line, final: payload.Last}, events)
			}
			reader.reset()
		}
	}
}

func (reader *codexReader) reset() {
	reader.items, reader.calls, reader.hasItems = turnBuilder{}, turnBuilder{}, false
	clear(reader.open)
}

func (reader *codexReader) item(record *codexRecord) {
	item := &record.Payload.Item
	switch item.Type {
	case "CommandExecution":
		reader.hasItems = true
		command := strings.Join(item.Command, " ")
		if len(item.Command) == 3 && strings.HasPrefix(item.Command[1], "-") {
			command = item.Command[2]
		}
		step := shellStep{effect: analyzeCommand(command), command: command, output: item.Output, missingList: true, unfinished: item.ExitCode == nil}
		step.failed = item.ExitCode != nil && *item.ExitCode != 0
		work := workspace{first: reader.work.first, current: item.Directory}
		if work.current == "" {
			work.current = reader.work.current
		}
		reader.items.addShell(step, &work)
	case "FileChange":
		if item.Status != "" && item.Status != "completed" {
			return
		}
		for file := range item.Changes {
			if reader.work.source(file) {
				reader.items.add(event{change: true})
				reader.calls.add(event{change: true})
				return
			}
		}
	case "McpToolCall":
		if editingTool().MatchString(item.Tool) {
			reader.items.add(event{mayChange: true})
			reader.calls.add(event{mayChange: true})
		}
	}
}

func (reader *codexReader) call(record *codexRecord) {
	payload := &record.Payload
	switch payload.Type {
	case "function_call":
		if payload.Name != "exec_command" && payload.Name != "shell_command" {
			return
		}
		arguments := struct {
			Command string `json:"cmd"`
			Older   string `json:"command"`
		}{}
		if json.Unmarshal([]byte(payload.Arguments), &arguments) != nil {
			reader.unreadable++
			return
		}
		reader.open[payload.CallID] = arguments.Command + arguments.Older
	case "custom_tool_call":
		// A script of the model can start commands of its own.
		if payload.Name == "exec" && (strings.Contains(payload.Input, "exec_command") || strings.Contains(payload.Input, "write_stdin")) {
			reader.calls.add(event{mayChange: true, mayTest: true})
		}
	case "function_call_output":
		command, known := reader.open[payload.CallID]
		if !known {
			return
		}
		delete(reader.open, payload.CallID)
		step := shellStep{effect: analyzeCommand(command), command: command, missingList: true, unfinished: bytes.Contains(payload.Output, codexRunning)}
		if json.Unmarshal(payload.Output, &step.output) != nil {
			step.doubtful = true
		}
		exit := codexExit().FindStringSubmatch(step.output)
		step.failed = exit != nil && exit[1] != "0"
		step.doubtful = step.doubtful || exit == nil
		reader.calls.addShell(step, &reader.work)
	}
}
