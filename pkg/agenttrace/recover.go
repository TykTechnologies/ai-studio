package agenttrace

import (
	"fmt"
	"runtime"
	"strings"
)

// PanicError is a panic recovered while a capture event was processed. It names
// the panic's type and place only: its value can hold captured content.
type PanicError struct {
	Type string
	At   string // function and line
}

func (e *PanicError) Error() string { return "panic of type " + e.Type + " in " + e.At }

// RecoverEvent ends a panic in the work on one capture event and stores it in
// err as a PanicError, so that the worker goes on with the next event. Defer it
// directly.
func RecoverEvent(err *error) {
	if r := recover(); r != nil {
		*err = &PanicError{Type: fmt.Sprintf("%T", r), At: panicPlace()}
	}
}

// panicPlace is the innermost function below the panic that isn't the runtime's.
func panicPlace() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(0, pcs)])
	panicked := false
	for {
		f, more := frames.Next()
		if panicked && !strings.HasPrefix(f.Function, "runtime.") {
			return fmt.Sprintf("%s:%d", f.Function, f.Line)
		}
		panicked = panicked || f.Function == "runtime.gopanic"
		if !more {
			return "unknown"
		}
	}
}
