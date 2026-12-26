package core

// KeepNewest is for the tests of rotating backups.
func KeepNewest(dir string) error { return keepNewest(dir) }

// SaveSQLite is for the tests of replacing a snapshot.
func SaveSQLite(app *App, root, file string) error { return app.saveSQLite(root, file) }
