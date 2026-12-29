//go:build !windows

package challengerun

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/testresult"
)

// A test that notices a part only when it runs alone does not notice it.
func TestPartsAreJudgedInTheUsualContext(t *testing.T) {
	const goTests = "package v\n\nimport \"testing\"\n\nvar ready bool\n\nfunc TestSetup(t *testing.T) { ready = true }\n\nfunc TestFee(t *testing.T) {\n\tif Fee() != 2 || !ready && Cap() != 200 {\n\t\tt.Fatal()\n\t}\n}\n"
	const pyTests = "import fees\n\nready = False\n\ndef test_a_setup():\n    global ready\n    ready = True\n\ndef test_fee():\n    assert fees.fee() == 2 and (ready or fees.cap() == 200)\n"
	for _, language := range []string{"go", "pytest"} {
		t.Run(language, func(t *testing.T) {
			t.Parallel()
			command, place := "go test ./...", "fees.go:4 in Cap"
			base := files{"go.mod": goModule, "fees.go": "package v\n\nfunc Fee() int { return 1 }\nfunc Cap() int { return 100 }\n"}
			edit := files{"fees.go": "package v\n\nfunc Fee() int { return 2 }\nfunc Cap() int { return 200 }\n", "fees_test.go": goTests}
			if language == "pytest" {
				command, place = pytestCommand(t), "fees.py:2 in cap"
				base = files{"fees.py": "def fee(): return 1\ndef cap(): return 100\n"}
				edit = files{"fees.py": "def fee(): return 2\ndef cap(): return 200\n", "test_fees.py": pyTests}
			}
			p := newProject(t, command, base)
			p.write(edit)
			p.prove()
			report := p.challenge(Options{})
			p.expect(report, challenge.PartlyUnnoticed, "")
			if !slices.ContainsFunc(report.Detail.Parts, func(part challenge.Part) bool { return part.State == challenge.PartUnnoticed && part.Place() == place }) {
				t.Errorf("%+v", report.Detail)
			}
		})
	}
}

// An entry counts where it happens: among all tests.
func TestEntriesAmongAllTests(t *testing.T) {
	const head = "package v\n\nimport \"testing\"\n\nvar ready bool\n\nfunc TestSetup(t *testing.T) { ready = true }\n\n"
	const old, fresh = "package v\n\nfunc Value() int { return 1 }\n", "package v\n\nfunc Value() int { return 2 }\n"
	same := func(entry string) wantRow { return wantRow{"", entry, testresult.Same} }
	for _, tc := range []struct {
		name, tests string
		clear       bool
		want        map[string]wantRow
	}{
		{"after another test", "func TestPrice(t *testing.T) {\n\tif ready {\n\t\tt.Logf(\"actual: %d\", Value())\n\t}\n\tt.Fatal(\"wrong price\")\n}\n", false, map[string]wantRow{"TestPrice": {"the same failure, but other output beside it", "entered Value", testresult.CannotTell}}},
		{"in a goroutine", "func TestPrice(t *testing.T) {\n\tdone := make(chan int)\n\tif ready {\n\t\tgo func() { done <- Value() }()\n\t\t<-done\n\t}\n\tt.Fatal(\"wrong price\")\n}\n", false, map[string]wantRow{"TestPrice": same("unknown")}},
		{"in a goroutine of a helper", "func start(done chan int) { go func() { done <- Value() }() }\n\nfunc TestPrice(t *testing.T) {\n\tif ready {\n\t\tdone := make(chan int)\n\t\tstart(done)\n\t\t<-done\n\t}\n\tt.Fatal(\"wrong price\")\n}\n", false, map[string]wantRow{"TestPrice": same("unknown")}},
		{"only by another test", "func TestValue(t *testing.T) { Value() }\n\nfunc TestPrice(t *testing.T) { t.Fatal(\"wrong price\") }\n", true, map[string]wantRow{"TestPrice": same("not_seen")}},
		{"by a sibling", "func TestPrice(t *testing.T) {\n\tt.Run(\"a\", func(t *testing.T) { t.Fatal(\"old\") })\n\tt.Run(\"b\", func(t *testing.T) { Value() })\n}\n", false, map[string]wantRow{"TestPrice/a": same("unknown")}},
		{"called very often", "func TestPrice(t *testing.T) {\n\tfor range 200_000 {\n\t\tValue()\n\t}\n\tt.Fatal(\"wrong price\")\n}\n", false, map[string]wantRow{"TestPrice": same("entered Value")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": old, "v_test.go": head + tc.tests})
			p.write(files{"v.go": fresh})
			expectRows(t, p.compare(t, "go test ./..."), tc.clear, "", tc.want)
		})
	}
	t.Run("pytest", func(t *testing.T) {
		t.Parallel()
		command := pytestCommand(t)
		p := newProject(t, command, files{"v.py": "def value():\n    return 1\n\ndef shared():\n    return 1\n", "test_v.py": "import pytest, v\n\nready = False\n\ndef test_a_setup():\n    global ready\n    ready = True\n\ndef test_price():\n    if ready:\n        print(v.value())\n    assert False, 'wrong price'\n",
			"test_w.py": "import pytest, v\n\n@pytest.fixture(scope='module')\ndef data():\n    return v.shared()\n\ndef test_first(data):\n    pass\n\ndef test_second(data):\n    assert False, 'old'\n\ndef test_third():\n    assert False, 'old'\n"})
		p.write(files{"v.py": "def value():\n    return 2\n\ndef shared():\n    return 2\n"})
		expectRows(t, p.compare(t, command), false, "", map[string]wantRow{
			// Both show another value beside the message, as a log does in Go.
			"test_price":  {"the same failure, but other output beside it", "entered value", testresult.CannotTell},
			"test_second": {"the same failure, but other output beside it", "entered shared", testresult.CannotTell},
			"test_third":  same("unknown")})
	})
}

