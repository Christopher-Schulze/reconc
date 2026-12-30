package usercli

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/lazyregexp"
	skillbundle "reconc.dev/reconc/skills/reconc"
)

const (
	maxInstallDirectoryEntries = 1 << 14
	// leftoverLifetime exceeds every download of a candidate, which no lock covers.
	leftoverLifetime = 24 * time.Hour
)

var (
	binaryBackupName    = lazyregexp.New(`^\.reconc-backup-[0-9]+\.private$`)
	binaryCandidateName = lazyregexp.New(`^\.reconc-update-[0-9]+\.candidate$`)
	skillStageName      = lazyregexp.New(`^\.reconc-skill-stage-[0-9]+$`)
	skillBackupName     = lazyregexp.New(`^\.reconc-skill-backup-[0-9]+$`)
)

// removeInterrupted removes what killed installations left beside the program, its skill,
// and its receipt. It runs after a complete installation, and under the receipt lock, so
// nothing of it is needed anymore. What it cannot remove goes with the next installation.
// previous is the receipt from before, or nil.
func removeInterrupted(paths receiptPaths, current, previous *Receipt) {
	_ = withReceiptLock(paths, func() error {
		each := func(directory string, visit func(path string, entry os.DirEntry)) {
			entries, err := boundedio.ReadDirNoSymlink(directory, maxInstallDirectoryEntries)
			if err != nil {
				return
			}
			for _, entry := range entries {
				visit(filepath.Join(directory, entry.Name()), entry)
			}
		}
		each(filepath.Dir(current.BinaryPath), func(path string, entry os.DirEntry) {
			name := entry.Name()
			if entry.Type().IsRegular() && (atomicfile.IsTemporaryName(filepath.Base(current.BinaryPath), name) || binaryBackupName.MatchString(name) ||
				binaryCandidateName.MatchString(name) && abandoned(entry)) {
				_ = os.Remove(path)
			}
		})
		each(paths.directory, func(path string, entry os.DirEntry) {
			if entry.Type().IsRegular() && atomicfile.IsTemporaryName(receiptFileName, entry.Name()) {
				_ = os.Remove(path)
			}
		})
		if current.Skill == nil {
			return nil
		}
		each(filepath.Dir(current.Skill.Path), func(path string, entry os.DirEntry) {
			switch {
			case !entry.IsDir():
			case skillStageName.MatchString(entry.Name()):
				_ = os.RemoveAll(path)
			case skillBackupName.MatchString(entry.Name()):
				// It holds the skill that the interrupted installation replaced. If that is
				// not certain, an error may just have told the user to look at it.
				backup := filepath.Join(path, skillbundle.Name)
				if _, err := os.Lstat(backup); errors.Is(err, os.ErrNotExist) || abandoned(entry) ||
					previous != nil && previous.Skill != nil && verifySkillTree(backup, previous.Skill.Files) == nil {
					_ = os.RemoveAll(path)
				}
			}
		})
		return nil
	})
}

func abandoned(entry os.DirEntry) bool {
	info, err := entry.Info()
	return err == nil && time.Since(info.ModTime()) > leftoverLifetime
}
