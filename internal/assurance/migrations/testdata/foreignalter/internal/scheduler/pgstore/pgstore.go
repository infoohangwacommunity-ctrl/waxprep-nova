package pgstore

// sqlAlterProbe changes another owner's table's shape: the ownership rule
// must refuse an ALTER TABLE exactly as it refuses a read, because the
// Stage 06 integrity migrations are ALTER TABLE statements — the clause that
// adds constraints is the clause the gate most needs to check.
const sqlAlterProbe = `ALTER TABLE probe_records ADD CONSTRAINT probe_records_state CHECK (state IN ('a', 'b'))`

// sqlTruncateProbe empties another owner's table: the same rule for the
// clause that removes every row without a WHERE to re-check.
const sqlTruncateProbe = `TRUNCATE TABLE probe_records`
