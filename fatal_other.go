//go:build !windows

package main

// showFatalError is a no-op outside Windows: the terminal already shows the error.
func showFatalError(string) {}
