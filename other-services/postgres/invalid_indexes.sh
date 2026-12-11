#!/bin/sh
# Every INVALID index in the app's database, and the repair for each one.
#
#   PSQL="<psql against the app database>" [REPAIR_IN="<command>"] [RECHECK="<command>"] invalid_indexes.sh <migrations dir>
#   invalid_indexes.sh --list <migrations dir>
#
# WHY (V-1359). A migration that builds an index CONCURRENTLY runs outside a
# transaction (-- no-transaction), so a build that stops half way (a lock wait,
# a cancel, a crash, duplicate rows under a UNIQUE index) leaves the index in
# place and INVALID: Postgres keeps it up to date but no query uses it. The
# rerun's IF NOT EXISTS sees the name and skips it, sqlx records the migration
# as applied, and nothing said so. migrate_up (the install and update) and
# migrate_server_up (our servers) end in this check, so they stop here instead,
# naming the index, the migration that builds it, and the repair.
#
# EVERY INVALID index, not a list of names: a new CONCURRENTLY migration is
# covered without an edit here. The migration files are read only to name the
# one that builds an index (--list; helpers/concurrentIndexGuard_test.go holds
# every CONCURRENTLY migration to naming its index so this can).
#
# STOP, never repair. Whatever stopped the build (duplicate rows, a lock
# holder) may still be there, and REINDEX CONCURRENTLY waits on every open
# transaction, so the operator runs the printed repair and this check again.
# An index being built right now is INVALID too; it is named as such, with its
# builder's pid, to wait for. A psql that fails, or prints nothing, is a
# failure: the check never reports clean without having read the database.
#
# PSQL runs psql against the app database (the Makefiles: compose exec into the
# postgres container as the database user, as their q() does); its words are
# split by the shell, as theirs are. It is NEVER PRINTED, and carries no URL or
# password: a command line is in the process list, and a repair line printed
# it to the terminal (CR-636 F1). REPAIR_IN is the command that runs SQL there
# for the operator (the Makefiles: make psql, make migrate_server_psql), so a
# repair line is that command given the SQL, runnable exactly as printed.
# This script reads no settings of the install itself.
set -u

# repair <SQL>: the repair line. REPAIR_IN given the SQL (quoted for the
# shell, and each $ doubled for make, which expands a command-line value
# before its recipe sees it), or without REPAIR_IN the SQL alone, for psql on
# the app database (make never reads that line, so its $ stays single).
repair() {
	if [ -n "${REPAIR_IN:-}" ]; then
		echo "          repair:   $REPAIR_IN SQL='$(printf '%s' "$1" | sed -e 's/\$/$$/g' -e "s/'/'\\\\''/g")'"
	else
		echo "          repair (SQL, in psql on the app database):   $1"
	fi
}

# list <dir>: "<file> <index>" for each CREATE [UNIQUE] INDEX CONCURRENTLY in
# <dir>/*.up.sql. Comments are dropped first and the statement may span lines.
# The name is the word before ON; a statement that gives none prints nothing.
list() {
	for f in $(grep -l -i -E 'INDEX[[:space:]]+CONCURRENTLY' "$1"/*.up.sql 2>/dev/null); do
		sed 's/--.*//' "$f" | tr '\n' ' ' \
			| grep -o -i -E 'CREATE[[:space:]]+(UNIQUE[[:space:]]+)?INDEX[[:space:]]+CONCURRENTLY[[:space:]]+(IF[[:space:]]+NOT[[:space:]]+EXISTS[[:space:]]+)?[A-Za-z0-9_."]+[[:space:]]+ON[[:space:]]' \
			| awk -v f="$f" '{ n = $(NF - 1); gsub(/"/, "", n); sub(/.*\./, "", n); print f, n }'
	done
}

if [ "${1:-}" = "--list" ]; then
	[ -d "${2:-}" ] || { echo "usage: $0 --list <migrations dir>"; exit 2; }
	list "$2"
	exit 0
fi

dir=${1:-}
[ -d "$dir" ] || { echo "usage: PSQL=\"psql ...\" $0 <migrations dir>"; exit 2; }
[ -n "${PSQL:-}" ] || { echo "    FAIL  PSQL is not set, so no index was checked"; exit 1; }

# One row per INVALID index: its qualified name, its bare name, its table, and
# the pid building it now ("-" when nothing is). A REINDEX CONCURRENTLY's
# transient copy (_ccnew, or _ccold once swapped) is reported against the
# original, so it is matched by table.
query=$(cat <<'SQL'
SELECT format('%I.%I', n.nspname, c.relname), c.relname, t.relname,
       coalesce((SELECT p.pid::text FROM pg_stat_progress_create_index p
                 WHERE p.datname = current_database()
                   AND (p.index_relid = i.indexrelid
                        OR (p.relid = i.indrelid AND c.relname ~ '_cc(new|old)[0-9]*$'))
                 LIMIT 1), '-')
FROM pg_index i
JOIN pg_class c ON c.oid = i.indexrelid
JOIN pg_class t ON t.oid = i.indrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE NOT i.indisvalid
  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND n.nspname !~ '^pg_toast'
ORDER BY 1
SQL
)

# The last row is a marker, so a PSQL that exits 0 having printed nothing (the
# wrong command, a database that isn't there) fails here instead of passing.
out=$($PSQL -X -v ON_ERROR_STOP=1 -qtA -F ' ' -c "$query" -c "SELECT 'checked'" < /dev/null) \
	&& [ "$(printf '%s\n' "$out" | tail -n 1)" = checked ] \
	|| { echo "    FAIL  could not read the indexes from the database (is postgres up?), so none was checked"; exit 1; }
rows=$(printf '%s\n' "$out" | sed '$d')

if [ -z "$rows" ]; then
	echo "    ok    no INVALID index"
	exit 0
fi

built=$(list "$dir")
printf '%s\n' "$rows" | while read -r qualified index table pid; do
	if [ "$pid" != "-" ]; then
		echo "    FAIL  index $qualified on $table is being built now (pid $pid): wait for it to finish, then run the check again"
		continue
	fi
	files=$(printf '%s\n' "$built" | awk -v i="$index" '$2 == i { printf "%s%s", s, $1; s = " " }')
	echo "    FAIL  index $qualified on $table is INVALID: its CONCURRENTLY build stopped half way, so no query uses it"
	# The names Postgres gives a REINDEX CONCURRENTLY's copy, as the query's
	# _cc(new|old)[0-9]*$: an app index merely containing _ccnew is rebuilt.
	case "$index" in
	*_ccnew | *_ccnew[0-9]* | *_ccold | *_ccold[0-9]*)
		echo "          left by a REINDEX CONCURRENTLY that stopped; the index it was rebuilding is listed on its own if it needs one"
		repair "DROP INDEX CONCURRENTLY $qualified;"
		;;
	*)
		echo "          built by: ${files:-no migration in $dir (made by hand?)}"
		repair "REINDEX INDEX CONCURRENTLY $qualified;"
		echo "          if that fails, its error says why (duplicate rows under a UNIQUE index, a lock held): fix that, then repair again"
		;;
	esac
done
echo "    run each repair line as printed, one at a time (a CONCURRENTLY statement runs alone, outside a transaction)"
echo "    then run the check again: ${RECHECK:-this script}"
exit 1
