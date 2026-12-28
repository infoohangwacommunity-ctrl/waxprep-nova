package composition

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// storageSectionKeys sets every WAXPREP_STORAGE_* key to a distinctive valid
// value, so the mapping test proves each field crosses the boundary with its
// own value, not a default that happens to match.
func storageSectionKeys() map[string]string {
	return map[string]string{
		"WAXPREP_STORAGE_PROVIDER":                      "s3",
		"WAXPREP_STORAGE_S3_ENDPOINT":                   "https://storage.example:9000",
		"WAXPREP_STORAGE_S3_REGION":                     "eu-central-1",
		"WAXPREP_STORAGE_S3_BUCKET":                     "waxprep-distinctive-bucket",
		"WAXPREP_STORAGE_S3_FORCE_PATH_STYLE":           "true",
		"WAXPREP_STORAGE_CREDENTIALS":                   objectstore.CredentialsRequirementName,
		"WAXPREP_STORAGE_FILESYSTEM_ROOT":               "/srv/waxprep-objects",
		"WAXPREP_STORAGE_MAX_OBJECT_BYTES":              "134217728",
		"WAXPREP_STORAGE_MULTIPART_THRESHOLD_BYTES":     "67108864",
		"WAXPREP_STORAGE_MULTIPART_PART_BYTES":          "16777216",
		"WAXPREP_STORAGE_PRESIGN_TTL":                   "90s",
		"WAXPREP_STORAGE_STAGING_TTL":                   "12h",
		"WAXPREP_STORAGE_QUOTA_MAX_BYTES":               "21474836480",
		"WAXPREP_STORAGE_QUOTA_MAX_OBJECTS":             "2500",
		"WAXPREP_STORAGE_QUOTA_MAX_VERSIONS_PER_OBJECT": "17",
		"WAXPREP_STORAGE_AUDIT_SAMPLE_RATE":             "0.25",
	}
}

// TestObjectstoreSettingsMapTheSection proves the composition's storage
// mapping: every field the configuration validated is the field the service
// receives, the s3 block crosses as one nested settings value, the quotas
// cross unchanged, the credential requirement name crosses nowhere — the
// service receives its credential through the vault scope — and the
// environment's one derived field turns on the versioning requirement
// exactly in production. The credentials key carries the objectstore
// requirement's own constant, so the configuration's accepted vocabulary and
// the composition's completed requirement cannot drift apart.
func TestObjectstoreSettingsMapTheSection(t *testing.T) {
	cfg := developmentConfig(t, storageSectionKeys())
	mapped := objectstoreSettings(cfg)
	want := objectstore.Settings{
		Provider:       objectstore.ProviderS3,
		FilesystemRoot: "/srv/waxprep-objects",
		S3: objectstore.S3Settings{
			Endpoint:       "https://storage.example:9000",
			Region:         "eu-central-1",
			Bucket:         "waxprep-distinctive-bucket",
			ForcePathStyle: true,
		},
		RequireVersioning:      false,
		MaxObjectBytes:         128 << 20,
		MultipartThresholdByte: 64 << 20,
		MultipartPartBytes:     16 << 20,
		PresignTTL:             90 * time.Second,
		StagingTTL:             12 * time.Hour,
		Quotas: objectstore.QuotaSettings{
			MaxBytes:             20 << 30,
			MaxObjects:           2500,
			MaxVersionsPerObject: 17,
		},
		AuditSampleRate: 0.25,
	}
	if mapped != want {
		t.Fatalf("objectstoreSettings = %+v, want %+v", mapped, want)
	}
	if err := mapped.Validate(); err != nil {
		t.Fatalf("the mapped storage settings must validate: %v", err)
	}

	// The same section under production turns on the versioning requirement
	// and nothing else: developmentConfig merges the caller's keys over its
	// own, so the production environment selection wins.
	productionKeys := make(map[string]string, len(storageSectionKeys())+1)
	for key, value := range storageSectionKeys() {
		productionKeys[key] = value
	}
	productionKeys[testEnvEnvironment] = testEnvironmentProduction
	productionCfg := developmentConfig(t, productionKeys)
	productionMapped := objectstoreSettings(productionCfg)
	if !productionMapped.RequireVersioning {
		t.Fatal("production must require provider versioning")
	}
	productionMapped.RequireVersioning = false
	if productionMapped != want {
		t.Fatalf("production must derive only the versioning requirement, got %+v", productionMapped)
	}
}

// TestObjectstoreRequirementsCarryFileLocations proves both objectstore
// requirements are completed with their file locations, so one requirement
// value serves both acquisition policies — the same discipline the pool's
// and the identity keys' requirements follow.
func TestObjectstoreRequirementsCarryFileLocations(t *testing.T) {
	credentials := objectstoreCredentialsRequirement()
	if credentials.Name != objectstore.CredentialsRequirementName ||
		credentials.Consumer != objectstore.Consumer ||
		credentials.File != objectstore.CredentialsRequirementName {
		t.Fatalf("the storage credential requirement drifted from its completion: %+v", credentials)
	}
	kek := objectstoreKERequirement()
	if kek.Name != objectstore.KERequirementName ||
		kek.Consumer != objectstore.Consumer ||
		kek.File != objectstore.KERequirementName {
		t.Fatalf("the KEK requirement drifted from its completion: %+v", kek)
	}
	if err := credentials.Validate(); err != nil {
		t.Fatalf("the completed credential requirement must be valid: %v", err)
	}
	if err := kek.Validate(); err != nil {
		t.Fatalf("the completed KEK requirement must be valid: %v", err)
	}
	var _ secrets.Requirement = credentials
}

// TestComposeFailsWhenTheObjectstoreScopeCannotBeClaimed proves the
// objectstore wiring's own fail-closed path: a vault resolved with the
// database and identity requirements but without the objectstore's two key
// requirements cannot hand out the objectstore consumer's scope, and the
// composition fails exactly there — after the identity service, with
// everything registered so far released.
func TestComposeFailsWhenTheObjectstoreScopeCannotBeClaimed(t *testing.T) {
	cfg := backgroundConfig(t)
	b := defaultBuilders()
	b.newVault = func(ctx context.Context, src secrets.Source, policy secrets.Policy, reqs ...secrets.Requirement) (*secrets.Vault, error) {
		environ := func() []string {
			return []string{testSecretDatabaseURL + "=" + testDatabaseURLUnused,
				testSecretIdentityKEK + "=" + testIdentityKeyMaterial,
				testSecretIdentityPepper + "=" + testIdentityPepperMaterial}
		}
		return secrets.Resolve(ctx, secrets.NewEnvSource(environ), policy,
			databaseRequirement(), identityKERequirement(), identityPepperRequirement())
	}
	app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
	if app != nil || err == nil {
		t.Fatalf("a vault without the objectstore requirements must fail the composition, got app=%v err=%v", app, err)
	}
	if code, ok := faults.CodeOf(err); !ok || code != scopeUnknownCode {
		t.Fatalf("the objectstore scope's absence must surface the scope fault, got %v", err)
	}
}
