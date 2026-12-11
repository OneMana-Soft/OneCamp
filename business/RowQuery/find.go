package business

// A view's find (searchSQL) through the rows' trigram index, migrations 639
// (data_table_row_text, pg_trgm) and 641 (the index, built CONCURRENTLY)
// (airtable-16, V-521). Where the index is missing or invalid (its build
// failed, or someone dropped it), every find reads the rows, as before it:
// the same rows, slower. The server says so once, when its repair sweep
// first runs at start, so an operator knows why a find on a big table is
// slow.

import (
	"context"
	"sync"

	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
)

// findUnindexedSays is what the server logs when the find's index is missing
// or invalid, and how an operator mends it. Running the migrations again
// never does: the server starts only once 641 is recorded, and a rerun
// after a build that stopped half way is recorded too, because IF NOT
// EXISTS skips the INVALID index it left (CODE-REVIEWER-875). make
// check_indexes names an invalid index and prints its repair, a make psql
// line to run as printed (V-1359); a missing one is built by 641's own
// statement.
const findUnindexedSays = "business/RowQuery: the rows' find index (idx_table_rows_find, migration 641) is missing or invalid, " +
	"so a view's find reads every row of its table. Running the migrations again won't mend it. " +
	"If it is invalid (its CONCURRENTLY build stopped half way): run make check_indexes, which names it and prints its repair, " +
	"make psql SQL='REINDEX INDEX CONCURRENTLY public.idx_table_rows_find;'; run that line, then make check_indexes again. " +
	"If it is missing: make psql < migrations/641_table_row_find_index.up.sql"

// findChecked makes the check once a process.
var findChecked sync.Once

// sayIfFindUnindexed logs, once, that finds read every row because the
// find's index is missing.
func sayIfFindUnindexed(ctx context.Context) {
	findChecked.Do(func() {
		ok, err := model.FindIndexed(ctx)
		switch {
		case err != nil:
			helpers.LogWarnWithContext(ctx, "business/RowQuery: couldn't check for the find's index (idx_table_rows_find): %v", err)
		case !ok:
			helpers.LogWarnWithContext(ctx, "%s", findUnindexedSays)
		}
	})
}
