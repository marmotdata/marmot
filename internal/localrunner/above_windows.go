package localrunner

// checkAbove checks nothing on Windows, where access is governed by ACLs the installer sets.
func checkAbove(string) error { return nil }
