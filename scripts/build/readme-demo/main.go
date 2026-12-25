// Command readme-demo draws the animation of the README from a real run of
// `reconc demo`. Every sentence of the agent, the test, and Reconc is taken from
// that run; a sentence that the run does not print is an error.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"reconc.dev/reconc/internal/boundedio"
)

const (
	assetPath = "assets/demo/reconc-demo.svg"
	maxBytes  = 1 << 20
)

func main() {
	root := flag.String("root", ".", "repository root")
	check := flag.Bool("check", false, "fail if the committed animation is not the one this run gives")
	flag.Parse()
	if err := run(os.Stdin, *root, *check); err != nil {
		fmt.Fprintln(os.Stderr, "readme-demo:", err)
		os.Exit(1)
	}
}

func run(output io.Reader, root string, check bool) error {
	printed, err := io.ReadAll(io.LimitReader(output, maxBytes))
	if err != nil {
		return fmt.Errorf("read the output of reconc demo: %w", err)
	}
	image, err := draw(string(printed))
	if err != nil {
		return err
	}
	path := filepath.Join(root, filepath.FromSlash(assetPath))
	if !check {
		return os.WriteFile(path, image, 0o644)
	}
	committed, err := boundedio.ReadRegularFile(path, maxBytes)
	if err != nil {
		return err
	}
	if !bytes.Equal(committed, image) {
		return errors.New(assetPath + " is outdated; run scripts/build/draw-demo.sh")
	}
	return nil
}