// The change can start inside of the first of two neighbors.
func TestNeighborsWithALongerBody(t *testing.T) {
	for _, tc := range []struct {
		name, before, now string
		want              []hunk
	}{
		{"x.py", "    return 1\ndef cap(): return 100\n", "    return 2\ndef cap(): return 200\n", []hunk{{1, 1, 1, 1}, {2, 1, 2, 1}}},
		{"x.py", "    return 1\n@cache\ndef cap(): return 100\n", "    return 2\n@lru\ndef cap(): return 200\n", []hunk{{1, 1, 1, 1}, {2, 2, 2, 2}}},
		{"x.go", "\treturn 1 }\n// Cap is old.\nfunc Cap() int { return 100 }\n", "\treturn 2 }\n// Cap is new.\nfunc Cap() int { return 200 }\n", []hunk{{1, 1, 1, 1}, {2, 2, 2, 2}}},
		{"x.py", "LIMIT = 1\nFEE = 1\n", "LIMIT = 2\nFEE = 2\n", []hunk{{1, 1, 1, 1}, {2, 1, 2, 1}}},
		{"x.go", "const limit = 1\nvar fee = 1\n", "const limit = 2\nvar fee = 2\n", []hunk{{1, 1, 1, 1}, {2, 1, 2, 1}}},
		{"x.js", "const limit = 1;\nexport const fee = 1;\n", "const limit = 2;\nexport const fee = 2;\n", []hunk{{1, 1, 1, 1}, {2, 1, 2, 1}}},
		// Statements inside of one function stay together.
		{"x.py", "    a = 1\n    b = 1\n", "    a = 2\n    b = 2\n", []hunk{{1, 2, 1, 2}}},
	} {
		before, now := splitLines([]byte(tc.before)), splitLines([]byte(tc.now))
		if got := separateFunctions(tc.name, []hunk{{1, len(before), 1, len(now)}}, before, now); !slices.Equal(got, tc.want) {
			t.Errorf("%s %q: %v, want %v", tc.name, tc.now, got, tc.want)
		}
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip(err)
	}
	p := newProject(t, "python3 -B -m unittest", files{"fees.py": "def fee():\n    return 1\ndef cap(): return 100\n"})
	p.write(files{"fees.py": "def fee():\n    return 2\ndef cap(): return 200\n", "test_fees.py": "import unittest, fees\n\nclass T(unittest.TestCase):\n    def test_fee(self):\n        self.assertEqual(fees.fee(), 2)\n"})
	p.prove()
	p.expect(p.challenge(Options{}), challenge.PartlyUnnoticed, "")
}

