package sqlitevec

// SetAfterScan replaces the hook that runs after a batch's rows were read
// and returns a function restoring it.
func SetAfterScan(hook func() error) (restore func()) {
	previous := afterScan
	afterScan = hook
	return func() { afterScan = previous }
}
