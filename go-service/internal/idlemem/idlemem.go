// Package idlemem gives a supervisor's startup memory back to the system. Only
// a process that from then on merely waits for its child (ac2 -managed and
// ac2-updater run) calls it; the serving backend never does.
package idlemem

import (
	"runtime"
	"runtime/debug"
	"time"
)

// Ended names what ended a Wait.
type Ended int

const (
	Stopped       Ended = iota // the stop channel
	ChildEnded                 // the supervised child
	DatabaseEnded              // the database beside it
)

// settleDelay is when a child has written its startup output and the
// supervisor is idle: what it touched until then is given back too.
var settleDelay = 15 * time.Second

var trim = Trim // replaced by tests

// Wait is a supervisor's idle wait. It trims now, once more after settleDelay,
// and returns as soon as stop closes or a process ends, with that process's
// error. A supervisor without a database passes nil for it.
func Wait(stop <-chan struct{}, child, database <-chan error) (Ended, error) {
	trim()
	settled := time.NewTimer(settleDelay)
	defer settled.Stop()
	for {
		select {
		case <-settled.C: // fires once
			trim()
		case <-stop:
			return Stopped, nil
		case err := <-child:
			return ChildEnded, err
		case err := <-database:
			return DatabaseEnded, err
		}
	}
}

// Trim collects the startup garbage, returns the freed pages and, on Windows,
// empties the working set. It is best effort: nothing in it can fail the
// caller, and it may be called again after each child start.
func Trim() {
	debug.SetGCPercent(25)
	runtime.GC()
	debug.FreeOSMemory()
	trimWorkingSet()
}