// A hook can stand anywhere and have any name.
func TestNamedHooksOfJest(t *testing.T) {
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	if packages == "" {
		t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
	}
	const tests = "test('first', () => {});\ntest('second', () => {});\n"
	for name, tc := range map[string]struct {
		all files
		gap bool
	}{
		"named":    {files{"a.test.js": "function setup() { throw new Error('setup'); }\nbeforeAll(setup);\n" + tests}, true},
		"constant": {files{"a.test.js": "const setup = async () => { throw new Error('setup'); };\nbeforeAll(setup);\n" + tests}, true},
		"imported": {files{"tools.js": "exports.prepare = function () { throw new Error('setup'); };\n", "a.test.js": "const tools = require('./tools');\nbeforeAll(tools.prepare);\n" + tests}, true},
		"unnamed":  {files{"tools.js": "module.exports = [() => { throw new Error('setup'); }];\n", "a.test.js": "beforeAll(require('./tools')[0]);\n" + tests}, true},
		"a helper": {files{"tools.js": "exports.check = () => { throw new Error('old'); };\n", "a.test.js": "const { check } = require('./tools');\ntest('first', () => { check(); });\ntest('second', () => { check(); });\n"}, false},
		"a table":  {files{"a.test.js": "test.each([['x'], ['y']])('case %s', (n) => { throw new Error('old'); });\n"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := files{"price.js": "module.exports = 1;\n", "package.json": "{}\n", ".gitignore": "node_modules\n"}
			for file, body := range tc.all {
				base[file] = body
			}
			p := newProject(t, "node_modules/.bin/jest", base)
			if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
				t.Fatal(err)
			}
			p.write(files{"price.js": "module.exports = 2;\n"})
			report := p.compare(t, "node_modules/.bin/jest")
			if got := strings.Contains(strings.Join(report.Gaps, "\n"), "failed in a hook around the tests"); got != tc.gap {
				t.Errorf("%+v", report)
			}
		})
	}
}

// An answer of earlier rules is asked for again, however good it looks.
func TestAnswersOfEarlierRulesDoNotCount(t *testing.T) {
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": goSubtract})
	p.write(files{"v.go": goAdd, "v_test.go": goTest("Total", "\tif Total(1, 2) != 3 {\n\t\tt.Fatal()\n\t}")})
	p.prove()
	first := p.challenge(Options{})
	if again := p.challenge(Options{}); first.Reused || !again.Reused {
		t.Fatalf("reused %v, then %v", first.Reused, again.Reused)
	}
	earlier := first.Receipt
	earlier.Procedure--
	if err := os.RemoveAll(challenge.ReceiptDir(first.RepoRoot)); err != nil {
		t.Fatal(err)
	}
	if _, err := challenge.Store(earlier); err != nil {
		t.Fatal(err)
	}
	if earlier.AnswersSince("", first.State.Head) {
		t.Error("a completion accepts an answer of earlier rules")
	}
	if fresh := p.challenge(Options{}); fresh.Reused || fresh.Procedure != challenge.ProcedureRevision {
		t.Errorf("reused %v, procedure %d", fresh.Reused, fresh.Procedure)
	}
}

// Go ignores its saved flags once GOFLAGS is set, and every run here sets it.
func TestSavedGoFlagsStay(t *testing.T) {
	saved := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(saved, []byte("GOPRIVATE=x\nGOFLAGS=-tags=special\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOENV", saved)
	t.Setenv("GOFLAGS", "")
	if err := os.Unsetenv("GOFLAGS"); err != nil {
		t.Fatal(err)
	}
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": "package v\n\nconst Value = 1\n", "tag.go": "//go:build special\n\npackage v\n\nconst special = true\n", "none.go": "//go:build !special\n\npackage v\n\nconst special = false\n",
		"v_test.go": goTest("Value", "\tif !special {\n\t\tt.Fatal(\"without the tag\")\n\t}\n\tif Value != 1 {\n\t\tt.Fatal(Value)\n\t}")})
	p.write(files{"v.go": "package v\n\nconst Value = 2\n"})
	expectRows(t, p.compare(t, "go test ./..."), false, "", map[string]wantRow{"TestValue": {"passed before", "", testresult.CannotTell}})
	for _, tc := range []struct {
		environment []string
		want        string
	}{
		{[]string{"GOENV=" + saved}, "-tags=special"}, {[]string{"GOENV=" + saved, "GOFLAGS="}, "-tags=special"},
		{[]string{"GOENV=" + saved, "GOFLAGS=-v"}, ""}, {[]string{"GOENV=off"}, ""},
	} {
		if got := savedGoFlags(tc.environment); got != tc.want {
			t.Errorf("%v: %q", tc.environment, got)
		}
	}
}

