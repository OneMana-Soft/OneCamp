//go:build integration

package Calendar

import "time"

// SetSyncSettleForTest sets how far a sync token's watermark stays behind
// the read (syncSettle, five minutes), so a test can sleep past it, and
// returns what puts it back. It exists only in the integration build, so no
// product code can reach it.
func SetSyncSettleForTest(d time.Duration) (restore func()) {
	was := syncSettle
	syncSettle = d
	return func() { syncSettle = was }
}
