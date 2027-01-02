package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// helperKey covers the scripts with which Reconc reads a project: they get a question in a file
// and write the answer into another one beside it. isHelper tells whether the call is one.
func helperKey(arguments []string) (digest, output string, isHelper bool, err error) {
	files := arguments
	if len(files) == 4 && files[0] == "-I" {
		files = files[1:]
	}
	if len(files) != 3 || !slices.Contains([]string{"behavior.cjs", "behavior.py", "entry.py"}, filepath.Base(files[0])) ||
		filepath.Base(files[1]) != "question.json" || filepath.Base(files[2]) != "answer.json" ||
		filepath.Dir(files[0]) != filepath.Dir(files[1]) || filepath.Dir(files[0]) != filepath.Dir(files[2]) {
		return "", "", false, nil
	}
	key := sha256.New()
	// The directory has another name each time and none of the files holds it.
	fmt.Fprintf(key, "helper 1 %q %t\n", filepath.Base(files[0]), len(files) != len(arguments))
	scriptEnvironment(key)
	for _, file := range files[:2] {
		content, err := fileDigest(file)
		if err != nil {
			return "", "", true, err
		}
		fmt.Fprintln(key, content)
	}
	// The parser of TypeScript belongs to the project.
	for above := os.Getenv("RECONC_RESOLVE_FROM"); filepath.IsAbs(above); above = filepath.Dir(above) {
		manifest := filepath.Join(above, "node_modules", "typescript", "package.json")
		if content, err := fileDigest(manifest); err == nil {
			fmt.Fprintf(key, "%q %s\n", manifest, content)
		}
		if above == filepath.Dir(above) {
			break
		}
	}
	return hex.EncodeToString(key.Sum(nil)[:20]), files[2], true, nil
}

// helperAnswered tells that the helper wrote its answer and had nothing else to say.
func helperAnswered(found answer, output string) bool {
	_, err := os.Lstat(output)
	return err == nil && found.Exit == 0 && len(found.Stdout)+len(found.Stderr) == 0
}
