package cli

import (
	"os"
	"os/exec"
)

// hookWorkerBinary is the file a worker was started from. A host keeps one
// worker for a whole session, so an upgrade puts another file at that path
// while the worker runs.
type hookWorkerBinary struct {
	path string
	info os.FileInfo
}

func startedHookWorkerBinary() hookWorkerBinary {
	path, err := exec.LookPath(os.Args[0])
	if err != nil {
		return hookWorkerBinary{}
	}
	info, err := os.Stat(path)
	if err != nil {
		return hookWorkerBinary{}
	}
	return hookWorkerBinary{path: path, info: info}
}

func (binary hookWorkerBinary) replaced() bool {
	if binary.info == nil {
		return false
	}
	info, err := os.Stat(binary.path)
	return err == nil && !os.SameFile(binary.info, info)
}

// restartWhenReplaced continues the worker as the new release: same process,
// same pipes, so the host notices nothing. Without a new file, or when it
// cannot run, the worker keeps serving.
func (binary hookWorkerBinary) restartWhenReplaced() {
	awaitHookWorkerFrame()
	if binary.replaced() {
		restartHookWorker(binary.path)
	}
}
