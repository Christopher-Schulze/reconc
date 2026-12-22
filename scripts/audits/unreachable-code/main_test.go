package main

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestUnreachableEverywhereKeepsWhatOneSystemUses(t *testing.T) {
	reports := make([][]deadPackage, 3)
	for index, body := range []string{
		`[{"Path":"m/lock","Funcs":[{"Name":"Lock","Position":{"File":"lock_unix.go","Line":3}},{"Name":"unixOnly","Position":{"File":"lock_unix.go","Line":9}}]}]`,
		`[{"Path":"m/lock","Funcs":[{"Name":"Lock","Position":{"File":"lock_unix.go","Line":3}},{"Name":"unixOnly","Position":{"File":"lock_unix.go","Line":9}}]}]`,
		`[{"Path":"m/lock","Funcs":[{"Name":"Lock","Position":{"File":"lock_windows.go","Line":5}}]},{"Path":"m/other","Funcs":[{"Name":"unixOnly","Position":{"File":"other.go","Line":1}}]}]`,
	} {
		if err := json.Unmarshal([]byte(body), &reports[index]); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"lock_windows.go:5: m/lock.Lock"}
	if got := unreachableEverywhere(reports); !slices.Equal(got, want) {
		t.Fatalf("unreachable functions = %v, want %v", got, want)
	}
}
