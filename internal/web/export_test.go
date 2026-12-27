package web

import "context"

// CellOf is what the export writes for a text.
func CellOf(text string) string { return cell(text) }

// LocalPathOf is where a sign in goes.
func LocalPathOf(path string) string { return localPath(path) }

// FileNameOf is the name of a file with entries.
func FileNameOf(name string) string { return fileName(name) }

// PasswordFits tells whether a password fits a stored hash.
func PasswordFits(stored, password string) (bool, error) { return matches(stored, password) }

// Turns is the line in which passwords wait.
type Turns struct{ turns }

// Take waits for a turn.
func (t *Turns) Take(ctx context.Context, tried float64) bool { return t.take(ctx, tried) }

// Leave ends a turn.
func (t *Turns) Leave() { t.leave() }

// Waiting tells how many are in the line.
func (t *Turns) Waiting() int {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	return len(t.waiting)
}

// Occupy takes the turn of strangers, as if a password was checked until the result is called.
func (w *Web) Occupy(ctx context.Context) (leave func(), taken bool) {
	return w.guessing.leave, w.guessing.take(ctx, 0)
}
