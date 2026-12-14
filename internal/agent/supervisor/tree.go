package supervisor

import "sync"

// procTree is a child's process tree as the supervisor can stop it.
type procTree interface {
	// stop ends the child and its descendants.
	stop() error
	// close releases the tree; descendants still running end with it
	// where the platform ties them to the tree.
	close()
}

// treeRef hands the tree from the launching goroutine to cmd.Cancel, which
// os/exec may call from its own goroutine.
type treeRef struct {
	mu sync.Mutex
	t  procTree
}

func (r *treeRef) set(t procTree) {
	r.mu.Lock()
	r.t = t
	r.mu.Unlock()
}

func (r *treeRef) get() procTree {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.t
}
