package main

import (
	"fmt"
	"os"
	"time"
)

// logger mimics the Python logging format:
// "2021-10-14 07:17:20,002 - consul_to_json - INFO - message"
type logger struct {
	debug bool
}

func (l *logger) emit(level, format string, args ...any) {
	now := time.Now()
	ts := fmt.Sprintf("%s,%03d", now.Format("2006-01-02 15:04:05"), now.Nanosecond()/1e6)
	fmt.Fprintf(os.Stderr, "%s - consul_to_json - %s - %s\n", ts, level, fmt.Sprintf(format, args...))
}

func (l *logger) Debugf(format string, args ...any) {
	if l.debug {
		l.emit("DEBUG", format, args...)
	}
}
func (l *logger) Infof(format string, args ...any)     { l.emit("INFO", format, args...) }
func (l *logger) Warnf(format string, args ...any)     { l.emit("WARNING", format, args...) }
func (l *logger) Errorf(format string, args ...any)    { l.emit("ERROR", format, args...) }
func (l *logger) Criticalf(format string, args ...any) { l.emit("CRITICAL", format, args...) }

// fatalError carries an exit code; main() logs it and exits.
type fatalError struct {
	code int
	msg  string
}

func (e *fatalError) Error() string { return e.msg }

func fatalf(format string, args ...any) error {
	return &fatalError{code: 2, msg: fmt.Sprintf(format, args...)}
}
