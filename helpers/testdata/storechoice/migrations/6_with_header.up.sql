-- store-choice: a ledger's totals by day, summed in SQL | dgraph-checked: Comment, User (no ledger type or predicate)
ALTER TABLE ledgers ADD COLUMN day date;
