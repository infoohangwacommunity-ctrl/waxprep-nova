package objectstore

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/pgstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// Migrations returns the objectstore's schema steps, versions 13 through
// 16, ordered by version: the kind registry and the blob table, the object
// records and their version chains, the attachment bindings and transfer
// sessions, and the integrity-check trail — each table born with its
// indexes and its row-level security walls in the same script. The
// composition root merges them into the one approved list, so the registry
// gate and the migration runner can never disagree about what the database
// should look like.
func Migrations() []persistence.Migration {
	return pgstore.Migrations()
}

// postgresStore builds the metadata store over the pool (the re-export
// wall's constructor behind NewPostgresStore).
func postgresStore(pool *persistence.Pool) (objectmodel.Store, error) {
	return pgstore.New(pool)
}
