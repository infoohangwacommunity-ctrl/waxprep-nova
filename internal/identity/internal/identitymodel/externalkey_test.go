package identitymodel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestNewExternalKeyValidatesShape(t *testing.T) {
	if _, err := NewExternalKey(""); err == nil {
		t.Errorf("an empty value must be refused")
	}
	if _, err := NewExternalKey("\x00control"); err == nil {
		t.Errorf("control characters must be refused")
	}
	if _, err := NewExternalKey("invalid\xff\xfeutf8"); err == nil {
		t.Errorf("invalid UTF-8 must be refused")
	}
	if _, err := NewExternalKey(strings.Repeat("a", maxExternalKeyBytes+1)); err == nil {
		t.Errorf("a value over the byte bound must be refused")
	}
	// A phone-number-shaped value is a valid technical value, not a fact
	// about a person the type understands.
	key, err := NewExternalKey("+2348012345678")
	if err != nil {
		t.Fatalf("a normal channel identifier must be accepted: %v", err)
	}
	if key.IsZero() {
		t.Errorf("a constructed key must not be zero")
	}
}

func TestExternalKeyNeverRendersItsValue(t *testing.T) {
	key, err := NewExternalKey("+2348012345678")
	if err != nil {
		t.Fatalf("constructing the key failed: %v", err)
	}
	renderings := map[string]string{
		"String":    key.String(),
		"GoString":  key.GoString(),
		"Sprintf":   fmt.Sprintf("%v", key),
		"SprintfGo": fmt.Sprintf("%#v", key),
		"JSON": func() string {
			encoded, err := json.Marshal(key)
			if err != nil {
				t.Fatalf("marshalling the key failed: %v", err)
			}
			return string(encoded)
		}(),
		"LogValue":  key.LogValue().String(),
		"ErrorWrap": fmt.Sprintf("%v", errors.New(key.String())),
	}
	for name, rendered := range renderings {
		if strings.Contains(rendered, "+2348012345678") {
			t.Errorf("%s: the external key value rendered: %s", name, rendered)
		}
		if !strings.Contains(rendered, externalKeyMarker) {
			t.Errorf("%s: the external key must render its fixed redaction marker", name)
		}
	}
}

func TestExternalKeyExposesMaterialOnlyInsideWith(t *testing.T) {
	key, err := NewExternalKey("+2348012345678")
	if err != nil {
		t.Fatalf("constructing the key failed: %v", err)
	}
	seen := ""
	err = key.With(func(raw string) error {
		seen = raw
		return nil
	})
	if err != nil {
		t.Fatalf("the With callback failed: %v", err)
	}
	if seen != "+2348012345678" {
		t.Errorf("the With callback must see the raw value")
	}
	// A second call must also work: the material is retained by the type and
	// reachable only through With.
	if err := key.With(func(raw string) error { return nil }); err != nil {
		t.Errorf("a second With callback failed: %v", err)
	}
	var zero ExternalKey
	if err := zero.With(func(raw string) error { return nil }); err == nil {
		t.Errorf("a zero key must refuse the callback instead of exposing empty material")
	}
}

func TestExternalKeySurvivesSlogPipeline(t *testing.T) {
	// The logging sanitizer renders slog.LogValuer implementations through
	// their own LogValue, at any nesting depth; this probe pins the contract
	// from the type's side so the pipeline side cannot regress silently.
	key, err := NewExternalKey("+2348012345678")
	if err != nil {
		t.Fatalf("constructing the key failed: %v", err)
	}
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("event", "external_key", key, "nested", struct{ K ExternalKey }{K: key})
	rendered := buf.String()
	if strings.Contains(rendered, "+2348012345678") {
		t.Errorf("the structured log rendered the external key value: %s", rendered)
	}
}
