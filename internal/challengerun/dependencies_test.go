//go:build !windows

package challengerun

import (
	"fmt"
	"testing"

	"reconc.dev/reconc/internal/challenge"
)

func TestDependencyComparisons(t *testing.T) {
	for _, language := range []string{"go", "python"} {
		for _, row := range []struct {
			old, mixed int
			want       challenge.Result
		}{
			{1, 1, challenge.Supported},
			{2, 1, challenge.Supported},
			{1, 2, challenge.PartlyUnnoticed},
			{2, 2, challenge.Unnoticed},
			{1, 0, challenge.Supported},
			{2, 0, challenge.Unnoticed},
			{0, 1, challenge.Supported},
			{0, 2, challenge.Unnoticed},
		} {
			t.Run(fmt.Sprintf("%s/old%d-mixed%d", language, row.old, row.mixed), func(t *testing.T) {
				t.Parallel()
				var p *project
				var options Options
				if language == "go" {
					module := func(folder string) string {
						return goModule + "\nrequire example.test/rate v0.0.0\nreplace example.test/rate => ./" + folder + "\n"
					}
					rate := func(n int) string {
						if n == 0 {
							return "package rate\n"
						}
						return fmt.Sprintf("package rate\nconst Value = %d\n", n)
					}
					const dependency = "module example.test/rate\n\ngo 1.27\n"
					p = newProject(t, "go test ./...", files{
						"go.mod": module("before"), "before/go.mod": dependency, "after/go.mod": dependency,
						"before/rate.go": rate(row.old), "after/rate.go": rate(row.mixed),
						"price.go": "package shop\nimport \"example.test/rate\"\nfunc Price() int { return rate.Value }\n",
					})
					p.write(files{"go.mod": module("after"), "price.go": "package shop\nfunc Price() int { return 2 }\n",
						"price_test.go": "package shop\nimport \"testing\"\nfunc TestPrice(t *testing.T){if Price()!=2 {t.Fatal(Price())}}\n"})
				} else {
					setup := func(n int, label string) string {
						if n == 0 {
							return "# no rate\n"
						}
						return fmt.Sprintf("rate = %d # %s\n", n, label)
					}
					p = newProject(t, "python3 -B -m unittest", files{"price.py": "from setup import rate\ndef price(): return rate\n", "setup.py": setup(row.old, "before")})
					p.write(files{"price.py": "def price(): return 2\n", "setup.py": setup(row.mixed, "after"),
						"test_price.py": "import unittest, price\nclass TestPrice(unittest.TestCase):\n    def test_price(self): self.assertEqual(price.price(), 2)\n"})
					options.Build = "python3 -B -c 'import price'"
				}
				p.prove()
				report := p.challenge(options)
				p.expect(report, row.want, "")
				outcome := []challenge.Outcome{challenge.NoBuild, challenge.Red, challenge.Green}
				mixed := report.Cells.MixedBuild
				if len(report.Files.Build) != 1 || mixed == nil || mixed.Outcome != outcome[row.mixed] || report.Cells.OldNew.Outcome != outcome[row.old] {
					t.Fatalf("wrong comparison: %+v %+v", report.Files, report.Cells)
				}
				t.Logf("additional old state: %d runs, %d ms", report.Cells.OldNew.Runs, report.Cells.OldNew.Millis)
			})
		}
	}
}

func TestBuildInputRoles(t *testing.T) {
	for _, path := range []string{"go.work", "go.work.sum", "nested/go.mod", "go.sum", "setup.py", "pyproject.toml", "requirements-dev.txt", "package.json", "tsconfig.base.json", "bun.lock", "Cargo.toml", "Cargo.lock"} {
		if !challenge.BuildInput(path) || challenge.GroupOf(path) != challenge.Support {
			t.Errorf("%s is not a build input", path)
		}
	}
	for _, path := range []string{"pytest.ini", "tox.ini", "vitest.config.ts", "jest.config.js"} {
		if challenge.BuildInput(path) || challenge.GroupOf(path) != challenge.Support {
			t.Errorf("%s is a test runner setting", path)
		}
	}
}

