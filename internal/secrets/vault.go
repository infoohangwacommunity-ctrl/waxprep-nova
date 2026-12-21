package secrets

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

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
// through For. A Vault is safe for concurrent use; Close destroys its
// contents once, at the end of the owning component's lifecycle.
type Vault struct {
	requirements []Requirement
	// mu guards the secrets map and the closed flag; For, Scope.Secret and
	// Close take it, so a scope can never observe a half-destroyed vault.
	mu      sync.Mutex
	closed  bool
	secrets map[string]Secret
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

// Close destroys the vault's contents: every secret it holds is wiped in
// place and the vault refuses every later scope claim or secret grant with
// SECRET-VAULT-CLOSED. It implements io.Closer, so the component that owns
// the vault can hand it to its own cleanup path — when a future stage's
// component holds a vault, its Stop must Close the vault, the same way it
// closes every other resource it owns.
//
// Scopes handed out before Close keep their grants but answer SECRET-VAULT-
// CLOSED afterwards, and wiping clears the backing buffer of every Secret
// value already handed to a consumer, to the limit Go's memory model allows:
// a consumer that retained the Use buffer beyond its callback already holds
// zeroes, because Use clears its temporary copy, and only a deliberate copy
// made inside a callback could outlive the wipe. Close is idempotent and
// safe for concurrent use; the returned error is always nil, because wiping
// a buffer in place cannot fail.
func (v *Vault) Close() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return nil
	}
	for name, secret := range v.secrets {
		// Secret is a value type in the map; wipe the copy and store the
		// wiped value back so the cleared buffer is the one every scope
		// and every outstanding copy points at.
		secret.Wipe()
		v.secrets[name] = secret
	}
	v.closed = true
	return nil
}

// For returns the Scope holding the requirements the given consumer owns
// and the secrets they name. A consumer that owns no requirement is refused
// with SCOPE-UNKNOWN: it is not an error to hold zero secrets, but claiming a
// scope that owns nothing is either a wiring mistake or an attempt to probe
// the vault, and the detail lists the consumers that do exist. Claiming a
// scope from a closed vault is refused with SECRET-VAULT-CLOSED.
func (v *Vault) For(consumer string) (*Scope, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return nil, faults.New(faults.CategoryShutdown, codeVaultClosed,
			fmt.Sprintf("the vault has been closed; consumer %q cannot claim a scope", consumer))
	}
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
	return &Scope{consumer: consumer, requirements: owned, vault: v}, nil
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
// consumer owns and the grants those requirements name. It grants nothing
// the consumer did not declare, so one component cannot read another
// component's credentials by knowing their names. The scope reads through
// the vault, so a vault closed after the scope was claimed answers
// SECRET-VAULT-CLOSED instead of serving from destroyed storage.
type Scope struct {
	consumer     string
	requirements []Requirement
	vault        *Vault
}

// Secret returns the secret granted to this consumer under the given
// credential name. A name the consumer does not own — another consumer's or
// nobody's — is refused with SECRET-NOT-GRANTED, an authorization fault: the
// vault holds the credential, and the decision to refuse is the scope's. A
// closed vault is refused with SECRET-VAULT-CLOSED.
func (s *Scope) Secret(name string) (Secret, error) {
	v := s.vault
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return Secret{}, faults.New(faults.CategoryShutdown, codeVaultClosed,
			fmt.Sprintf("the vault holding required credential %q has been closed", name))
	}
	for _, req := range s.requirements {
		if req.Name == name {
			return v.secrets[name], nil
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
