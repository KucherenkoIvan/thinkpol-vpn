package main

import "golang.org/x/sys/windows"

// The desktop app has an administrator run this program from the folder it was
// unpacked in, where others may write. This program asks for its libraries in
// System32, and those then load others by their bare names, which would be looked
// for beside the program first.
func init() {
	if err := windows.SetDefaultDllDirectories(windows.LOAD_LIBRARY_SEARCH_SYSTEM32); err != nil {
		panic(err)
	}
}
