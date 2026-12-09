package main

import (
	"errors"
	"fmt"
	"os"
)

const (
	lockExclusive = iota + 1
	lockShared
)

var passthroughExec = execPassthrough

func isExecutableFile(path string) bool { return checkExecutableAccess(path) == nil }

func checkRegularFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s must be an executable regular file", path)
	}
	return nil
}

func acpExecStatus(err error) int {
	if errors.Is(err, os.ErrNotExist) {
		return 127
	}
	return 126
}
