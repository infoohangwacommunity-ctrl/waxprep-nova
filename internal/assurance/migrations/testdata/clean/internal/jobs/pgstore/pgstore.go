package pgstore

// sqlProbe is the fixture's one store statement: it names only the owner's
// table.
const sqlProbe = `SELECT id FROM probe_records WHERE id = $1`

// migrationProbeV1 is the fixture's one migration step.
const migrationProbeV1 = `CREATE TABLE probe_records (id integer PRIMARY KEY)
CREATE INDEX probe_records_id ON probe_records (id)`

// migrationProbeV2 is the fixture's integrity step, the ALTER TABLE shape
// the real Stage 06 integrity migrations take: it changes only the owner's
// own table.
const migrationProbeV2 = `ALTER TABLE probe_records ADD CONSTRAINT probe_records_id CHECK (id >= 0)`
