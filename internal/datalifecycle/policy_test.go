package datalifecycle

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
)

func TestPolicyDocumentGoldenFormat(t *testing.T) {
	raw := `{"v":1,"policy":"system-default","states":{"on_commit":"active"},"transitions":[],"retention":{"class":"standard","floor_days":90},"verify_reads":"full"}`
	doc, err := decodePolicyDocument([]byte(raw))
	if err != nil {
		t.Fatalf("the seeded system-default document must decode: %v", err)
	}
	if doc.Policy != "system-default" || doc.States.OnCommit != objectstore.ObjectActive || doc.Retention.Class != objectstore.ClassStandard || doc.Retention.FloorDays != 90 {
		t.Fatalf("the golden document decoded wrong: %+v", doc)
	}
	// Both directions: encoding the decoded document reproduces the golden
	// bytes exactly (field order is the struct's).
	rendered, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("re-encode failed: %v", err)
	}
	if string(rendered) != raw {
		t.Fatalf("the document must render to its golden form:\n got %s\nwant %s", rendered, raw)
	}
}

func TestPolicyDocumentRefusesMalformed(t *testing.T) {
	for name, raw := range map[string]string{
		"wrong version":          `{"v":2,"policy":"x","states":{"on_commit":"active"},"transitions":[],"retention":{"class":"standard","floor_days":90}}`,
		"unknown field":          `{"v":1,"policy":"x","states":{"on_commit":"active"},"transitions":[],"retention":{"class":"standard","floor_days":90},"surprise":1}`,
		"trailing data":          `{"v":1,"policy":"x","states":{"on_commit":"active"},"transitions":[],"retention":{"class":"standard","floor_days":90}} {}`,
		"reserved state":         `{"v":1,"policy":"x","states":{"on_commit":"purged"},"transitions":[],"retention":{"class":"standard","floor_days":90}}`,
		"floor below class":      `{"v":1,"policy":"x","states":{"on_commit":"active"},"transitions":[],"retention":{"class":"durable","floor_days":1}}`,
		"both conditions":        `{"v":1,"policy":"x","states":{"on_commit":"active"},"transitions":[{"when":{"state":"active","age_days":1,"last_read_before_days":1},"to":"dormant"}],"retention":{"class":"standard","floor_days":90}}`,
		"self transition":        `{"v":1,"policy":"x","states":{"on_commit":"active"},"transitions":[{"when":{"state":"active","age_days":1},"to":"active"}],"retention":{"class":"standard","floor_days":90}}`,
		"detach below the floor": `{"v":1,"policy":"x","states":{"on_commit":"active"},"transitions":[{"when":{"state":"dormant","age_days":30},"to":"detached"}],"retention":{"class":"standard","floor_days":90}}`,
		"detach below the floor on the read condition": `{"v":1,"policy":"x","states":{"on_commit":"active"},"transitions":[{"when":{"state":"active","last_read_before_days":30},"to":"detached"}],"retention":{"class":"standard","floor_days":90}}`,
		"a policy may not restore":                     `{"v":1,"policy":"x","states":{"on_commit":"active"},"transitions":[{"when":{"state":"archived","age_days":365},"to":"active"}],"retention":{"class":"durable","floor_days":365}}`,
	} {
		if _, err := decodePolicyDocument([]byte(raw)); err == nil {
			t.Fatalf("%s must be refused", name)
		} else if code, ok := faults.CodeOf(err); !ok {
			t.Fatalf("%s must carry a fault code, got %v", name, err)
		} else if code != codePolicyInvalid && code != codeRetentionFloor {
			t.Fatalf("%s: unexpected code %s", name, code)
		}
	}
	if _, err := decodePolicyDocument([]byte("not json at all")); err == nil {
		t.Fatal("garbage must be refused")
	}
	// The boundary: a detach that fires exactly at the floor is the
	// floor's own meaning — the refusal begins one day below it, and
	// the restore path stays the explicit, authorization-gated service
	// operation's business, never a policy document's.
	atFloor := `{"v":1,"policy":"x","states":{"on_commit":"active"},"transitions":[{"when":{"state":"dormant","age_days":90},"to":"detached"}],"retention":{"class":"standard","floor_days":90}}`
	if _, err := decodePolicyDocument([]byte(atFloor)); err != nil {
		t.Fatalf("a detach at the floor is the floor's own meaning and must decode: %v", err)
	}
}

func TestPolicyEvaluationIsDeterministic(t *testing.T) {
	raw := `{"v":1,"policy":"tier","states":{"on_commit":"active"},"transitions":[{"when":{"state":"active","last_read_before_days":180},"to":"dormant"},{"when":{"state":"dormant","age_days":730},"to":"archived","tier":true}],"retention":{"class":"durable","floor_days":730},"verify_reads":"full"}`
	doc, err := decodePolicyDocument([]byte(raw))
	if err != nil {
		t.Fatalf("the tier document must decode: %v", err)
	}
	entered := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	fresh := objectFacts{State: objectstore.ObjectActive, EnteredAt: now, LastReadAt: now, Now: now}
	idle := objectFacts{State: objectstore.ObjectActive, EnteredAt: entered, LastReadAt: entered, Now: now}
	dormantOld := objectFacts{State: objectstore.ObjectDormant, EnteredAt: entered, LastReadAt: entered, Now: now}
	if got := doc.evaluate(fresh); got != objectstore.ObjectActive {
		t.Fatalf("a fresh object must stay active, got %s", got)
	}
	if got := doc.evaluate(idle); got != objectstore.ObjectDormant {
		t.Fatalf("an idle object must go dormant, got %s", got)
	}
	if got := doc.evaluate(dormantOld); got != objectstore.ObjectArchived {
		t.Fatalf("an old dormant object must archive, got %s", got)
	}
	// Replayability: the same facts decide the same way, twice.
	if doc.evaluate(idle) != doc.evaluate(idle) {
		t.Fatal("evaluation must be deterministic")
	}
	if !doc.shouldTier(objectstore.ObjectDormant, objectstore.ObjectArchived) {
		t.Fatal("the archival transition carries the tier action")
	}
	if doc.shouldTier(objectstore.ObjectActive, objectstore.ObjectDormant) {
		t.Fatal("the dormancy transition does not tier")
	}
}

func TestRetentionFloorsBindEveryClass(t *testing.T) {
	cases := map[objectstore.RetentionClass]time.Duration{
		objectstore.ClassTransient: 10 * time.Minute,
		objectstore.ClassBrief:     24 * time.Hour,
		objectstore.ClassStandard:  7 * 24 * time.Hour,
		objectstore.ClassDurable:   365 * 24 * time.Hour,
	}
	for class, floor := range cases {
		if got := retentionClassFloors[class]; got != floor {
			t.Fatalf("class %s floor = %s, want %s", class, got, floor)
		}
	}
	// The reserved evidential class carries no floor: it is not shippable.
	if _, ok := retentionClassFloors[objectstore.ClassEvidential]; ok {
		t.Fatal("the reserved evidential class must not be configurable")
	}
}
