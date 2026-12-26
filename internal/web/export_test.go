package web

// CellOf is what the export writes for a text.
func CellOf(text string) string { return cell(text) }

// LocalPathOf is where a sign in goes.
func LocalPathOf(path string) string { return localPath(path) }

// FileNameOf is the name of a file with entries.
func FileNameOf(name string) string { return fileName(name) }

// PasswordFits tells whether a password fits a stored hash.
func PasswordFits(stored, password string) (bool, error) { return matches(stored, password) }
