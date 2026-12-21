package secrets

import (
	"context"
	"fmt"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// The environment mapping is fixed technical vocabulary: every requirement
// name is upper-cased with dashes replaced by underscores under one prefix,
// so "model-gateway-api-key" is read from WAXPREP_SECRET_MODEL_GATEWAY_API_KEY.
const (
	envVarPrefix      = "WAXPREP_SECRET_"
	envVarDash        = "-"
	envVarUnderscore  = "_"
	envEntrySeparator = "="
)

// EnvSource loads secrets from the process environment. A requirement's
// credential name maps onto one environment variable (see envVarPrefix); the
// requirement's File location is ignored, because the environment has no
// files. Whether the environment may serve a requirement at all is not this
// source's decision: Resolve enforces Policy.AllowEnvironmentSource before
// delegating, so production code cannot reach this source by accident.
type EnvSource struct {
	environ func() []string
}

// NewEnvSource builds an environment source reading through environ.
// Production wires os.Environ; tests inject a fixed environment so no test
// ever mutates the real process environment.
func NewEnvSource(environ func() []string) *EnvSource {
	return &EnvSource{environ: environ}
}

// Fetch loads every requirement's material from the environment. Entries
// without a separator are ignored, later entries win, and a missing
// variable, an empty value or an oversized value fails the whole fetch with a
// classified fault whose detail carries names only — never material.
func (s *EnvSource) Fetch(ctx context.Context, reqs []Requirement) (map[string]Secret, error) {
	if err := ctx.Err(); err != nil {
		return nil, faults.Wrap(err, faults.CategoryCancelled, codeSecretCancelled,
			"credential loading was cancelled before the environment was read")
	}
	if err := validateRequirements(reqs); err != nil {
		return nil, err
	}
	if s.environ == nil {
		return nil, faults.New(faults.CategoryInternal, codeSecretEnvNil,
			"the environment source was built without an environment function")
	}
	values := make(map[string]string)
	for _, entry := range s.environ() {
		if key, value, ok := strings.Cut(entry, envEntrySeparator); ok {
			values[key] = value
		}
	}
	loaded := make(map[string]Secret, len(reqs))
	for _, req := range reqs {
		variable := envVarName(req.Name)
		raw, present := values[variable]
		if !present {
			return nil, faults.New(faults.CategoryResource, codeSecretUnavailable,
				fmt.Sprintf("failed to load required credential %q (consumer %q): the environment holds no %s",
					req.Name, req.Consumer, variable))
		}
		if len(raw) > maxMaterialSize {
			return nil, faults.New(faults.CategoryResource, codeSecretOversized,
				fmt.Sprintf("required credential %q (consumer %q) is oversized: %s holds %d bytes, the bound is %d",
					req.Name, req.Consumer, variable, len(raw), maxMaterialSize))
		}
		material := trimOneTrailingNewline([]byte(raw))
		if len(material) == 0 {
			return nil, faults.New(faults.CategoryResource, codeSecretEmpty,
				fmt.Sprintf("required credential %q (consumer %q) is empty: %s holds no material",
					req.Name, req.Consumer, variable))
		}
		loaded[req.Name] = New(req.Name, material)
	}
	return loaded, nil
}

// envVarName maps a credential name onto its environment variable name.
func envVarName(name string) string {
	upper := strings.ToUpper(name)
	return envVarPrefix + strings.ReplaceAll(upper, envVarDash, envVarUnderscore)
}
