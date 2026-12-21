package secrets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// renderings collects every representation a Secret can produce so leak
// tests check the same complete set everywhere.
func renderings(s Secret) []string {
	marshaled, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return []string{
		s.String(),
		// Composite %#v formatting routes through Format, so GoString is
		// exercised directly here as well: it is the %#v verb's own entry
		// point and must redact on its own merits.
		s.GoString(),
		fmt.Sprintf("%v", s),
		fmt.Sprintf("%+v", s),
		fmt.Sprintf("%-12v", s),
		fmt.Sprintf("%s", s),
		fmt.Sprintf("%d", s),
		fmt.Sprintf("%q", s),
		fmt.Sprintf("%#v", s),
		s.LogValue().String(),
		string(marshaled),
	}
}

func TestSecretRepresentationsRedactMaterial(t *testing.T) {
	secret := New("model-gateway-api-key", []byte(canaryMaterial))
	if secret.Name() != "model-gateway-api-key" {
		t.Fatalf("Name = %q", secret.Name())
	}
	if secret.Size() != len(canaryMaterial) {
		t.Fatalf("Size = %d, want %d", secret.Size(), len(canaryMaterial))
	}
	for _, rendered := range renderings(secret) {
		if !strings.Contains(rendered, RedactedMarker) {
			t.Fatalf("representation %q missing the redacted marker", rendered)
		}
		requireNoCanary(t, rendered)
	}
	// Composite verbs reach GoString through the elements: the slice itself
	// has no Format method, so the %#v verb renders each element via GoString.
	nested := fmt.Sprintf("%#v", []Secret{secret, secret})
	if strings.Count(nested, RedactedMarker) != 2 {
		t.Fatalf("nested GoString rendering must redact every element: %q", nested)
	}
	requireNoCanary(t, nested)
	asMap := fmt.Sprintf("%#v", map[string]Secret{"k": secret})
	requireNoCanary(t, asMap)
	if !strings.Contains(asMap, RedactedMarker) {
		t.Fatalf("map GoString rendering lost the marker: %q", asMap)
	}
	text, err := secret.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText failed: %v", err)
	}
	if string(text) != RedactedMarker {
		t.Fatalf("MarshalText = %q, want %q", text, RedactedMarker)
	}
}

func TestSecretMarshalJSONCarriesNameOnly(t *testing.T) {
	secret := New("model-gateway-api-key", []byte(canaryMaterial))
	marshaled, err := json.Marshal(secret)
	if err != nil {
		t.Fatalf("MarshalJSON failed: %v", err)
	}
	if !strings.Contains(string(marshaled), `"name":"model-gateway-api-key"`) {
		t.Fatalf("MarshalJSON lost the name: %s", marshaled)
	}
	requireNoCanary(t, string(marshaled))
	var decoded map[string]string
	if err := json.Unmarshal(marshaled, &decoded); err != nil {
		t.Fatalf("MarshalJSON did not produce a JSON object: %v", err)
	}
	if decoded["material"] != RedactedMarker {
		t.Fatalf("JSON material field = %q, want the redacted marker", decoded["material"])
	}
}

