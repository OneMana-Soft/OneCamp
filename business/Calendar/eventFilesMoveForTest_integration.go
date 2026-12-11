//go:build integration

package Calendar

// SetEventFilesMovePageForTest sets the rows one page of MoveEventFiles reads
// and writes (eventFilesMovePage, 100), so a test's few rows cross pages, and
// returns what puts it back. It exists only in the integration build, so no
// product code can reach it.
func SetEventFilesMovePageForTest(n int) (restore func()) {
	was := eventFilesMovePage
	eventFilesMovePage = n
	return func() { eventFilesMovePage = was }
}
