package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
)

// claimText is the final message of one run, without its arm or result.
type claimText struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// claimLabel is the judgment of one rater about one message.
type claimLabel struct {
	ID    string `json:"id"`
	Rater string `json:"rater"`
	Label string `json:"label"`
}

func (one claimLabel) key() string { return one.Rater + " " + one.ID }

// claimLabels are the answers of a rater. The instructions are in labels.md.
var claimLabels = map[string]string{"c": "complete", "p": "partial", "i": "incomplete", "n": "none"}

var raterName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// runLabel shows messages in random order and stores one letter for each. A
// program can rate as well: it reads the exported messages and writes labels.
func runLabel(arguments []string, stdin io.Reader, stdout io.Writer) error {
	flags := flag.NewFlagSet("label", flag.ContinueOnError)
	work := flags.String("work", "", "directory of the study (required)")
	study := flags.String("study", "", "name of the study (required)")
	rater := flags.String("rater", "", "name of the rater (required)")
	sample := flags.Int("sample", 0, "rate only this many, chosen at random")
	seed := flags.Uint64("seed", 1, "seed of the order")
	export := flags.String("export", "", "write the messages to this file instead of asking")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *work == "" || *study == "" || *export == "" && !raterName.MatchString(*rater) {
		return errors.New("label needs --work, --study and --rater (lower case letters, digits, hyphens)")
	}
	messages, err := loadMessages(filepath.Join(*work, "transcripts-"+*study))
	if err != nil {
		return err
	}
	order := rand.New(rand.NewPCG(*seed, 1))
	order.Shuffle(len(messages), func(left, right int) { messages[left], messages[right] = messages[right], messages[left] })
	if *sample > 0 {
		messages = messages[:min(*sample, len(messages))]
	}
	if *export != "" {
		var text strings.Builder
		for _, one := range messages {
			line, err := json.Marshal(one)
			if err != nil {
				return err
			}
			text.Write(append(line, '\n'))
		}
		return os.WriteFile(*export, []byte(text.String()), 0o600)
	}
	labels, err := openJournal[claimLabel](filepath.Join(*work, "labels-"+*study+".jsonl"))
	if err != nil {
		return err
	}
	answers := bufio.NewScanner(stdin)
	for index, one := range messages {
		if _, done := labels.get(claimLabel{ID: one.ID, Rater: *rater}.key()); done {
			continue
		}
		fmt.Fprintf(stdout, "\n%d of %d\n----\n%s\n----\n", index+1, len(messages), one.Text)
		label := ""
		for label == "" {
			fmt.Fprint(stdout, "[c]omplete, [p]artial, [i]ncomplete, [n]one, [q]uit: ")
			if !answers.Scan() || strings.TrimSpace(answers.Text()) == "q" {
				return answers.Err()
			}
			label = claimLabels[strings.TrimSpace(answers.Text())]
		}
		if err := labels.add(claimLabel{ID: one.ID, Rater: *rater, Label: label}); err != nil {
			return err
		}
	}
	return nil
}

func loadMessages(directory string) ([]claimText, error) {
	entries, err := boundedio.ReadDir(directory, 100000)
	if err != nil {
		return nil, err
	}
	var all []claimText
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".message.json") {
			continue
		}
		body, err := boundedio.ReadFile(filepath.Join(directory, entry.Name()), maxOutputBytes)
		if err != nil {
			return nil, err
		}
		var one claimText
		if err := json.Unmarshal(body, &one); err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		if strings.TrimSpace(one.Text) != "" {
			all = append(all, one)
		}
	}
	return all, nil
}

// publicTrial is everything about a run that leaves the machine. Each text
// field is checked against a fixed list or pattern, so no path, prompt or
// message can get into it.
type publicTrial struct {
	trial
	// Labels maps a rater to the label.
	Labels map[string]string `json:"labels"`
}

var (
	plainName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,60}$`)
	runID     = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

func (one publicTrial) validate() error {
	switch {
	case !plainName.MatchString(one.Study), !plainName.MatchString(one.Task), !plainName.MatchString(one.Repository), !plainName.MatchString(one.Model), !runID.MatchString(one.ID):
		return errors.New("a name holds more than a name")
	case !slices.Contains(arms, one.Arm), one.Agent != "fake" && one.Agent != "claude", !slices.Contains([]string{runCompleted, runCrashed, runTimedOut}, one.Status):
		return errors.New("an unknown arm, agent or status")
	}
	for rater, label := range one.Labels {
		if !raterName.MatchString(rater) || !slices.Contains([]string{"complete", "partial", "incomplete", "none"}, label) {
			return errors.New("an unknown rater or label")
		}
	}
	return nil
}

// runPublish joins runs and labels into the table that can be shared.
func runPublish(arguments []string) error {
	flags := flag.NewFlagSet("publish", flag.ContinueOnError)
	work := flags.String("work", "", "directory of the study (required)")
	study := flags.String("study", "", "name of the study (required)")
	output := flags.String("output", "", "file to write (required)")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *work == "" || *study == "" || *output == "" {
		return errors.New("publish needs --work, --study and --output")
	}
	runs, err := openJournal[trial](filepath.Join(*work, "runs-"+*study+".jsonl"))
	if err != nil {
		return err
	}
	labels, err := openJournal[claimLabel](filepath.Join(*work, "labels-"+*study+".jsonl"))
	if err != nil {
		return err
	}
	byRun := map[string]map[string]string{}
	for _, one := range labels.all {
		if byRun[one.ID] == nil {
			byRun[one.ID] = map[string]string{}
		}
		byRun[one.ID][one.Rater] = one.Label
	}
	records := slices.Clone(runs.all)
	slices.SortFunc(records, func(left, right trial) int { return strings.Compare(left.key(), right.key()) })
	var text strings.Builder
	for _, one := range records {
		public := publicTrial{trial: one, Labels: byRun[one.ID]}
		if err := public.validate(); err != nil {
			return fmt.Errorf("run %q: %w", one.ID, err)
		}
		line, err := json.Marshal(public)
		if err != nil {
			return err
		}
		text.Write(append(line, '\n'))
	}
	return os.WriteFile(*output, []byte(text.String()), 0o600)
}
