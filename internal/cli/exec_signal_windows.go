package cli

import "os"

// execSignals end a command that runs under `reconc exec`. The console sends an
// interrupt to the command itself.
var execSignals = []os.Signal{os.Interrupt}
