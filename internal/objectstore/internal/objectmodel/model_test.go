package objectmodel

import (
	"strings"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
)

func TestIdentifierRoundTrip(t *testing.T) {
	object := NewObjectID()
	parsed, err := ParseObjectID(object.String())
	if err != nil {
		t.Fatalf("object identifier round trip failed: %v", err)
	}
	if parsed != object {
		t.Fatalf("object identifier round trip mismatch: %s != %s", parsed, object)
	}
	transfer := NewTransferID()
	if transfer.IsZero() {
		t.Fatal("a minted transfer identifier must not be zero")
	}
	policy, err := ParsePolicyID("0193d2c6-0000-7000-8000-000000000007")
	if err != nil {
		t.Fatalf("policy reference parse failed: %v", err)
	}
	if policy.IsZero() {
		t.Fatal("a parsed policy reference must not be zero")
	}
	if _, err := ParseObjectID("not-a-uuid"); err == nil {
		t.Fatal("a malformed identifier must be refused, not guessed")
	}
}

func TestVocabulariesAcceptMembersAndRefuseOthers(t *testing.T) {
	cases := []struct {
		name  string
		valid func() bool
	}{
		{"sha-256", HashAlgorithm(AlgorithmSHA256).Valid},
		{"blob states", func() bool {
			return BlobAvailable.Valid() && BlobQuarantined.Valid() && BlobOrphaned.Valid() && BlobPurgePending.Valid() && BlobPurged.Valid()
		}},
		{"object states", func() bool {
			return ObjectActive.Valid() && ObjectDormant.Valid() && ObjectArchived.Valid() && ObjectQuarantined.Valid() && ObjectDetached.Valid() && ObjectPurgePending.Valid() && ObjectPurged.Valid() && ObjectHeld.Valid()
		}},
		{"version reasons", func() bool {
			return ReasonInitial.Valid() && ReasonRevision.Valid() && ReasonCorrect.Valid() && ReasonImport.Valid() && ReasonRecompute.Valid()
		}},
		{"transfer", func() bool {
			return TransferUpload.Valid() && TransferDownload.Valid() && TransferStaging.Valid() && TransferCommitted.Valid() && TransferAbandoned.Valid() && TransferFailed.Valid()
		}},
		{"kinds and anchors", func() bool {
			return KindDraft.Valid() && KindActive.Valid() && KindDeprecated.Valid() && AnchorPrincipal.Valid() && AnchorSystem.Valid()
		}},
		{"retention", func() bool {
			return ClassTransient.Valid() && ClassBrief.Valid() && ClassStandard.Valid() && ClassDurable.Valid() && ClassEvidential.Valid()
		}},
		{"media", func() bool {
			return MediaOctetStream.Valid() && MediaText.Valid() && MediaImage.Valid() && MediaAudio.Valid() && MediaPDF.Valid()
		}},
		{"storage classes", func() bool {
			return StorageClassStandard.Valid() && StorageClassInfrequentAccess.Valid() && StorageClassGlacier.Valid() && StorageClassDeepArchive.Valid()
		}},
	}
	for _, tc := range cases {
		if !tc.valid() {
			t.Fatalf("%s: a declared member must be valid", tc.name)
		}
	}
	if BlobAvailable.Shipped() == false || BlobPurgePending.Shipped() {
		t.Fatal("the shipped split must separate shipped states from reserved ones")
	}
	if ObjectHeld.Shipped() || ObjectPurged.Shipped() {
		t.Fatal("reserved object states must not be shippable")
	}
	if ReasonRecompute.Shipped() {
		t.Fatal("the reserved recompute reason must not be shippable")
	}
	if ClassEvidential.Shipped() {
		t.Fatal("the reserved evidential class must not be shippable")
	}
	if HashAlgorithm("md5").Valid() || BlobState("gone").Valid() || ObjectState("live").Valid() {
		t.Fatal("undeclared values must be refused")
	}
	if !ObjectActive.ServesByteReads() || ObjectQuarantined.ServesByteReads() || ObjectDetached.ServesByteReads() {
		t.Fatal("byte-read service must follow the state rules")
	}
}

func TestSlugShapeRules(t *testing.T) {
	for _, good := range []KindSlug{"conversation.transcript", "notebook.entry", "a.b", "x9.y0.z1"} {
		if !ValidKindSlug(good) {
			t.Fatalf("slug %q must pass the grammar", good)
		}
	}
	for _, bad := range []KindSlug{"", "student", "UPPER.case", "no-dot", ".leading", "trailing.", KindSlug("a." + strings.Repeat("x", 25))} {
		if ValidKindSlug(bad) {
			t.Fatalf("slug %q must fail the grammar", bad)
		}
	}
	// The grammar is shape, never meaning: a domain word smuggled into a
	// slug passes the grammar, because the substrate does not decide what
	// slugs mean — that is the blank check itself.
	smuggled := KindSlug("notebook.diary")
	if !ValidKindSlug(smuggled) {
		t.Fatal("the grammar judges shape, not words: a well-shaped slug passes")
	}
	if !ValidAttachmentRole(AttachmentRole("source.document")) {
		t.Fatal("a well-shaped role must pass")
	}
	if ValidAttachmentRole(AttachmentRole("Bad Role")) {
		t.Fatal("a malformed role must fail")
	}
}

