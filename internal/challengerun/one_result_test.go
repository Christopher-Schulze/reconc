//go:build !windows

package challengerun

import (
	"os/exec"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/challenge"
)

// A noticed change is checked in parts by itself, and no option changes the
// answer for the same content.
func TestOneContentHasOneResult(t *testing.T) {
	const goBase = "package v\n\nconst limit = 100\n\ntype Shop struct{}\n\nfunc Discounted(n int) int {\n\tif n > limit {\n\t\treturn n - n/10\n\t}\n\treturn n\n}\n\nfunc (Shop) Fee(n int) int { return n + 1 }\n"
	const goTests = "package v\n\nimport \"testing\"\n\nfunc TestOld(t *testing.T) {\n\tif Discounted(200) != 180 || (Shop{}).Fee(1) == 0 {\n\t\tt.Fatal()\n\t}\n}\n"
	const label = "\nfunc Label() string { return \"EUR\" }\n"
	const labelTest = "package v\n\nimport \"testing\"\n\nfunc TestLabel(t *testing.T) {\n\tif Label() != \"EUR\" {\n\t\tt.Fatal()\n\t}\n}\n"
	const pyBase = "LIMIT = 100\n\ndef discounted(n):\n    if n > LIMIT:\n        return n - n // 10\n    return n\n\nclass Shop:\n    def fee(self, n):\n        return n + 1\n"
	const pyTests = "import unittest, shop\n\nclass Old(unittest.TestCase):\n    def test_old(self):\n        self.assertEqual(shop.discounted(200), 180)\n        shop.Shop().fee(1)\n"
	const pyLabel = "\ndef label():\n    return 'EUR'\n"
	const pyLabelTest = "import unittest, shop\n\nclass New(unittest.TestCase):\n    def test_label(self):\n        self.assertEqual(shop.label(), 'EUR')\n"
	for _, tc := range []struct{ name, old, fresh, place, where string }{
		{"changed limit", "n > limit", "n >= limit", ":8 in Discounted", ":4 in discounted"},
		{"changed constant", "limit = 100", "limit = 101", ":3", ":1"},
		{"changed method", "n + 1", "n + 2", ":14 in Shop.Fee", ":10 in fee"},
	} {
		for _, language := range []string{"go", "python"} {
			t.Run(tc.name+" "+language, func(t *testing.T) {
				t.Parallel()
				var p *project
				place := "shop.go" + tc.place
				if language == "go" {
					p = newProject(t, "go test ./...", files{"go.mod": goModule, "shop.go": goBase, "shop_test.go": goTests})
					p.write(files{"shop.go": strings.Replace(goBase, tc.old, tc.fresh, 1) + label, "label_test.go": labelTest})
				} else {
					if _, err := exec.LookPath("python3"); err != nil {
						t.Skip(err)
					}
					place = "shop.py" + tc.where
					p = newProject(t, "python3 -B -m unittest", files{"shop.py": pyBase, "test_old.py": pyTests})
					upper := strings.NewReplacer("limit", "LIMIT")
					p.write(files{"shop.py": strings.Replace(pyBase, upper.Replace(tc.old), upper.Replace(tc.fresh), 1) + pyLabel, "test_new.py": pyLabelTest})
				}
				p.prove()
				for index, options := range []Options{{}, {Detail: true}, {}, {Refresh: true}, {}} {
					report := p.challenge(options)
					p.expect(report, challenge.PartlyUnnoticed, "")
					found := ""
					for _, part := range report.Detail.Parts {
						if part.State == challenge.PartUnnoticed && !part.Beyond {
							found += part.Place() + ";"
						}
					}
					if found != place+";" {
						t.Errorf("step %d names %q, want %q", index, found, place)
					}
				}
			})
		}
	}
}

// Nobody has to test a refactoring, but it never looks worse than partly.
func TestRefactoringBesideATestedChange(t *testing.T) {
	t.Parallel()
	const old = "package v\n\nfunc Sum(a, b int) int { return a + b }\n\nfunc Twice(n int) int { return n + n }\n"
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "a.go": old, "a_test.go": goTest("Twice", "\tif Twice(2) != 4 {\n\t\tt.Fatal()\n\t}")})
	p.write(files{"a.go": strings.NewReplacer("a + b", "b + a + 1", "n + n", "2 * n").Replace(old), "b_test.go": goTest("Sum", "\tif Sum(1, 2) != 4 {\n\t\tt.Fatal()\n\t}")})
	p.prove()
	for range 3 {
		report := p.challenge(Options{Refresh: true})
		p.expect(report, challenge.PartlyUnnoticed, "")
	}
}
