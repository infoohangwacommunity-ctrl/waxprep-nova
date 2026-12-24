package datalifecycle

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/pgstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// Migrations returns the datalifecycle's schema steps, versions 17 through
// 20, ordered by version: the versioned policy registry with its seeded
// system default, the append-only transition history and the
// per-object-ordered event log, the lineage edges, and the recovery
// records — each table born with its indexes and its row-level security
// walls in the same script. The composition root merges them into the one
// approved list, so the registry gate and the migration runner can never
// disagree about what the database should look like.
func Migrations() []persistence.Migration {
	return pgstore.Migrations()
}

// postgresStore builds the lifecycle store over the pool (the re-export
// wall's constructor behind NewPostgresStore).
func postgresStore(pool *persistence.Pool) (lifecyclemodel.Store, error) {
	return pgstore.New(pool)
}
