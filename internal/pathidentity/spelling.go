package pathidentity

import (
	"runtime"

	"golang.org/x/text/unicode/norm"
)

// CanonicalSpelling returns one spelling for names that the file system treats
// as one. macOS finds "Übersicht.md" under its composed and its decomposed
// form, and tools report either; Git reports the composed one. Elsewhere the
// two are different files and stay different.
func CanonicalSpelling(name string) string {
	if runtime.GOOS != "darwin" {
		return name
	}
	return norm.NFC.String(name)
}
