//go:build !unix

package testtemp

// RealToolsEnv turns the stand-in for the linker off when it is set.
const RealToolsEnv = "RECONC_TEST_REAL_GO_TOOLS"

func reuseGoTools(string) error { return nil }

func boundStore() error { return nil }