func TestBlobKeyRoundTrip(t *testing.T) {
	ref := BlobRef{Tenant: identity.PlatformTenantID, Algorithm: AlgorithmSHA256}
	ref.Hash[0], ref.Hash[31] = 0xAB, 0xCD
	key := ref.Key()
	parsed, err := ParseBlobKey(key)
	if err != nil {
		t.Fatalf("blob key round trip failed: %v", err)
	}
	if parsed.Tenant != ref.Tenant || parsed.Algorithm != ref.Algorithm || parsed.Hash != ref.Hash {
		t.Fatalf("blob key round trip mismatch: %s", key)
	}
	if !strings.HasPrefix(key, "t/"+identity.PlatformTenantID.String()+"/b/") {
		t.Fatalf("the key must be tenant-prefixed: %s", key)
	}
	if strings.Contains(key, "object") || strings.Contains(key, "kind") {
		t.Fatalf("the key must not carry meaning: %s", key)
	}
	for _, bad := range []string{"", "t/x/b/sha-256/ab/abcd", "plain/key", "t/" + identity.PlatformTenantID.String() + "/b/sha-256/zz/" + strings.Repeat("a", 64)} {
		if _, err := ParseBlobKey(bad); err == nil {
			t.Fatalf("malformed key %q must be refused", bad)
		}
	}
}

func TestRecordValidation(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	actor := identity.NewPrincipalID()

	kind := KindRecord{ID: NewKindID(), Kind: "test.object", State: KindActive, RetentionClass: ClassStandard, CreatedBy: actor, CreatedAt: now, UpdatedAt: now}
	if err := kind.Validate(); err != nil {
		t.Fatalf("a complete kind record must validate: %v", err)
	}
	kind.RetentionClass = ClassEvidential
	if err := kind.Validate(); err == nil {
		t.Fatal("a kind must not carry the reserved evidential class")
	}

	object := ObjectRecord{ID: NewObjectID(), Tenant: identity.PlatformTenantID, Kind: "test.object", State: ObjectActive, CurrentVersion: 1, CreatedAt: now, UpdatedAt: now}
	if err := object.Validate(); err != nil {
		t.Fatalf("a complete object record must validate: %v", err)
	}
	object.State = ObjectPurged
	if err := object.Validate(); err == nil {
		t.Fatal("an object must not carry a reserved state")
	}

	base := ObjectVersion{Object: object.ID, Version: 2, Tenant: object.Tenant, Reason: ReasonRevision, Actor: actor, Basis: identity.ReasonOwnerRule, CreatedAt: now}
	if err := base.Validate(); err != nil {
		t.Fatalf("a complete version must validate: %v", err)
	}
	correction := base
	correction.Reason = ReasonCorrect
	correction.CorrectsVersion = 2
	if err := correction.Validate(); err == nil {
		t.Fatal("a correction must name an earlier version")
	}
	correction.CorrectsVersion = 0
	if err := correction.Validate(); err == nil {
		t.Fatal("a correction must name the version it corrects")
	}
	revision := base
	revision.CorrectsVersion = 1
	if err := revision.Validate(); err == nil {
		t.Fatal("only a correction names the version it corrects")
	}
	recompute := base
	recompute.Reason = ReasonRecompute
	if err := recompute.Validate(); err == nil {
		t.Fatal("the reserved recompute reason must be refused in shipped writes")
	}

	transfer := TransferRecord{ID: NewTransferID(), Tenant: object.Tenant, Kind: "test.object", Owner: actor, Object: NewObjectID(), Direction: TransferUpload, State: TransferStaging, StagingExpiresAt: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now}
	if err := transfer.Validate(); err != nil {
		t.Fatalf("a complete transfer record must validate: %v", err)
	}

	check := IntegrityCheck{ID: NewCheckID(), Tenant: object.Tenant, Blob: BlobRef{Tenant: object.Tenant, Algorithm: AlgorithmSHA256, Hash: ContentHash{0x01}}, CheckType: CheckTypeAudit, Outcome: OutcomePassed, Checker: actor, CheckedAt: now}
	if err := check.Validate(); err != nil {
		t.Fatalf("a complete integrity check must validate: %v", err)
	}
	check.CheckType = "guess"
	if err := check.Validate(); err == nil {
		t.Fatal("an unknown check type must be refused")
	}
}

func TestSniffMediaFamily(t *testing.T) {
	cases := []struct {
		name   string
		prefix []byte
		want   MediaFamily
	}{
		{"pdf header", []byte("%PDF-1.7 rest"), MediaPDF},
		{"png header", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0}, MediaImage},
		{"jpeg header", []byte{0xFF, 0xD8, 0xFF, 0xE0}, MediaImage},
		{"gif header", []byte("GIF89a netscape"), MediaImage},
		{"id3 audio", []byte("ID3\x04\x00tagging"), MediaAudio},
		{"ogg audio", []byte("OggS\x00\x02stream"), MediaAudio},
		{"flac audio", []byte("fLaC-stream"), MediaAudio},
		{"utf8 text", []byte("hello, plain utf-8 text with no zero byte"), MediaText},
		{"binary", []byte{0x00, 0x01, 0x02, 0x03}, MediaOctetStream},
		{"invalid utf8", []byte{0xFF, 0xFE, 0xFD, 0x01, 0x02}, MediaOctetStream},
		{"empty", nil, MediaOctetStream},
	}
	for _, tc := range cases {
		if got := SniffMediaFamily(tc.prefix); got != tc.want {
			t.Fatalf("%s: sniffed %s, want %s", tc.name, got, tc.want)
		}
	}
}
