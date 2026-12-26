// The metadata schema validator's unit tests: the strict decode table
// (unknown keys, foreign versions, trailing data, empty field sets and
// unknown type tokens all refuse; empty bytes decode to the free-form
// schema), the document validation table (undeclared fields, every type
// mismatch, the object floor, absent fields not violations), and the
// deterministic decode property.

package objectmodel

import (
	"encoding/json"
	"testing"
)

// TestDecodeMetadataSchemaTable proves the strict decode: the declared
// shape decodes, every malformed shape refuses with the decoder's own
// refusal, and empty bytes are the free-form schema.
func TestDecodeMetadataSchemaTable(t *testing.T) {
	valid := []byte(`{"v":1,"fields":{"topic":"string","weight":"number","flag":"boolean"}}`)
	decoded, err := DecodeMetadataSchema(valid)
	if err != nil {
		t.Fatalf("the well-formed schema must decode: %v", err)
	}
	if decoded.Fields["topic"] != FieldTypeString || decoded.Fields["weight"] != FieldTypeNumber {
		t.Fatalf("the decoded schema carries its fields: %+v", decoded)
	}
	free, err := DecodeMetadataSchema(nil)
	if err != nil || len(free.Fields) != 0 {
		t.Fatalf("empty bytes are the free-form schema: %v %+v", err, free)
	}
	for name, raw := range map[string][]byte{
		"not json":        []byte(`not json`),
		"unknown key":     []byte(`{"v":1,"fields":{"a":"string"},"extra":true}`),
		"foreign version": []byte(`{"v":2,"fields":{"a":"string"}}`),
		"trailing data":   []byte(`{"v":1,"fields":{"a":"string"}} {"v":1}`),
		"empty field set": []byte(`{"v":1,"fields":{}}`),
		"unknown type":    []byte(`{"v":1,"fields":{"a":"colour"}}`),
		"not an object":   []byte(`["v"]`),
		"version zero":    []byte(`{"v":0,"fields":{"a":"string"}}`),
	} {
		if _, err := DecodeMetadataSchema(raw); err == nil {
			t.Fatalf("%s must refuse", name)
		}
	}
	// Determinism: the same bytes answer the same way twice.
	first, firstErr := DecodeMetadataSchema(valid)
	second, secondErr := DecodeMetadataSchema(valid)
	if firstErr != nil || secondErr != nil || first.Fields["topic"] != second.Fields["topic"] {
		t.Fatalf("the decoder is deterministic: %v %v", firstErr, secondErr)
	}
}

// TestValidateMetadataDocumentTable proves the document validation: the
// conforming document passes, every mismatch refuses, absent fields are
// not violations, and the free-form schema still demands the object floor.
func TestValidateMetadataDocumentTable(t *testing.T) {
	schema := MetadataSchema{Fields: map[string]MetadataFieldType{
		"topic": FieldTypeString, "weight": FieldTypeNumber, "flag": FieldTypeBoolean,
		"nul": FieldTypeNull, "obj": FieldTypeObject, "arr": FieldTypeArray,
	}}
	if err := schema.ValidateMetadataDocument([]byte(`{"topic":"note","weight":1,"flag":true,"nul":null,"obj":{"k":1},"arr":[1]}`)); err != nil {
		t.Fatalf("the conforming document validates: %v", err)
	}
	if err := schema.ValidateMetadataDocument([]byte(`{"topic":"note"}`)); err != nil {
		t.Fatalf("absent fields are not violations: %v", err)
	}
	if err := schema.ValidateMetadataDocument(nil); err != nil {
		t.Fatalf("empty metadata validates: %v", err)
	}
	for name, doc := range map[string][]byte{
		"undeclared field": []byte(`{"topic":"note","extra":true}`),
		"string mismatch":  []byte(`{"weight":"not a number"}`),
		"number mismatch":  []byte(`{"topic":7}`),
		"boolean mismatch": []byte(`{"flag":"yes"}`),
		"null mismatch":    []byte(`{"nul":0}`),
		"object mismatch":  []byte(`{"obj":[1]}`),
		"array mismatch":   []byte(`{"arr":{"k":1}}`),
		"not an object":    []byte(`[1,2,3]`),
		"scalar document":  []byte(`"text"`),
		"null document":    []byte(`null`),
	} {
		if err := schema.ValidateMetadataDocument(doc); err == nil {
			t.Fatalf("%s must refuse", name)
		}
	}
	// The free-form schema accepts any JSON object and refuses the floor
	// violations.
	free := MetadataSchema{}
	if err := free.ValidateMetadataDocument([]byte(`{"any":"shape","nested":{"deeper":[1,2]}}`)); err != nil {
		t.Fatalf("the free-form schema accepts any JSON object: %v", err)
	}
	if err := free.ValidateMetadataDocument([]byte(`[1,2,3]`)); err == nil {
		t.Fatal("the free-form schema still demands the object floor")
	}
	if err := free.ValidateMetadataDocument([]byte(`null`)); err == nil {
		t.Fatal("the literal null document is not a JSON object")
	}
}

// TestSchemaValidationRoundTrips proves the wire document's canonical
// round trip: the declared schema decodes, its fields re-encode to the same
// canonical bytes the decoder accepts again.
func TestSchemaValidationRoundTrips(t *testing.T) {
	raw := []byte(`{"v":1,"fields":{"topic":"string"}}`)
	first, err := DecodeMetadataSchema(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	wire, err := json.Marshal(map[string]any{"v": 1, "fields": first.Fields})
	if err != nil {
		t.Fatalf("re-encode: %v", err)
	}
	second, err := DecodeMetadataSchema(wire)
	if err != nil {
		t.Fatalf("the re-encoded schema must decode: %v", err)
	}
	if second.Fields["topic"] != first.Fields["topic"] {
		t.Fatalf("the round trip is stable: %+v then %+v", first, second)
	}
}
