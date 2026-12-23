package pgstore

// sqlProbe is the fixture's one store statement: it names only the owner's
// table.
const sqlProbe = `SELECT id FROM probe_records WHERE id = $1`

// migrationProbeV1 is the fixture's one migration step.
const migrationProbeV1 = `CREATE TABLE probe_records (id integer PRIMARY KEY)
CREATE INDEX probe_records_id ON probe_records (id)`