// Ways in which the running test is not the function that looks like it.
func TestWhoseEntryItIs(t *testing.T) {
	const product = "package v\n\nfunc Value() int { return 1 }\n\nfunc TestConnection(c chan int) { c <- Value() }\n\nfunc Health() chan int {\n\tc := make(chan int)\n\tgo TestConnection(c)\n\treturn c\n}\n"
	const price = "\tif got := %s; got != 3 {\n\t\tt.Fatalf(\"got %%d\", got)\n\t}\n"
	fails := func(value string) string {
		return strings.Replace(strings.ReplaceAll(price, "%%", "%"), "%s", value, 1)
	}
	for name, tc := range map[string]struct{ head, body, id string }{
		"helper process":        {"\"fmt\"\n\t\"os\"\n\t\"os/exec\"\n\t\"testing\"", "func TestHelper(t *testing.T) {\n\tif os.Getenv(\"HELP\") != \"\" {\n\t\tfmt.Print(Value())\n\t\tos.Exit(0)\n\t}\n}\n\nfunc TestPrice(t *testing.T) {\n\tc := exec.Command(os.Args[0], \"-test.run=TestHelper\")\n\tc.Env = append(os.Environ(), \"HELP=1\")\n\tout, _ := c.Output()\n\tt.Fatalf(\"printed %s\", out)\n}\n", "TestPrice"},
		"before all tests":      {"\"os\"\n\t\"testing\"", "var price int\n\nfunc TestMain(m *testing.M) {\n\tprice = Value()\n\tos.Exit(m.Run())\n}\n\nfunc TestPrice(t *testing.T) {\n" + fails("price") + "}\n", "TestPrice"},
		"shared implementation": {"\"testing\"\n\n\t\"v/storetest\"", "func TestMemory(t *testing.T) { storetest.TestStore(t, Value) }\n", "TestMemory/get"},
		"test as a subtest":     {"\"testing\"", "func TestPlain(t *testing.T) {\n" + fails("Value()") + "}\n\nfunc TestAll(t *testing.T) { t.Run(\"plain\", TestPlain) }\n", "TestAll/plain"},
		"product function":      {"\"testing\"", "func TestHealth(t *testing.T) {\n" + fails("<-Health()") + "}\n", "TestHealth"},
		"pool of another test":  {"\"testing\"", "var ask, answer = make(chan bool), make(chan int)\nvar started bool\n\nfunc serve() {\n\tif !started {\n\t\tstarted = true\n\t\tgo func() {\n\t\t\tfor range ask {\n\t\t\t\tanswer <- Value()\n\t\t\t}\n\t\t}()\n\t}\n}\n\nfunc TestFirst(t *testing.T) { serve() }\n\nfunc TestSecond(t *testing.T) {\n\tserve()\n\task <- true\n" + fails("<-answer") + "}\n", "TestSecond"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": product, "v_test.go": "package v\n\nimport (\n\t" + tc.head + "\n)\n\n" + tc.body,
				"storetest/s.go": "package storetest\n\nimport \"testing\"\n\nfunc TestStore(t *testing.T, get func() int) {\n\tt.Run(\"get\", func(t *testing.T) {\n\t\tif got := get(); got != 3 {\n\t\t\tt.Fatalf(\"got %d\", got)\n\t\t}\n\t})\n}\n"})
			p.write(files{"v.go": strings.Replace(product, "return 1", "return 2 - 1", 1)})
			report := p.compare(t, "go test ./...")
			at := slices.IndexFunc(report.Tests, func(row FailureRow) bool { return strings.HasSuffix(row.ID, "::"+tc.id) })
			if at < 0 || report.Tests[at].Match != testresult.Same || report.Tests[at].Entry != "entered" {
				t.Errorf("%+v", report)
			}
		})
	}
}

