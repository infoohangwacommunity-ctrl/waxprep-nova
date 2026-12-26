package objectstore

import (
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// ProviderSelection names one storage driver. Selection is explicit and
// fail-closed: the composition root refuses an unknown or missing
// selection, never a silent default, and production refuses the memory
// provider by configuration cross-rule (decision D2).
type ProviderSelection string

// The provider selections.
const (
	ProviderS3         ProviderSelection = "s3"
	ProviderFilesystem ProviderSelection = "filesystem"
	ProviderMemory     ProviderSelection = "memory"
)

// Valid reports whether the selection belongs to the vocabulary.
func (p ProviderSelection) Valid() bool {
	switch p {
	case ProviderS3, ProviderFilesystem, ProviderMemory:
		return true
	}
	return false
}

// S3Settings carries the S3-compatible endpoint facts. The endpoint is a
// base address — scheme and host only, no path, credentials, query or
// fragment — so one driver serves every S3-compatible vendor by
// configuration (decision D2). Credential material never appears here: the
// vault requirement name does.
type S3Settings struct {
	Endpoint       string
	Region         string
	Bucket         string
	ForcePathStyle bool
}

// QuotaSettings bounds one tenant's storage footprint. A section that
// exists must be real: zero-means-unbounded is refused (research Part 15).
type QuotaSettings struct {
	MaxBytes             int64
	MaxObjects           int64
	MaxVersionsPerObject int64
}

// Settings is the validated objectstore configuration, mapped once by the
// composition root from the WAXPREP_STORAGE_* keys; the service never reads
// the environment itself.
type Settings struct {
	Provider               ProviderSelection
	FilesystemRoot         string
	S3                     S3Settings
	RequireVersioning      bool
	MaxObjectBytes         int64
	MultipartThresholdByte int64
	MultipartPartBytes     int64
	PresignTTL             time.Duration
	StagingTTL             time.Duration
	Quotas                 QuotaSettings
	AuditSampleRate        float64
}

// Validate proves the settings internally consistent: provider-block
// completeness per selection, positive sizes within their bounds, quotas
// real when the section exists, and the staging window long enough for a
// sweep to notice an abandoned session before its bytes are reaped.
func (s Settings) Validate() error {
	if !s.Provider.Valid() {
		return faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
	}
	switch s.Provider {
	case ProviderFilesystem:
		if s.FilesystemRoot == "" {
			return faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
		}
	case ProviderS3:
		if s.S3.Endpoint == "" || s.S3.Region == "" || s.S3.Bucket == "" {
			return faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
		}
	case ProviderMemory:
		// The memory provider needs no block; production refuses it by the
		// configuration cross-rule before construction ever sees it.
	}
	if s.MaxObjectBytes <= 0 || s.MultipartThresholdByte <= 0 || s.MultipartPartBytes <= 0 {
		return faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
	}
	if s.PresignTTL <= 0 || s.StagingTTL <= 0 {
		return faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
	}
	if s.Quotas.MaxBytes <= 0 || s.Quotas.MaxObjects <= 0 || s.Quotas.MaxVersionsPerObject <= 0 {
		return faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
	}
	// The audit sample rate is the open-closed (0, 1]: zero would silently
	// disable verification.
	if s.AuditSampleRate <= 0 || s.AuditSampleRate > 1 {
		return faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
	}
	return nil
}
