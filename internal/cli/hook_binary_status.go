package cli

import (
	"fmt"
	"io"
	"slices"

	reconbootstrap "reconc.dev/reconc/internal/bootstrap"
	"reconc.dev/reconc/internal/hooks"
)

// olderHookBinary says that the hooks of a repository run a binary of its own that is
// older than this build, and how it is renewed. It is empty otherwise.
func olderHookBinary(repo, version string) string {
	path, theirs, older := hooks.OlderRepositoryBinary(repo, version)
	if !older {
		return ""
	}
	advice := "replace it, or delete it so that they run the installed reconc"
	if receipt, err := reconbootstrap.LoadRepositoryReceipt(repo); err != nil && reconbootstrap.HasRecordedSetup(repo) || err == nil &&
		slices.ContainsFunc(receipt.ManagedFiles, func(file reconbootstrap.ManagedFile) bool { return file.Path == path }) {
		advice = "`reconc init` renews it"
	}
	return fmt.Sprintf("the hooks run %s, which is Reconc %s and older than this build; %s", path, theirs, advice)
}

func writeHookBinaryStatus(output io.Writer, binary *hooks.WrapperBinaryStatus) error {
	if binary == nil {
		return nil
	}
	if binary.Path != "" {
		if _, err := fmt.Fprintf(output, "  runtime binary: %s (source=%s version=%s)\n", binary.Path, binary.Source, binary.Version); err != nil {
			return err
		}
	}
	if binary.Error != "" {
		_, err := fmt.Fprintf(output, "  runtime binary inspection: %s\n", binary.Error)
		return err
	}
	return nil
}