// What the user sees beside the message is part of what changed.
func TestNewFailuresBesideOldOnes(t *testing.T) {
	const other = "the same failure, but other output beside it"
	shop := func(rate string) string {
		return "package v\n\nconst rate = " + rate + "\n\nfunc check(n int) {\n\tif n < 0 {\n\t\tpanic(\"negative\")\n\t}\n}\n"
	}
	for name, tc := range map[string]struct {
		command, tests string
		gap            string
		want           map[string]wantRow
	}{
		"value in the log":          {"", "func TestTotal(t *testing.T) {\n\tt.Logf(\"got %d, want 3\", rate)\n\tt.Error(\"wrong total\")\n}\n", "", map[string]wantRow{"TestTotal": {other, "", testresult.CannotTell}}},
		"parent beside its subtest": {"", "func TestShop(t *testing.T) {\n\tt.Run(\"old\", func(t *testing.T) { t.Error(\"old\") })\n\tif rate != 1 {\n\t\tt.Logf(\"rate %d\", rate)\n\t\tt.FailNow()\n\t}\n}\n", "", map[string]wantRow{"TestShop/old": {other, "", testresult.CannotTell}}},
		"end of the process":        {"", "func TestMain(m *testing.M) {\n\tcode := m.Run()\n\tif rate != 1 {\n\t\tprintln(\"left open\")\n\t\tcode = 3\n\t}\n\tos.Exit(code)\n}\n\nfunc TestOld(t *testing.T) { t.Error(\"old\") }\n", "", map[string]wantRow{"TestOld": {other, "", testresult.CannotTell}}},
		"times in the log":          {"", "func TestOld(t *testing.T) {\n\tt.Log(time.Now().UnixNano())\n\tt.Error(\"old\")\n}\n", "", map[string]wantRow{"TestOld": {"", "", testresult.Same}}},
		"another caller":            {"", "func TestOrder(t *testing.T) {\n\tcheck(rate - 2)\n\tcheck(1 - rate)\n}\n", "", map[string]wantRow{"TestOrder": {"different failure", "", testresult.Different}}},
		"several counts":            {"go test -count=2 ./...", "var calls int\n\nfunc TestOld(t *testing.T) { t.Error(\"old\") }\n\nfunc TestCold(t *testing.T) {\n\tcalls++\n\tif calls == 1 && rate != 1 {\n\t\tt.Error(rate)\n\t}\n}\n", "ended in different ways in one run", nil},
		"beside a crash":            {"", "var busy bool\n\nfunc TestCrash(t *testing.T) {\n\tbusy = true\n\tt.Parallel()\n\tpanic(\"old crash\")\n}\n\nfunc TestRate(t *testing.T) {\n\tif busy && rate != 1 {\n\t\tt.Error(rate)\n\t}\n}\n", "failed only beside the crashing test", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			command := "go test ./..."
			if tc.command != "" {
				command = tc.command
			}
			head := "package v\n\nimport (\n\t\"os\"\n\t\"testing\"\n\t\"time\"\n)\n\nvar _, _ = os.Args, time.Now\n\n"
			p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": shop("1"), "v_test.go": head + tc.tests})
			p.write(files{"v.go": shop("2")})
			report := p.compare(t, command)
			if tc.want == nil {
				if report.Clear() || !strings.Contains(strings.Join(report.Gaps, "\n"), tc.gap) {
					t.Errorf("%+v", report)
				}
				return
			}
			expectRows(t, report, false, "", tc.want)
		})
	}
}

// Files that the present code generated do not belong to the earlier revision.
func TestGeneratedFilesStayWithTheirCode(t *testing.T) {
	const tests = "package v\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestPrice(t *testing.T) {\n\tif got, _ := os.ReadFile(\"price.gen\"); string(got) != \"1\\n\" {\n\t\tt.Fatalf(\"price %q\", got)\n\t}\n\tif got, _ := os.ReadFile(\"setup.txt\"); string(got) != \"here\\n\" {\n\t\tt.Fatal(\"the setup is gone\")\n\t}\n}\n"
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "price.txt": "1\n", "v.go": "package v\n", "v_test.go": tests, ".gitignore": ".reconc/\n*.gen\nsetup.txt\n"})
	p.write(files{"setup.txt": "here\n"})
	p.sh("cp price.txt price.gen; touch -t 202001010000 setup.txt price.gen")
	p.write(files{"price.txt": "2\n"})
	p.sh("cp price.txt price.gen")
	report := p.compare(t, "go test ./...")
	if len(report.Tests) != 1 || report.Tests[0].Match == testresult.Same {
		t.Errorf("%+v", report)
	}
}

// Go does not know the libraries that another linker adds.
func TestLinkCacheLeavesCgoAlone(t *testing.T) {
	for _, program := range []string{"cc", "ar"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skip(err)
		}
	}
	const library = "cc -c -o price.o csrc/price.c && ar rcs libprice.a price.o && rm price.o"
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "csrc/price.c": "int price(void) { return 1; }\n", "Makefile": "test:\n\t" + library + "\n\tgo test ./...\n", ".gitignore": ".reconc/\n*.a\n*.o\n",
		"v.go": "package v\n\n// #cgo LDFLAGS: ${SRCDIR}/libprice.a\n// int price(void);\nimport \"C\"\n\nfunc Price() int { return int(C.price()) }\n", "v_test.go": goTest("Price", "\tif got := Price(); got != 1 {\n\t\tt.Fatal(got)\n\t}")})
	p.write(files{"csrc/price.c": "int price(void) { return 2; }\n"})
	expectRows(t, p.compare(t, "make test"), false, "", map[string]wantRow{"TestPrice": {"passed before", "", testresult.CannotTell}})
}

func TestSavedFailfastIsLifted(t *testing.T) {
	got := withoutFailfast([]string{"A=1", "GOFLAGS=-failfast -tags=x --failfast=true", "GOFLAGSX=-failfast"})
	if want := []string{"A=1", "GOFLAGS=-tags=x", "GOFLAGSX=-failfast"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}
