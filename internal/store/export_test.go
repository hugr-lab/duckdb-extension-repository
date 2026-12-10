package store

import "context"

// MigrateTo applies the migrations up to level; for migration tests.
func MigrateTo(ctx context.Context, s *Store, level int) error {
	ms, err := loadMigrations(s.d.Name)
	if err != nil {
		return err
	}
	for {
		applied, err := s.migrateOne(ctx, ms[:level])
		if err != nil || !applied {
			return err
		}
	}
}

// CheckAs is Check for a binary at an older schema level; for migration tests (its min_reader).
func CheckAs(ctx context.Context, s *Store, level int) error {
	return s.checkLevel(ctx, level)
}

// QueryStrings reads one string column in a transaction; for migration tests.
func QueryStrings(ctx context.Context, t *Tx, q string, args ...any) ([]string, error) {
	return t.strings(ctx, q, args...)
}

// SetReleaseSourcesChunk sets how many ids one ReleaseSources query names, until the returned func
// restores it.
func SetReleaseSourcesChunk(n int) (restore func()) {
	old := releaseSourcesChunk
	releaseSourcesChunk = n
	return func() { releaseSourcesChunk = old }
}

// SetSourceStatsChunk sets how many sources one SourceDownloads statement names, until the returned
// func restores it.
func SetSourceStatsChunk(n int) (restore func()) {
	old := sourceStatsChunk
	sourceStatsChunk = n
	return func() { sourceStatsChunk = old }
}

// SetAfterDecisionRead sets a hook run between SetDecision's read of the decision it replaces and
// its write (spec 0041), until the returned func clears it.
func SetAfterDecisionRead(f func(t *Tx, exec func(q string, args ...any) error)) (restore func()) {
	afterDecisionRead = func(t *Tx) {
		f(t, func(q string, args ...any) error { _, err := t.exec(context.Background(), q, args...); return err })
	}
	return func() { afterDecisionRead = nil }
}

// LastBeforeClean is the last schema level a store holding upstreams, publishers or builds reaches:
// migration 0064 refuses it (spec 0053: clean stores only); for migration tests of earlier levels.
const LastBeforeClean = 63
