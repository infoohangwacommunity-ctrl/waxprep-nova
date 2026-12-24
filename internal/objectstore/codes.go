package objectstore

// Objectstore fault codes, fixed technical identifiers (the STORE-* domain,
// decision D-list of the Stage 08 research Part 16). Details are fixed
// technical sentences that never carry content, credentials or provider
// message text.
const (
	codeProviderUnavailable = "STORE-PROVIDER-UNAVAILABLE"
	codeProviderConfig      = "STORE-PROVIDER-CONFIG-INVALID"
	codeHashMismatch        = "STORE-HASH-MISMATCH"
	codeSizeExceeded        = "STORE-SIZE-EXCEEDED"
	codeMediaForbidden      = "STORE-MEDIA-FORBIDDEN"
	codeQuotaExceeded       = "STORE-QUOTA-EXCEEDED"
	codeKeyNotFound         = "STORE-KEY-NOT-FOUND"
	codeTransferExpired     = "STORE-TRANSFER-EXPIRED"
	codeIdempotencyConflict = "STORE-IDEMPOTENCY-CONFLICT"
	codeRefcountDrift       = "STORE-REFCOUNT-DRIFT"
	codePresignInvalid      = "STORE-PRESIGN-INVALID"
	codeArchived            = "STORE-ARCHIVED"
	codeProviderState       = "STORE-PROVIDER-STATE"

	codeNoContext      = "STORE-NO-CONTEXT"
	codeDenied         = "STORE-DENIED"
	codeWrongTenant    = "STORE-WRONG-TENANT"
	codeKindUnknown    = "STORE-KIND-UNKNOWN"
	codeKindDeprecated = "STORE-KIND-DEPRECATED"
	codeNilSettings    = "STORE-NIL-SETTINGS"
	codeNilScope       = "STORE-NIL-SCOPE"
	codeNilLogger      = "STORE-NIL-LOGGER"
	codeNilPool        = "STORE-NIL-POOL"
	codeNilMeter       = "STORE-NIL-METER"
	codeNilDecider     = "STORE-NIL-DECIDER"
	codeNilProvider    = "STORE-NIL-PROVIDER"
	codeNilStore       = "STORE-NIL-STORE"
	codeNilAccess      = "STORE-NIL-ACCESS"
	codeNilNow         = "STORE-NIL-NOW"
	codeKeyResolution  = "STORE-KEY-RESOLUTION"
	codeCredentialBad  = "STORE-CREDENTIAL-BAD"
	codeInstrumentInit = "STORE-INSTRUMENT-INIT"
	codeStartState     = "STORE-START-STATE"
	codeSessionUnknown = "STORE-SESSION-UNKNOWN"
	codeSessionState   = "STORE-SESSION-STATE"
	codeUploadRange    = "STORE-UPLOAD-RANGE"
	codeObjectUnknown  = "STORE-OBJECT-UNKNOWN"
	codeTransferDecode = "STORE-TRANSFER-DECODE"
)

// Fixed detail sentences. A rejected upload's bytes, a wrong tenant's name,
// a provider's message text — none of it ever reaches a detail.
const (
	detailProviderUnavailable = "the storage provider could not be reached or refused the operation"
	detailProviderConfig      = "the storage provider configuration is incomplete or invalid"
	detailHashMismatch        = "the computed content hash does not match the declared hash"
	detailSizeExceeded        = "the object exceeds the size ceiling in force"
	detailMediaForbidden      = "the sniffed content family is outside the kind's allowed families"
	detailQuotaExceeded       = "the tenant storage quota is exhausted"
	detailKeyNotFound         = "the requested encryption key material is not available"
	detailTransferExpired     = "the transfer session's staging window has expired"
	detailIdempotencyConflict = "the request contradicts the already-recorded facts"
	detailRefcountDrift       = "the blob reference counts do not agree with the version rows"
	detailPresignInvalid      = "the capability token is not valid for this redemption"
	detailArchived            = "the object is archived and must be restored before its bytes are served"
	detailProviderState       = "the storage provider is not in the state the configuration requires"
	detailNoContext           = "the operation requires a security context"
	detailDenied              = "the security context is not permitted this operation"
	detailWrongTenant         = "the requested tenant does not match the security context"
	detailKindUnknown         = "no kind is registered with the slug"
	detailKindDeprecated      = "the kind is deprecated and refuses new writes"
	detailSessionUnknown      = "no transfer session is known with the identity"
	detailSessionState        = "the transfer session is in the wrong state for the operation"
	detailUploadRange         = "the part number or byte range is outside the session"
	detailObjectUnknown       = "no object is visible with the identity"
	detailKeyResolution       = "the objectstore key material could not be resolved from the vault"
	detailCredentialBad       = "the storage credential material is not in the expected form"
	detailStartState          = "the objectstore service is in the wrong start state"
	detailNilSettings         = "the objectstore settings are missing"
	detailNilScope            = "the objectstore secrets scope is missing"
	detailNilLogger           = "the objectstore logger is missing"
	detailNilPool             = "the objectstore persistence pool is missing"
	detailNilMeter            = "the objectstore meter is missing"
	detailNilDecider          = "the objectstore authorization decider is missing"
	detailNilNow              = "the objectstore clock is missing"
)

// Telemetry: meter scope and instrument names, snake_case, all constants.
const (
	// MeterScope is the objectstore's meter scope.
	MeterScope = "waxprep/objectstore"

	metricUploadsCommitted = "waxprep_objectstore_uploads_committed"
	metricUploadsAbandoned = "waxprep_objectstore_uploads_abandoned"
	metricDownloadsServed  = "waxprep_objectstore_downloads_served"
	metricPresignsIssued   = "waxprep_objectstore_presigns_issued"
	metricBytesHashed      = "waxprep_objectstore_bytes_hashed"
	metricAuditChecks      = "waxprep_objectstore_audit_checks"
	metricQuarantines      = "waxprep_objectstore_quarantines"
	metricRepairs          = "waxprep_objectstore_repairs"
	metricRefcountDrifts   = "waxprep_objectstore_refcount_drifts"
	metricBytesStored      = "waxprep_objectstore_bytes_stored"
	metricBlobCount        = "waxprep_objectstore_blob_count"
	metricQuotaRefusals    = "waxprep_objectstore_quota_refusals"

	attrOutcome  = "outcome"
	attrCheck    = "check"
	attrProvider = "provider"

	outcomePassed = "passed"
	outcomeFailed = "failed"

	eventUploadCommitted  = "objectstore_upload_committed"
	eventUploadAbandoned  = "objectstore_upload_abandoned"
	eventProviderVerified = "objectstore_provider_verified"
	eventQuarantine       = "objectstore_blob_quarantined"
	eventRepair           = "objectstore_blob_repaired"
	eventDrift            = "objectstore_refcount_drift"
)
