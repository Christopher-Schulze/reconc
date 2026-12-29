//go:build !windows

package challengerun

import (
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/testresult"
)

// The report shows the failure of the user's own command, also where a test
// fails for another reason alone.
func TestTheMessageOfAllTestsIsShown(t *testing.T) {
	const tests = "package v\n\nimport \"testing\"\n\nvar ready bool\n\nfunc TestASetup(t *testing.T) { ready = true }\n\nfunc TestPrice(t *testing.T) {\n\tif !ready {\n\t\tt.Fatal(\"missing setup\")\n\t}\n\tt.Fatal(\"wrong price\")\n}\n"
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": "package v\n\nfunc Value() int { return 1 }\n", "v_test.go": tests})
	p.write(files{"v.go": "package v\n\nfunc Value() int { return 2 }\n"})
	report := p.compare(t, "go test ./...")
	row := only(t, report, "TestPrice")
	if row.Match != testresult.Same || !report.Clear() || !strings.Contains(row.Message, "wrong price") || !strings.Contains(row.PreviousMessage, "wrong price") || !strings.Contains(row.Reason, "alone") {
		t.Errorf("%+v", row)
	}
}

// go reads -p from three places, and Reconc has to as well.
func TestOnePackageAtATime(t *testing.T) {
	for _, tc := range []struct {
		command, flags string
		want           bool
	}{
		{"go test -p 1 ./...", "", true},
		{"go test -p=1 ./...", "", true},
		{"GOFLAGS=-p=1 go test ./...", "", true},
		{"GOFLAGS='-p=1 -count=1' go test ./...", "", true},
		{"go test ./...", "-p=1", true},
		{"go test ./...", "-mod=mod --p=1", true},
		{"go test -p 12 ./...", "-p=16", false},
		{"go test -parallel 1 ./...", "-parallel=1", false},
		{"go test ./...", "", false},
	} {
		space := &workspace{directory: t.TempDir(), command: tc.command, environment: []string{"A=-p=1", "GOFLAGS=" + tc.flags}}
		if got := space.runsOnePackageAtATime(); got != tc.want {
			t.Errorf("%s with %q: %t", tc.command, tc.flags, got)
		}
	}
}

// A tested new function must not vouch for an untested one beside it.
func TestAddedFunctionsAreJudgedOneByOne(t *testing.T) {
	const added = "def fee():\n    return 2\n\n\n@staticmethod\ndef cap():\n    return 200\n"
	const tests = "import fees\n\ndef test_fee():\n    assert fees.fee() == 2\n"
	for _, tc := range []struct {
		name       string
		base, edit files
		want       challenge.Result
		place      string
	}{
		{"behind others", files{"fees.py": "def old():\n    return 1\n"}, files{"fees.py": "def old():\n    return 1\n\n\n" + added, "test_fees.py": tests}, challenge.PartlyUnnoticed, "fees.py:9-11 in cap"},
		{"in a new file", files{"other.py": "A = 1\n"}, files{"fees.py": added, "test_fees.py": tests}, challenge.PartlyUnnoticed, "fees.py:5-7 in cap"},
		{"both tested", files{"other.py": "A = 1\n"}, files{"fees.py": added, "test_fees.py": tests + "    assert fees.cap() == 200\n"}, challenge.Supported, ""},
		{"one uses the other", files{"other.py": "A = 1\n"}, files{"fees.py": "def rate():\n    return 2\n\ndef fee():\n    return rate()\n", "test_fees.py": tests}, challenge.Supported, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, pytestCommand(t), tc.base)
			p.write(tc.edit)
			p.prove()
			report := p.challenge(Options{})
			p.expect(report, tc.want, "")
			if tc.place != "" && !slices.ContainsFunc(report.Detail.Parts, func(part challenge.Part) bool {
				return part.State == challenge.PartUnnoticed && part.Place() == tc.place
			}) {
				t.Errorf("%+v", report.Detail)
			}
		})
	}
	const script = "export function fee() {\n  return 2;\n}\n\nexport const cap = () => 200;\n"
	lines := splitLines([]byte(script))
	if got := cutAt(lines, newFunctions("fees.ts", []byte(script))); got != "export function fee() { | export const cap = () => 200;" {
		t.Errorf("%s", got)
	}
}

// Taking added Go code back as a whole says nothing about each function in it.
func TestAddedGoFunctionsThatGoTogether(t *testing.T) {
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": "package v\n\ntype Price int\n"})
	p.write(files{"v.go": "package v\n\ntype Price int\n\nfunc (p Price) String() string { return \"price\" }\n\nfunc Forgotten() int { return 9 }\n",
		"v_test.go": "package v\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestPrice(t *testing.T) {\n\tif fmt.Sprint(Price(1)) != \"price\" {\n\t\tt.Fatal()\n\t}\n}\n"})
	p.prove()
	report := p.challenge(Options{})
	p.expect(report, challenge.PartlyUnnoticed, "")
	if !slices.ContainsFunc(report.Detail.Parts, func(part challenge.Part) bool {
		return part.State == challenge.PartUnnoticed && part.Function == "Forgotten"
	}) {
		t.Errorf("%+v", report.Detail)
	}
}

// A program that a test starts without our settings runs what no switch reaches.
func TestAProgramWithItsOwnEnvironment(t *testing.T) {
	const program = "package main\n\nimport \"fmt\"\n\nfunc greeting() string { return \"hello\" }\n\nfunc main() { fmt.Print(greeting()) }\n"
	const tests = "package v\n\nimport (\n\t\"os/exec\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n\nfunc TestProgram(t *testing.T) {\n\tprogram := filepath.Join(t.TempDir(), \"hello\")\n\tif output, err := exec.Command(\"go\", \"build\", \"-o\", program, \"./cmd\").CombinedOutput(); err != nil {\n\t\tt.Fatalf(\"%s\", output)\n\t}\n\tcommand := exec.Command(program)\n\tcommand.Env = []string{\"A=b\"}\n\tif output, _ := command.Output(); string(output) != \"hello\" || Limit() != 2 {\n\t\tt.Fatal(string(output))\n\t}\n}\n"
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": "package v\n\nfunc Limit() int { return 1 }\n", "cmd/main.go": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Print(\"old\") }\n"})
	p.write(files{"v.go": "package v\n\nfunc Limit() int { return 2 }\n", "cmd/main.go": program, "v_test.go": tests})
	p.prove()
	report := p.challenge(Options{})
	p.expect(report, challenge.Supported, "")
	for _, part := range report.Detail.Parts {
		if part.State == challenge.PartUnnoticed {
			t.Errorf("%+v", part)
		}
	}
}

// --lf chooses the tests by the outcome of the run before.
func TestLastFailedOfPytest(t *testing.T) {
	command := strings.Replace(pytestCommand(t), " -p no:cacheprovider", "", 1)
	p := newProject(t, command, files{".gitignore": ".reconc/\n.pytest_cache/\n__pycache__/\n", "pytest.ini": "[pytest]\naddopts = --lf\n", "fees.py": "def fee():\n    return 1\n\ndef cap():\n    return 100\n"})
	p.write(files{"fees.py": "def fee():\n    return 2\n\ndef cap():\n    return 200\n", "test_fees.py": "import fees\n\ndef test_fee():\n    assert fees.fee() == 2\n\ndef test_cap():\n    assert fees.cap() == 200\n"})
	p.prove()
	p.expect(p.challenge(Options{}), challenge.Supported, "")
}
