//go:build bindings

package main

// generatingBindings is true while Wails builds this program only to read the bound methods
// ("Generating bindings" in `wails dev` / `wails build`). No database or folders are needed then.
const generatingBindings = true
