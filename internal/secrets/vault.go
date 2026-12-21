package secrets

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// permissionAuditor is the capability Resolve needs from a source that stores
// material in files: auditing permission bits before anything is read. It is
// deliberately unexported — Stage 03 has exactly one file-backed source, and
// promoting the capability to the public surface waits for a second
// implementation that can justify its shape.
type permissionAuditor interface {
	checkPermissions(ctx context.Context, reqs []Requirement) error
}

// consumerListSeparator joins consumer names in a SCOPE-UNKNOWN detail.
const consumerListSeparator = ", "

// Vault is the resolved, consumer-scoped set of secrets for one process
// snapshot. It is constructed only by Resolve, holds exactly the requirements
// it was resolved from and nothing else, and hands out consumer views
// through For. A Vault and its scopes are immutable after construction and
// safe for concurrent read use.
type Vault struct {
	requirements []Requirement
	secrets      map[string]Secret
}

// Resolve validates a requirement set, enforces the acquisition policy
// around the source, and returns the snapshot Vault holding one secret per
// requirement. An empty requirement set is valid and resolves to an empty
// Vault: Stage 03 has no credential consumers yet, so requiring none is a
// legitimate state, not a fault. Before the source is consulted, Resolve
// rejects environment requirements when Policy.AllowEnvironmentSource is
// false, and audits file permissions when Policy.StrictPermissions is true
// and the source is file-backed. Failures the source already classified pass
// through unchanged; a foreign error is wrapped as SECRET-RESOLVE-FAILED with
// a detail that cannot carry material.
func Resolve(ctx context.Context, src Source, policy Policy, reqs ...Requirement) (*Vault, error) {
	if err := validateRequirements(reqs); err != nil {
		return nil, err
	}
	if len(reqs) == 0 {
		return &Vault{}, nil
	}
	if src == nil {
		return nil, faults.New(faults.CategoryInternal, codeSecretResolveFailed,
			"resolving a non-empty credential set requires a source")
	}
	if !policy.AllowEnvironmentSource {
		for _, req := range reqs {
			if req.File == "" {
				return nil, faults.New(faults.CategoryConfiguration, codeSecretEnvForbidden,
					fmt.Sprintf("policy forbids the environment source, but requirement %q (consumer %q) has no file location",
						req.Name, req.Consumer))
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, faults.Wrap(err, faults.CategoryCancelled, codeSecretCancelled,
			"credential resolution was cancelled before the source was consulted")
	}
	if policy.StrictPermissions {
		if auditor, ok := src.(permissionAuditor); ok {
			if err := auditor.checkPermissions(ctx, reqs); err != nil {
				return nil, err
			}
		}
	}
	fetched, err := src.Fetch(ctx, reqs)
	if err != nil {
		var f *faults.Fault
		if errors.As(err, &f) {
			return nil, err
		}
		// The detail stays generic: a foreign error's own text is untrusted
		// and reaches diagnostics only through the wrapped cause.
		return nil, faults.Wrap(err, faults.CategoryResource, codeSecretResolveFailed,
			"the configured source failed while loading the required credentials")
	}
	wanted := make(map[string]struct{}, len(reqs))
	for _, req := range reqs {
		wanted[req.Name] = struct{}{}
		if _, ok := fetched[req.Name]; !ok {
			return nil, faults.New(faults.CategoryResource, codeSecretUnavailable,
				fmt.Sprintf("the source returned no credential for required credential %q (consumer %q)",
					req.Name, req.Consumer))
		}
	}
	for name := range fetched {
		if _, ok := wanted[name]; !ok {
			return nil, faults.New(faults.CategoryInternal, codeSecretUnexpected,
				fmt.Sprintf("the source returned a credential %q that no requirement asked for", name))
		}
	}
	// The requirements are copied so a caller that spread its own slice into
	// the variadic call cannot mutate the vault afterwards.
	return &Vault{
		requirements: append([]Requirement(nil), reqs...),
		secrets:      fetched,
	}, nil
}

// For returns the Scope holding the requirements the given consumer owns and
// the secrets they name. A consumer that owns no requirement is refused with
// SCOPE-UNKNOWN: it is not an error to hold zero secrets, but claiming a
// scope that owns nothing is either a wiring mistake or an attempt to probe
// the vault, and the detail lists the consumers that do exist.
func (v *Vault) For(consumer string) (*Scope, error) {
	var owned []Requirement
	for _, req := range v.requirements {
		if req.Consumer == consumer {
			owned = append(owned, req)
		}
	}
	if len(owned) == 0 {
		known := knownConsumers(v.requirements)
		detail := fmt.Sprintf("consumer %q owns no requirement in this vault", consumer)
		if len(known) == 0 {
			detail += "; the vault holds no requirements"
		} else {
			detail += fmt.Sprintf("; known consumers: %s", strings.Join(known, consumerListSeparator))
		}
		return nil, faults.New(faults.CategoryAuthorization, codeScopeUnknown, detail)
	}
	return &Scope{consumer: consumer, requirements: owned, secrets: v.secrets}, nil
}

// knownConsumers returns the sorted, de-duplicated consumers of a
// requirement set.
func knownConsumers(reqs []Requirement) []string {
	seen := make(map[string]struct{}, len(reqs))
	consumers := make([]string, 0, len(reqs))
	for _, req := range reqs {
		if _, ok := seen[req.Consumer]; ok {
			continue
		}
		seen[req.Consumer] = struct{}{}
		consumers = append(consumers, req.Consumer)
	}
	sort.Strings(consumers)
	return consumers
}

// Scope is one consumer's view of a resolved Vault: the requirements that
// consumer owns and the secrets they name. It grants nothing the consumer
// did not declare, so one component cannot read another component's
// credentials by knowing their names.
type Scope struct {
	consumer     string
	requirements []Requirement
	secrets      map[string]Secret
}

// Secret returns the secret granted to this consumer under the given
// credential name. A name the consumer does not own — another consumer's or
// nobody's — is refused with SECRET-NOT-GRANTED, an authorization fault: the
// vault holds the credential, and the decision to refuse is the scope's.
func (s *Scope) Secret(name string) (Secret, error) {
	for _, req := range s.requirements {
		if req.Name == name {
			return s.secrets[name], nil
		}
	}
	return Secret{}, faults.New(faults.CategoryAuthorization, codeSecretNotGranted,
		fmt.Sprintf("consumer %q has no grant for required credential %q", s.consumer, name))
}

// Names returns the credential names this scope grants, sorted.
func (s *Scope) Names() []string {
	names := make([]string, 0, len(s.requirements))
	for _, req := range s.requirements {
		names = append(names, req.Name)
	}
	sort.Strings(names)
	return names
}
