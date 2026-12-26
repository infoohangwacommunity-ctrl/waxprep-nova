package objectmodel

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// metadataSchemaVersion is the one metadata-schema format version shipped:
// strict, additive-only — a future format is a new version value, never an
// unknown field.
const metadataSchemaVersion = 1

// MetadataFieldType names one metadata field's declared JSON type. The set
// is closed and technical: it describes JSON shapes, never content.
type MetadataFieldType string

// The metadata field types.
const (
	FieldTypeString  MetadataFieldType = "string"
	FieldTypeNumber  MetadataFieldType = "number"
	FieldTypeBoolean MetadataFieldType = "boolean"
	FieldTypeNull    MetadataFieldType = "null"
	FieldTypeObject  MetadataFieldType = "object"
	FieldTypeArray   MetadataFieldType = "array"
)

// Valid reports whether the type is one of the closed set.
func (t MetadataFieldType) Valid() bool {
	switch t {
	case FieldTypeString, FieldTypeNumber, FieldTypeBoolean, FieldTypeNull, FieldTypeObject, FieldTypeArray:
		return true
	default:
		return false
	}
}

// MetadataSchema is one kind's optional metadata declaration: which fields
// exist and their types. Absence of a schema means free-form metadata —
// the registry never requires meaning. The strict grammar is itself the
// additive-only gate: unknown keys refuse, unknown types refuse, and a
// future format is a new version value.
type MetadataSchema struct {
	Fields map[string]MetadataFieldType
}

// DecodeMetadataSchema strictly decodes one kind's metadata schema
// declaration: {"v":1,"fields":{"name":"type"}}. Empty bytes decode to the
// free-form schema (no fields declared, every metadata document accepted)
// — the absence the registry's own contract names. The decoder refuses
// unknown fields, trailing data, foreign versions, empty field sets and
// unknown type tokens: a malformed declaration never becomes a kind's law.
func DecodeMetadataSchema(raw []byte) (MetadataSchema, error) {
	if len(raw) == 0 {
		return MetadataSchema{}, nil
	}
	var wire struct {
		Version int                          `json:"v"`
		Fields  map[string]MetadataFieldType `json:"fields"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return MetadataSchema{}, fmt.Errorf("objectmodel: metadata schema is not the declared shape")
	}
	if dec.More() {
		return MetadataSchema{}, fmt.Errorf("objectmodel: metadata schema carries trailing data")
	}
	if wire.Version != metadataSchemaVersion {
		return MetadataSchema{}, fmt.Errorf("objectmodel: metadata schema carries an unknown version")
	}
	if len(wire.Fields) == 0 {
		return MetadataSchema{}, fmt.Errorf("objectmodel: metadata schema declares no fields")
	}
	for _, fieldType := range wire.Fields {
		if !fieldType.Valid() {
			return MetadataSchema{}, fmt.Errorf("objectmodel: metadata schema carries an unknown field type")
		}
	}
	return MetadataSchema{Fields: wire.Fields}, nil
}

// ValidateMetadataDocument proves one metadata document satisfies the
// schema: the document must be a JSON object, every present field must be
// declared, and every value must carry its declared type. Absent fields
// are not violations — the declaration names what exists, never what must.
// A free-form schema accepts any JSON object.
func (s MetadataSchema) ValidateMetadataDocument(doc []byte) error {
	if len(doc) == 0 {
		return nil
	}
	// The object floor: a metadata document is a JSON object, never a
	// scalar, a list, or the literal null — the any-probe answers null
	// with a nil value and scalars with their own types, where the map
	// probe would silently accept null.
	var floor any
	if err := json.Unmarshal(doc, &floor); err != nil {
		return fmt.Errorf("objectmodel: metadata document is not a JSON object")
	}
	if _, isObject := floor.(map[string]any); !isObject {
		return fmt.Errorf("objectmodel: metadata document is not a JSON object")
	}
	if len(s.Fields) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(doc, &fields); err != nil {
		return fmt.Errorf("objectmodel: metadata document is not a JSON object")
	}
	for name, value := range fields {
		declared, ok := s.Fields[name]
		if !ok {
			return fmt.Errorf("objectmodel: metadata document carries an undeclared field")
		}
		if err := valueMatchesType(value, declared); err != nil {
			return err
		}
	}
	return nil
}

// valueMatchesType proves one JSON value carries its declared type: the
// dispatch reads the value's own shape, never a word inside it.
func valueMatchesType(value json.RawMessage, declared MetadataFieldType) error {
	var probe any
	if err := json.Unmarshal(value, &probe); err != nil {
		return fmt.Errorf("objectmodel: metadata field value is not valid JSON")
	}
	switch declared {
	case FieldTypeString:
		if _, ok := probe.(string); !ok {
			return fmt.Errorf("objectmodel: metadata field value does not carry the declared type")
		}
	case FieldTypeNumber:
		if _, ok := probe.(float64); !ok {
			return fmt.Errorf("objectmodel: metadata field value does not carry the declared type")
		}
	case FieldTypeBoolean:
		if _, ok := probe.(bool); !ok {
			return fmt.Errorf("objectmodel: metadata field value does not carry the declared type")
		}
	case FieldTypeNull:
		if probe != nil {
			return fmt.Errorf("objectmodel: metadata field value does not carry the declared type")
		}
	case FieldTypeObject:
		if _, ok := probe.(map[string]any); !ok {
			return fmt.Errorf("objectmodel: metadata field value does not carry the declared type")
		}
	case FieldTypeArray:
		if _, ok := probe.([]any); !ok {
			return fmt.Errorf("objectmodel: metadata field value does not carry the declared type")
		}
	default:
		return fmt.Errorf("objectmodel: metadata schema carries an unknown field type")
	}
	return nil
}
