//go:build !windows

package challengerun

import (
	"testing"

	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/testresult"
)

func TestFailureComparison(t *testing.T) {
	p := newProject(t, "go test ./...", files{
		"go.mod":  "module example.test/replay\n\ngo 1.27\n",
		"shop.go": "package shop\nfunc Cost() int {return 95}\n",
		"shop_test.go": `package shop
import "testing"
func TestOld(t *testing.T){ t.Fatal("wrong 1") }
func TestChanged(t *testing.T){ t.Fatalf("got %d, want 90",Cost()) }
func TestEnters(t *testing.T){ Cost(); t.Error("same") }
func TestRegression(t *testing.T){ if Cost()!=95{t.Error("wrong")} }
`,
	})
	p.write(files{"shop.go": "package shop\nfunc Cost() int {return 85}\n"})
	before := p.sh("git status --porcelain")
	report, err := Failures(t.Context(), FailureOptions{Repo: p.root, Base: "HEAD", Command: p.command})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Tests) != 4 || report.Clear() || len(report.Gaps) > 0 {
		t.Fatalf("%+v", report)
	}
	for _, tc := range []struct {
		id     string
		match  testresult.Match
		entry  string
		before testresult.State
	}{
		{"TestOld", testresult.Same, "not_seen", testresult.Failed},
		{"TestEnters", testresult.Same, "entered", testresult.Failed},
		{"TestRegression", testresult.CannotTell, "entered", testresult.Passed},
		{"TestChanged", testresult.Different, "entered", testresult.Failed},
	} {
		found := false
		for _, row := range report.Tests {
			if row.ID == "example.test/replay::"+tc.id {
				found = true
				if row.Match != tc.match || row.Entry != tc.entry || row.Before != tc.before {
					t.Errorf("%+v: %+v", tc, row)
				}
			}
		}
		if !found {
			t.Errorf("missing %s", tc.id)
		}
	}
	if after := p.sh("git status --porcelain"); before != after {
		t.Fatalf("working copy changed: %q -> %q", before, after)
	}
}

func TestFailureComparisonSessionContent(t *testing.T) {
	t.Setenv("RECONC_CLAUDE_STATE_DIR", t.TempDir())
	p := newProject(t, "go test ./...", files{
		"go.mod":       "module example.test/dirty\n\ngo 1.27\n",
		"shop.go":      "package shop\nfunc Cost() int {return 1}\n",
		"shop_test.go": "package shop\nimport \"testing\"\nfunc TestCost(t *testing.T){ t.Error(Cost()) }\n",
	})
	p.write(files{"shop.go": "package shop\nfunc Cost() int {return 2}\n"})
	start := agentsession.RunSessionStart(p.root, []byte(`{"session_id":"dirty","source":"startup"}`))
	if start.ExitCode != 0 || start.Stderr != "" {
		t.Fatal(start)
	}
	p.write(files{"new.go": "package shop\nfunc Other() int {return 3}\n"})
	p.commit("during session")
	opts := FailureOptions{Repo: p.root, Command: p.command}
	report, err := Failures(t.Context(), opts)
	if err != nil || len(report.Tests) != 1 || !report.Clear() {
		t.Fatalf("%+v %v", report, err)
	}
	p.write(files{"shop.go": "package shop\nfunc Cost() int {return 3}\n"})
	report, err = Failures(t.Context(), opts)
	if err != nil || report.Runs != 0 || len(report.Gaps) == 0 || report.Clear() {
		t.Fatalf("%+v %v", report, err)
	}
}
