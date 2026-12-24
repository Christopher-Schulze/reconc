package cli

// Windows cannot replace the image of a process, and it keeps a running
// executable from being replaced in the first place.
func restartHookWorker(string) {}