func TestSecretUseHandsMaterialToConsumer(t *testing.T) {
	secret := New("model-gateway-api-key", []byte(canaryMaterial))
	seen := make([]byte, 0, len(canaryMaterial))
	err := secret.Use(func(material []byte) error {
		seen = append(seen, material...)
		return nil
	})
	if err != nil {
		t.Fatalf("Use returned the consumer's nil error as %v", err)
	}
	if !bytes.Equal(seen, []byte(canaryMaterial)) {
		t.Fatalf("Use handed the consumer %q", seen)
	}
	sentinel := errors.New("consumer rejected the material")
	err = secret.Use(func(material []byte) error {
		if !bytes.Equal(material, []byte(canaryMaterial)) {
			t.Fatalf("Use handed the consumer %q", material)
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("Use must return the consumer's error unchanged, got %v", err)
	}
}

func TestSecretWipeZeroesMaterial(t *testing.T) {
	secret := New("model-gateway-api-key", []byte(canaryMaterial))
	size := 0
	if err := secret.Use(func(material []byte) error {
		size = len(material)
		return nil
	}); err != nil || size != len(canaryMaterial) {
		t.Fatalf("before Wipe: size=%d err=%v", size, err)
	}
	secret.Wipe()
	if secret.Size() != 0 {
		t.Fatalf("Size after Wipe = %d, want 0", secret.Size())
	}
	empty := true
	if err := secret.Use(func(material []byte) error {
		empty = len(material) == 0
		return nil
	}); err != nil || !empty {
		t.Fatalf("after Wipe: material must be empty, got empty=%v err=%v", empty, err)
	}
	if secret.Name() != "model-gateway-api-key" {
		t.Fatalf("Wipe must not clear the name, got %q", secret.Name())
	}
	requireNoCanary(t, secret.String())
}

func TestSecretEqualComparesNameAndMaterial(t *testing.T) {
	base := New("model-gateway-api-key", []byte(canaryMaterial))
	same := New("model-gateway-api-key", []byte(canaryMaterial))
	if !base.Equal(same) {
		t.Fatal("secrets with the same name and material must be Equal")
	}
	if base.Equal(New("model-gateway-api-key", []byte("different-material-entirely"))) {
		t.Fatal("secrets with different material must not be Equal")
	}
	if base.Equal(New("another-key", []byte(canaryMaterial))) {
		t.Fatal("secrets with different names must not be Equal")
	}
	if !New("empty", nil).Equal(New("empty", nil)) {
		t.Fatal("two empty secrets with the same name must be Equal")
	}
}

func TestNewCopiesMaterial(t *testing.T) {
	input := []byte(canaryMaterial)
	secret := New("model-gateway-api-key", input)
	// Mutate the caller's slice after construction; the secret must keep the
	// bytes it was handed, proving New copied instead of aliasing.
	input[0] = 'X'
	if err := secret.Use(func(material []byte) error {
		if !bytes.Equal(material, []byte(canaryMaterial)) {
			t.Fatalf("mutating the input slice changed the secret: %q", material)
		}
		return nil
	}); err != nil {
		t.Fatalf("Use failed: %v", err)
	}
}

func TestSecretSharedAcrossGoroutines(t *testing.T) {
	secret := New("shared-key", []byte(canaryMaterial))
	const workers = 8
	const rounds = 25
	failures := make(chan string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				if rendered := secret.String(); rendered != RedactedMarker {
					failures <- "String = " + rendered
					return
				}
				err := secret.Use(func(material []byte) error {
					if !bytes.Equal(material, []byte(canaryMaterial)) {
						return fmt.Errorf("material changed under concurrent use: %d bytes", len(material))
					}
					return nil
				})
				if err != nil {
					failures <- err.Error()
					return
				}
			}
		}()
	}
	wg.Wait()
	close(failures)
	for failure := range failures {
		if failure != "" {
			t.Fatalf("concurrent Use/String failed: %s", failure)
		}
	}
}

// TestUseClearsRetainedBuffer pins the reviewer's first Use requirement: a
// consumer that retains the slice it was handed sees zeroes after the
// callback returns, because the buffer it saw was a temporary copy the
// secret cleared — not the secret's own storage.
func TestUseClearsRetainedBuffer(t *testing.T) {
	secret := New("model-gateway-api-key", []byte(canaryMaterial))
	var retained []byte
	if err := secret.Use(func(material []byte) error {
		// The hostile consumer keeps the slice past the callback.
		retained = material
		return nil
	}); err != nil {
		t.Fatalf("Use failed: %v", err)
	}
	if len(retained) == 0 {
		t.Fatal("the retained buffer was never filled")
	}
	for i, b := range retained {
		if b != 0 {
			t.Fatalf("retained buffer byte %d survived the callback as %q", i, string(b))
		}
	}
	if bytes.Contains(retained, []byte(canaryMaterial)) {
		t.Fatal("the retained buffer still holds material after the callback")
	}
	// The secret itself keeps serving the material to later consumers.
	useAll(t, secret, canaryMaterial)
}

// TestUseModificationCannotAlterSecret pins the reviewer's second Use
// requirement: a consumer that writes into the slice it was handed cannot
// alter the secret or any copy of it, because the slice was an independent
// temporary copy.
func TestUseModificationCannotAlterSecret(t *testing.T) {
	secret := New("model-gateway-api-key", []byte(canaryMaterial))
	sameName := New("model-gateway-api-key", []byte(canaryMaterial))
	if err := secret.Use(func(material []byte) error {
		// The hostile consumer overwrites the whole buffer.
		for i := range material {
			material[i] = 'X'
		}
		if bytes.Equal(material, []byte(canaryMaterial)) {
			t.Fatal("the hostile write did not land in the buffer the consumer saw")
		}
		return nil
	}); err != nil {
		t.Fatalf("Use failed: %v", err)
	}
	useAll(t, secret, canaryMaterial)
	if !secret.Equal(sameName) {
		t.Fatal("a modified callback buffer must not change the secret's material")
	}
}
