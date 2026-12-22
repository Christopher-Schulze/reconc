package tasklifecycle

// Recover rolls an interrupted transaction back only when every touched file
// still equals the recorded before or after image. Any external edit causes a
// fail-closed conflict instead of being overwritten.
func Recover(repoRoot string) error {
	_, err := RecoverIfNeeded(repoRoot)
	return err
}
