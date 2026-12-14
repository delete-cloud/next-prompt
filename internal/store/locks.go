package store

import (
	"os"
)

func (a App) EvaluationLock(name string) (*os.File, error) {
	return a.AcquireLock("." + name + ".lock")
}

func (a App) LockRuntime() (*os.File, error) {
	return a.AcquireLock(".next-prompt-runtime.lock")
}