func TestCancellingLinesNeedIndependentRuns(t *testing.T) {
	const old = "a=2\nif [ -z \"$1\" ]; then\n  exit 1\nfi\nb=5\necho $((a*b))\n"
	const current = "a=5\nif [ -z \"$1\" ]; then\n  exit 1\nfi\nb=2\necho $((a*b))\n"
	p := newProject(t, "sh test.sh", files{"price.sh": old, "test.sh": "test $(sh price.sh check) = 10\n"})
	p.write(files{"price.sh": current})
	p.prove()
	for _, detail := range []bool{false, true} {
		report := p.challenge(Options{Detail: detail})
		p.expect(report, challenge.Unnoticed, "")
		if report.Cells.MixedBuild != nil {
			t.Fatal("compared identical build inputs")
		}
		if detail {
			if report.Detail == nil || len(report.Detail.Parts) != 2 {
				t.Fatalf("parts: %+v", report.Detail)
			}
			for _, part := range report.Detail.Parts {
				if part.State != challenge.Noticed {
					t.Fatalf("independent result: %+v", part)
				}
			}
		}
	}
}

func TestAddedBuildInputAndUnchangedRunner(t *testing.T) {
	for _, path := range []string{"go.work", "nested/go.mod", "pytest.ini", "requirements.txt"} {
		t.Run(path, func(t *testing.T) {
			p := newProject(t, "sh test.sh", files{"price.sh": "echo 1\n", "test.sh": "test $(sh price.sh) = 2\n"})
			p.write(files{"price.sh": "echo 2\n", path: "added\n"})
			p.prove()
			report := p.challenge(Options{})
			p.expect(report, challenge.Supported, "")
			if (report.Cells.MixedBuild != nil) != (path == "nested/go.mod") {
				t.Fatalf("only the nested go.mod is a build input in this rule's scope: %s %+v", path, report.Files)
			}
		})
	}
}

func TestBuildComparisonKeepsManagersOffline(t *testing.T) {
	const command = "sh test.sh"
	p := newProject(t, command, files{
		"price.sh": "echo 1\n",
		"test.sh":  "test $(sh price.sh) = 2 || exit 1\nif test -f nested/go.mod; then test \"$GOPROXY:$CARGO_NET_OFFLINE:$PIP_NO_INDEX:$npm_config_offline:$GOTOOLCHAIN\" = off:true:1:true:go1.99.0+auto; fi\n",
	})
	p.write(files{"price.sh": "echo 2\n", "nested/go.mod": goModule})
	t.Setenv("GOPROXY", "off")
	// A newer toolchain that is on the machine answers without the network.
	t.Setenv("GOTOOLCHAIN", "go1.99.0+auto")
	t.Setenv("CARGO_NET_OFFLINE", "true")
	t.Setenv("PIP_NO_INDEX", "1")
	t.Setenv("npm_config_offline", "true")
	p.prove()
	t.Setenv("GOPROXY", "direct")
	p.expect(p.challenge(Options{}), challenge.Supported, "")
}

// go build refuses a vendor directory whose list does not fit go.mod.
func TestDroppedVendoredDependency(t *testing.T) {
	p := newProject(t, "go test ./...", files{
		"go.mod":                           "module m.test\n\ngo 1.27\n\nrequire example.test/rate v0.0.0\n\nreplace example.test/rate => ../rate\n",
		"vendor/modules.txt":               "# example.test/rate v0.0.0 => ../rate\n## explicit; go 1.27\nexample.test/rate\n# example.test/rate => ../rate\n",
		"vendor/example.test/rate/rate.go": "package rate\n\nconst Value = 1\n",
		"price.go":                         "package shop\n\nimport \"example.test/rate\"\n\nfunc Price() int { return rate.Value }\n",
	})
	p.write(files{"go.mod": "module m.test\n\ngo 1.27\n", "price.go": "package shop\n\nfunc Price() int { return 2 }\n",
		"price_test.go": "package shop\n\nimport \"testing\"\n\nfunc TestPrice(t *testing.T) { if Price() != 2 { t.Fatal(Price()) } }\n"})
	p.sh("rm -r vendor")
	p.prove()
	report := p.challenge(Options{})
	p.expect(report, challenge.Supported, "")
	if report.Cells.OldNew.Outcome != challenge.Red || len(report.Files.Build) != 2 {
		t.Fatalf("%+v %+v", report.Cells, report.Files)
	}
}
