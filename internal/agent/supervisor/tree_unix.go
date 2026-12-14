//go:build !windows

package supervisor

import "os"

// newProcTree: on unix a stop keeps signalling the child alone (it stops
// its own children on SIGTERM), so there is no tree to hold.
func newProcTree(*os.Process) (procTree, error) { return nil, nil }
