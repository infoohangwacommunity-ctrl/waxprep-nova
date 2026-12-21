package secrets

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// minLeakCheckMaterial is the material length from which a substring search
// for the material is meaningful; shorter byte strings appear inside almost
// any fixed rendering by chance, so the containment property is only
// decidable from here upwards.
const minLeakCheckMaterial = 16

// FuzzRenderSecrets feeds arbitrary names and material bytes through every
// representation of a Secret. No rendering may carry the material bytes: the
// plain renderings must equal the redacted marker exactly, and the JSON
// documents must carry only the quoted name and the marker. A material that
// coincides with the marker, the name, or the fixed JSON punctuation is not
// distinguishable from them by substring search, so exactly those
// coincidences are exempt from the containment check. Nothing may panic, and
// any error must also stay free of the material.
func FuzzRenderSecrets(f *testing.F) {
	f.Add("model-gateway-api-key", canaryMaterial)
	f.Add("k", "")
	f.Add("n", RedactedMarker)
	f.Add("n", strings.Repeat("x", 300))
	f.Add("dash-name", "line-one\nline-two\n")
	f.Add(`quote"name`, `mat"erial`)
	f.Add("uni-名前", "材料-material")
	f.Add("high-bytes", "\xff\xfe\x00\x01")
	// The ampersand forces encoding/json's html escaping of the document.
	f.Add("&", "material-&-value")
	f.Add("<tag>", ">value<")
	f.Add("\xff-name", "\xff-material")
	f.Add("a\x01b", "\tmulti\nline\n")
	f.Fuzz(func(t *testing.T, name, material string) {
		secret := New(name, []byte(material))

		text, err := secret.MarshalText()
		if err != nil {
			t.Fatalf("MarshalText failed: %v", err)
		}
		// Every plain rendering is exactly the marker, whatever the name or
		// material holds.
		rendered := []string{
			secret.String(),
			fmt.Sprintf("%v", secret),
			fmt.Sprintf("%+v", secret),
			fmt.Sprintf("%s", secret),
			fmt.Sprintf("%q", secret),
			fmt.Sprintf("%#v", secret),
			secret.LogValue().String(),
			string(text),
		}
		for _, outcome := range rendered {
			if outcome != RedactedMarker {
				t.Fatalf("representation of %q is not the redacted marker: %q", name, outcome)
			}
		}
		// The fifth representation is the name plus the marker under %q, byte
		// for byte, so no material can hide inside its structure either.
		raw, err := secret.MarshalJSON()
		if err != nil {
			t.Fatalf("MarshalJSON failed: %v", err)
		}
		scaffold := fmt.Sprintf(`{"name":%q,"material":%q}`, name, RedactedMarker)
		if string(raw) != scaffold {
			t.Fatalf("MarshalJSON = %s, want %s", raw, scaffold)
		}
		// The full encoding/json pipeline html-escapes the document, which
		// may rewrite the name but never the material field. A name with
		// control bytes or invalid UTF-8 makes the %q document invalid JSON
		// and the encoder refuses it; the refusal must not carry the
		// material either.
		htmlEscaped := strings.NewReplacer("&", `\u0026`, "<", `\u003c`, ">", `\u003e`).Replace(scaffold)
		scanned := append(rendered, htmlEscaped)
		marshaled, marshalErr := json.Marshal(secret)
		if marshalErr != nil {
			scanned = append(scanned, marshalErr.Error())
		} else {
			var decoded struct {
				Material string `json:"material"`
			}
			if err := json.Unmarshal(marshaled, &decoded); err != nil {
				t.Fatalf("marshaled document is not valid JSON: %v", err)
			}
			if decoded.Material != RedactedMarker {
				t.Fatalf("decoded material = %q, want the redacted marker", decoded.Material)
			}
			scanned = append(scanned, string(marshaled))
		}

		// The containment property of the task, applied wherever a hit could
		// only be the material: coincidences with the legitimate byte
		// sequences are exempt because substring search cannot separate
		// them from what the representations are allowed to carry.
		legitimate := []string{RedactedMarker, scaffold, htmlEscaped}
		if marshalErr != nil {
			legitimate = append(legitimate, marshalErr.Error())
		}
		decidable := len(material) >= minLeakCheckMaterial
		for _, allowed := range legitimate {
			if strings.Contains(allowed, material) {
				decidable = false
				break
			}
		}
		if decidable {
			for _, outcome := range scanned {
				if bytes.Contains([]byte(outcome), []byte(material)) {
					t.Fatalf("representation or error carries the material bytes: %q", outcome)
				}
			}
		}

		// The material leaves the type only through Use, unchanged.
		err = secret.Use(func(handed []byte) error {
			if !bytes.Equal(handed, []byte(material)) {
				return fmt.Errorf("Use handed back %d bytes for %d stored", len(handed), len(material))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("Use round trip failed: %v", err)
		}

		// Equality is over name and material; wiping empties the buffer.
		if !secret.Equal(New(name, []byte(material))) {
			t.Fatalf("Equal rejected an identical secret (name %q)", name)
		}
		secret.Wipe()
		if secret.Size() != 0 {
			t.Fatalf("Size after Wipe = %d, want 0", secret.Size())
		}
	})
}
