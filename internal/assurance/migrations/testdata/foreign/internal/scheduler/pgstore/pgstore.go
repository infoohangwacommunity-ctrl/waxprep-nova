package pgstore

// sqlProbe names another owner's table: the ownership rule must refuse it.
const sqlProbe = `SELECT id FROM probe_records WHERE id = $1`
