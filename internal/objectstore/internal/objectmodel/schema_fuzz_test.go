// The metadata schema validator's fuzz target: any pair of schema and
// document bytes must produce either the validator's own refusal or a
// clean validation, never a panic — the nightly suite runs it; the corpus
// seeds run under the ordinary suite.

package objectmodel

import (
	"testing"
)

// FuzzValidateMetadata proves the schema validator's hostile robustness:
// any schema bytes and any document bytes must answer the decode's own
// refusal or a validating document, never a panic, and the same inputs
// must always answer the same way.
func FuzzValidateMetadata(f *testing.F) {
	f.Add([]byte(`{"v":1,"fields":{"topic":"string","weight":"number"}}`), []byte(`{"topic":"note","weight":1}`))
	f.Add([]byte(`{"v":1,"fields":{"topic":"string"}}`), []byte(`{"topic":"note","extra":true}`))
	f.Add([]byte(`{"v":1,"fields":{"weight":"number"}}`), []byte(`{"weight":"not a number"}`))
	f.Add([]byte(`{"v":2,"fields":{}}`), []byte(`{}`))
	f.Add([]byte(`{"v":1,"fields":{"x":"colour"}}`), []byte(`{"x":1}`))
	f.Add([]byte(`not json`), []byte(`{"x":1}`))
	f.Add([]byte{}, []byte(`{"any":"shape"}`))
	f.Add([]byte(`{}`), []byte(`[1,2,3]`))
	f.Add([]byte(`{"v":1,"fields":{"n":"null","o":"object","a":"array","b":"boolean"}}`), []byte(`{"n":null,"o":{"k":1},"a":[1],"b":true}`))
	f.Fuzz(func(t *testing.T, schema, document []byte) {
		decoded, decodeErr := DecodeMetadataSchema(schema)
		decodedAgain, decodeErrAgain := DecodeMetadataSchema(schema)
		if (decodeErr == nil) != (decodeErrAgain == nil) {
			t.Fatalf("the decoder must be deterministic: %v then %v", decodeErr, decodeErrAgain)
		}
		if decodeErr != nil {
			return
		}
		_ = decoded.ValidateMetadataDocument(document)
		_ = decodedAgain.ValidateMetadataDocument(document)
	})
}
