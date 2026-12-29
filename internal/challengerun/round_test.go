//go:build !windows

package challengerun

import (
	"os/exec"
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

// --lf and --sw choose the tests by the outcome of the run before. The command
// ends with something else, so Reconc cannot shorten it and clear that list so.
func TestPytestForgetsEarlierOutcomes(t *testing.T) {
	plain := strings.Replace(pytestCommand(t), " -p no:cacheprovider", "", 1)
	for _, tc := range []struct{ name, settings, command, below string }{
		{"last failed", "addopts = --lf\n", plain, ""},
		{"another cache", "addopts = --lf\ncache_dir = .kept/pytest\n", plain, ""},
		{"settings below", "addopts = --lf\n", plain + " sub", "sub/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fees := func(fee, limit string) string {
				return "def cap():\n    return " + limit + "\n\ndef fee():\n    return " + fee + "\n"
			}
			p := newProject(t, "sh test.sh", files{"test.sh": tc.command + "\n", ".gitignore": ".reconc/\n.pytest_cache/\n.kept/\n__pycache__/\n", tc.below + "pytest.ini": "[pytest]\n" + tc.settings, tc.below + "fees.py": fees("1", "100")})
			p.write(files{tc.below + "fees.py": fees("2", "200"), tc.below + "test_fees.py": "import fees\n\ndef test_cap():\n    assert fees.cap() == 200\n\ndef test_fee():\n    assert fees.fee() == 2\n"})
			p.prove()
			p.expect(p.challenge(Options{}), challenge.Supported, "")
		})
	}
}

// Workers of pytest-xdist would report each test twice.
func TestPytestWithWorkers(t *testing.T) {
	command := pytestCommand(t)
	if err := exec.Command(strings.Fields(command)[0], "-c", "import xdist").Run(); err != nil {
		t.Skip("no pytest-xdist: scripts/tests/fetch-pytest.sh installs it")
	}
	command += " -n 2"
	p := newProject(t, command, files{".gitignore": "__pycache__\n.reconc/\n", "v.py": "def value():\n    return 1\n", "test_v.py": "def test_old():\n    assert 1 == 2\n\ndef test_other():\n    pass\n"})
	p.write(files{"v.py": "def value():\n    return 2\n"})
	report := p.compare(t, command)
	if row := only(t, report, "test_old"); row.Match != testresult.Same || !report.Clear() {
		t.Errorf("%+v", report)
	}
}

// A different failure is shown as the user's own command shows it, too.
func TestTheDifferentFailureOfAllTestsIsShown(t *testing.T) {
	for _, tc := range []struct {
		name, together    string
		want              testresult.Match
		before, now, hint string
	}{
		{"another value", "t.Fatal(\"wrong price\", Value())", testresult.Different, "wrong price 1", "wrong price 2", "different failure"},
		{"the same together", "t.Fatal(\"wrong price\")", testresult.CannotTell, "wrong price", "wrong price", "alone"},
		{"passed together", "if Value() == 2 {\n\t\tt.Fatal(\"wrong price\")\n\t}", testresult.CannotTell, "", "wrong price", "passed before when all tests ran together"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tests := "package v\n\nimport \"testing\"\n\nvar ready bool\n\nfunc TestASetup(t *testing.T) { ready = true }\n\nfunc TestPrice(t *testing.T) {\n\tif !ready {\n\t\tt.Fatal(\"missing setup\", Value())\n\t}\n\t" + tc.together + "\n}\n"
			p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": "package v\n\nfunc Value() int { return 1 }\n", "v_test.go": tests})
			p.write(files{"v.go": "package v\n\nfunc Value() int { return 2 }\n"})
			row := only(t, p.compare(t, "go test ./..."), "TestPrice")
			if row.Match != tc.want || !strings.Contains(row.PreviousMessage, tc.before) || (tc.before == "") != (row.PreviousMessage == "") || !strings.Contains(row.Message, tc.now) || !strings.Contains(row.Reason, tc.hint) {
				t.Errorf("%+v", row)
			}
		})
	}
}

// Where no switch can ask about an added function, it is taken back alone.
func TestAddedGoFunctionsWithoutSwitches(t *testing.T) {
	const tests = "package v\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestPrice(t *testing.T) {\n\tif fmt.Sprint(Price(1)) != \"price\" {\n\t\tt.Fatal()\n\t}\n}\n"
	const price = "package v\n\ntype Price int\n"
	const text = "\nfunc (p Price) String() string { return \"price\" }\n"
	for _, tc := range []struct {
		name, command, added string
		want                 challenge.Result
		unnoticed            string
	}{
		{"a built test program", "go test -c -o t.out . && ./t.out", text + "\n// Forgotten is not tested.\nfunc Forgotten() int { return 9 }\n", challenge.PartlyUnnoticed, "Forgotten"},
		{"an init function", "go test ./...", text + "\nvar unit int\n\nfunc init() {\n\tfor range 2 {\n\t\tunit++\n\t}\n\tunit = 9\n}\n", challenge.PartlyUnnoticed, "init"},
		{"all tested", "go test -c -o t.out . && ./t.out", "\nfunc (p Price) String() string { return word() }\n\nfunc word() string { return \"price\" }\n", challenge.Supported, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, tc.command, files{".gitignore": ".reconc/\nt.out\n", "go.mod": goModule, "v.go": price})
			p.write(files{"v.go": price + tc.added, "v_test.go": tests})
			p.prove()
			report := p.challenge(Options{})
			p.expect(report, tc.want, "")
			with := p.challenge(Options{Detail: true, Refresh: true})
			if with.Result != report.Result {
				t.Errorf("with detail %s: %+v", with.Result, with.Detail)
			}
			for _, detail := range []*challenge.Detail{report.Detail, with.Detail} {
				lines := 0
				for _, part := range detail.Parts {
					lines += part.Lines
					if part.Lines < 0 || part.State == challenge.PartUnnoticed && part.Function != tc.unnoticed {
						t.Errorf("%+v", part)
					}
				}
				if lines != detail.CodeLines {
					t.Errorf("%d of %d lines have a part: %+v", lines, detail.CodeLines, detail)
				}
			}
		})
	}
}

