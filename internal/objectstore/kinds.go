package objectstore

import (
	"context"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// KindRequest is one kind's registration declaration: the slug with its
// optional metadata schema, declared indexes, constraints and governance
// facts. The service mints the row's identity and stamps the acting
// principal and the clock; the request declares the kind, never the row.
type KindRequest struct {
	Kind               objectmodel.KindSlug
	MetadataSchema     []byte
	DeclaredIndexes    []byte
	MaxSizeBytes       int64
	MediaFamilies      []objectmodel.MediaFamily
	MultipartHintBytes int64
	DefaultPolicyID    objectmodel.PolicyID
	RetentionClass     objectmodel.RetentionClass
}

// RegisterKind performs the authorization-gated registration write: it
// decides kind-register for the acting service principal, validates the
// declaration through the record's own contract, and inserts the kind row
// through the store inside one transaction. The audit is the authorization
// event — identity records every denial automatically — beside the row's own
// creator and timestamps, and the operation's log line; the lifecycle event
// log is the objects', and a kind is a system record, not an object.
func (s *Service) RegisterKind(ctx context.Context, req KindRequest) (objectmodel.KindRecord, error) {
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.KindRecord{}, err
	}
	_, _, store, _, err := s.live()
	if err != nil {
		return objectmodel.KindRecord{}, err
	}
	if _, err := s.decide(ctx, sec, identity.ActionKindRegister,
		identity.Resource{Shape: identity.ResourceTenant, Tenant: sec.Tenant()}); err != nil {
		return objectmodel.KindRecord{}, err
	}
	now := s.now()
	record := objectmodel.KindRecord{
		ID:                 objectmodel.NewKindID(),
		Kind:               req.Kind,
		MetadataSchema:     req.MetadataSchema,
		DeclaredIndexes:    req.DeclaredIndexes,
		MaxSizeBytes:       req.MaxSizeBytes,
		MediaFamilies:      req.MediaFamilies,
		MultipartHintBytes: req.MultipartHintBytes,
		DefaultPolicyID:    req.DefaultPolicyID,
		RetentionClass:     req.RetentionClass,
		State:              objectmodel.KindActive,
		CreatedBy:          sec.Principal(),
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := record.Validate(); err != nil {
		return objectmodel.KindRecord{}, faults.New(faults.CategoryValidation, codeKindInvalid, detailKindInvalid)
	}
	if err := s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.RegisterKind(ctx, r, record)
		return err
	}); err != nil {
		return objectmodel.KindRecord{}, err
	}
	s.logger.Info(ctx, eventKindRegistered)
	return record, nil
}
