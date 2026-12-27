//go:build !windows

package challengerun

import (
	"encoding/json"
	"testing"
	"time"

	"reconc.dev/reconc/internal/challenge"
)

func TestReceiptQuestionsStaySeparate(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second Options
	}{
		{"explicit then automatic", Options{Base: "HEAD"}, Options{}},
		{"automatic then explicit", Options{}, Options{Base: "HEAD"}},
		{"automatic then custom", Options{}, Options{Build: "sh -n total.sh"}},
		{"custom then automatic", Options{Build: "sh -n total.sh"}, Options{}},
		{"different build", Options{Build: "sh -n total.sh"}, Options{Build: "sh -n test.sh"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "sh test.sh", files{"total.sh": "echo 1\n", "test.sh": "test $(sh total.sh) = 2\n"})
			p.write(files{"total.sh": "echo 2\n"})
			p.prove()
			a := p.challenge(tc.first)
			b := p.challenge(tc.second)
			if a.Reused || b.Reused || a.Filename() == b.Filename() || a.Result != challenge.Supported || b.Result != challenge.Supported {
				t.Fatalf("crossed questions: %s %s reused=%v", a.Result, b.Result, b.Reused)
			}
			for _, q := range []Options{tc.first, tc.second} {
				if !p.challenge(q).Reused {
					t.Fatal("second answer displaced the first")
				}
				q.Refresh = true
				if p.challenge(q).Reused {
					t.Fatal("ignored refresh")
				}
			}
		})
	}
}

func TestBuildOriginAndLegacyQuestions(t *testing.T) {
	p := newProject(t, "pytest", files{"price.py": "price = 2\n"})
	p.write(files{"price.py": "price = 3\n"})
	subjects, err := resolve(t.Context(), Options{Repo: p.root})
	if err != nil || len(subjects) != 1 {
		t.Fatalf("subjects: %d %v", len(subjects), err)
	}
	s := subjects[0]
	auto, derived := s.question(p.command, Options{})
	custom, explicit := s.question(p.command, Options{Build: auto.BuildCheck})
	if auto.BuildCheck != "pytest --collect-only -q" || auto.BuildCheck != custom.BuildCheck ||
		auto.Filename() == custom.Filename() || len(auto.BuildFailureCodes) != 1 || len(custom.BuildFailureCodes) != 1 ||
		auto.BuildFailureCodes[0] != 2 || custom.BuildFailureCodes[0] != 0 || derived[0].fails(1) || !explicit[0].fails(1) ||
		custom.AnswersSince(auto.Base, auto.State.Head) || !auto.AnswersSince("", auto.State.Head) {
		t.Fatalf("automatic and explicit collection: %+v %+v", auto, custom)
	}
	if detailed, _ := s.question(p.command, Options{Detail: true}); detailed.Filename() == auto.Filename() {
		t.Fatal("lost requested depth")
	}
	now := time.Now().UTC()
	auto.StartedAt, auto.CompletedAt = now, now
	auto.Result, auto.Canary = challenge.Supported, challenge.CanaryNotRun
	auto.Procedure, auto.BuildFailureCodes = 0, nil
	legacy, err := auto.Seal()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	read, err := challenge.DecodeReceipt(data, legacy.Filename(), now, time.Hour)
	if err != nil || read.AnswersSince(auto.Base, auto.State.Head) {
		t.Fatalf("legacy receipt: %+v %v", read, err)
	}
}