// An init function runs without a call and can stand in one file several times.
func TestAddedInitFunctions(t *testing.T) {
	const direct = "package v\n\nimport \"testing\"\n\nfunc TestFee(t *testing.T) {\n\tif Fee() != 2 {\n\t\tt.Fatal()\n\t}\n}\n"
	const printed = "package v\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestPrice(t *testing.T) {\n\tif fmt.Sprint(Price(1)) != \"price\" {\n\t\tt.Fatal()\n\t}\n}\n"
	const fee = "\nfunc Fee() int { return 2 }\n"
	const price = "\nfunc (p Price) String() string { return \"price\" }\n"
	const first = "\nvar first int\n\nfunc init() { first = 1 }\n"
	const unit = "\nvar unit int\n\nfunc init() { unit = 9 }\n"
	for _, tc := range []struct {
		name, command, old, now, tests string
		want                           challenge.Result
		reason                         challenge.Reason
		unnoticed                      string
	}{
		{"beside a function that the test calls", "go test ./...", "", fee + unit, direct, challenge.PartlyUnnoticed, "", "init"},
		{"next to that function", "go test ./...", "", fee + "\nfunc init() { _ = Fee() }\n", direct, challenge.PartlyUnnoticed, "", "init"},
		{"beside a type that the test uses", "go test ./...", "", "\ntype Fees struct{ A int }\n" + unit, strings.Replace(direct, "Fee() != 2", "(Fees{A: 2}).A != 2", 1), challenge.Inconclusive, challenge.ChangeNotSeparable, "init"},
		{"tested", "go test ./...", "", "\nfunc Fee() int { return unit }\n" + strings.Replace(unit, "9", "2", 1), direct, challenge.Supported, "", ""},
		{"the second one", "go test ./...", first, first + price + unit, printed, challenge.PartlyUnnoticed, "", "init"},
		{"moved", "go test ./...", first + "\nfunc Old() int { return 1 }\n", "\nfunc Old() int { return 1 }\n" + price + first, printed, challenge.Supported, "", ""},
		{"in a built test program", "go test -c -o t.out . && ./t.out", "", fee + "\nfunc Forgotten() int { return 9 }\n", direct, challenge.Inconclusive, challenge.ChangeNotSeparable, "Forgotten"},
		{"a function that never runs", "go test ./...", "", price + "\nfunc _() { _ = [1]int{}[Price(0)] }\n", printed, challenge.Supported, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const head = "package v\n\ntype Price int\n"
			p := newProject(t, tc.command, files{".gitignore": ".reconc/\nt.out\n", "go.mod": goModule, "v.go": head + tc.old})
			p.write(files{"v.go": head + tc.now, "v_test.go": tc.tests})
			p.prove()
			report := p.challenge(Options{})
			if report.Result != tc.want || report.Reason != tc.reason {
				t.Errorf("result %s %s, want %s %s", report.Result, report.Reason, tc.want, tc.reason)
			}
			lines, unnoticed := 0, ""
			for _, part := range report.Detail.Parts {
				lines += part.Lines
				if part.State == challenge.PartUnnoticed {
					unnoticed += part.Function
				}
			}
			if unnoticed != tc.unnoticed || lines != report.Detail.CodeLines {
				t.Errorf("unnoticed %q, want %q, lines %d of %d: %+v", unnoticed, tc.unnoticed, lines, report.Detail.CodeLines, report.Detail.Parts)
			}
		})
	}
}

// A test that only calls a function says nothing about it if a program that no
// switch reaches runs it as well.
func TestAFunctionInATestAndInAProgram(t *testing.T) {
	const tests = "package v_test\n\nimport (\n\t\"os/exec\"\n\t\"path/filepath\"\n\t\"testing\"\n\t\"v\"\n)\n\nfunc TestProgram(t *testing.T) {\n\t_ = v.Greeting()\n\tprogram := filepath.Join(t.TempDir(), \"hello\")\n\tif output, err := exec.Command(\"go\", \"build\", \"-o\", program, \"./cmd\").CombinedOutput(); err != nil {\n\t\tt.Fatalf(\"%s\", output)\n\t}\n\tcommand := exec.Command(program)\n\tcommand.Env = []string{\"A=b\"}\n\tif output, _ := command.Output(); string(output) != \"hello\" || v.Limit() != 2 {\n\t\tt.Fatal(string(output))\n\t}\n}\n"
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": "package v\n\nfunc Limit() int { return 1 }\n", "cmd/main.go": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Print(\"old\") }\n"})
	p.write(files{"v.go": "package v\n\nfunc Limit() int { return 2 }\n\nfunc Greeting() string { return \"hello\" }\n", "cmd/main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"v\"\n)\n\nfunc main() { fmt.Print(v.Greeting()) }\n", "v_test.go": tests})
	p.prove()
	report := p.challenge(Options{})
	p.expect(report, challenge.Supported, "")
	if !slices.ContainsFunc(report.Detail.Parts, func(part challenge.Part) bool {
		return part.Function == "Greeting" && part.State == challenge.NotCheckable
	}) {
		t.Errorf("%+v", report.Detail)
	}
}
