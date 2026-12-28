package main

import "golang.org/x/sys/windows"

// An administrator may run this program from a folder where others write (the desktop
// app's install). Windows' own libraries load others by name, first from beside it.
func init() {
	if err := windows.SetDefaultDllDirectories(windows.LOAD_LIBRARY_SEARCH_SYSTEM32); err != nil {
		panic(err)
	}
}
