package jsc

import (
	"fmt"
	"runtime/debug"
)

// Fault is a panic in a host function, answered to the script as the function's error: a
// fault in one call then ends the script that made it and not the process, with every other
// session and the connection to the device.
type Fault struct {
	Value any
	Stack []byte
}

func (f *Fault) Error() string {
	return fmt.Sprint("internal error: ", f.Value)
}

// OnFault, when set before any context runs, hears of every fault with its stack.
var OnFault func(*Fault)

// Guard runs a host function, or any call made for a script, and answers a panic in it as a
// Fault.
func Guard(run func() (any, error)) (result any, err error) {
	defer func() {
		if value := recover(); value != nil {
			fault := &Fault{Value: value, Stack: debug.Stack()}
			if OnFault != nil {
				OnFault(fault)
			}
			result, err = nil, fault
		}
	}()
	return run()
}
