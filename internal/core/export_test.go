package core

// KeepNewest is for the tests of rotating backups.
func KeepNewest(dir string) error { return keepNewest(dir) }
