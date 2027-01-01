package main

import (
	"os"
	"path/filepath"
)

// thisProgram is found once at the start, because it can't be asked reliably after the file is replaced.
var thisProgram = func() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p
}()
