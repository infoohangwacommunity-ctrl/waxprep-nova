package config

import (
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Prefix is the environment-variable namespace this package owns: every
// WAXPREP_-prefixed key belongs to the configuration, and every other key
// is ignored — with one reserved exception below.
const Prefix = "WAXPREP_"

// ReservedSecretsPrefix is the slice of the WAXPREP_ namespace owned by
// internal/secrets, not by this package: every key starting with it names a
// credential the environment source reads, so Load skips it instead of
// treating it as an unknown setting. The two packages derive the same
// prefix from their own vocabulary, and the cross-package integration test
// in internal/secrets proves a source carrying both a normal setting and a
// reserved secret variable loads cleanly and resolves the credential.
const ReservedSecretsPrefix = "WAXPREP_SECRET_"

// Setting-key constants: the fixed technical vocabulary of the WAXPREP_
// namespace. Any prefixed key outside this set is a fault, so a spelling
// mistake can never pass silently.
const (
	envNameEnv            = "WAXPREP_ENV"
	envNameLogLevel       = "WAXPREP_LOG_LEVEL"
	envNameTelEnabled     = "WAXPREP_TELEMETRY_ENABLED"
	envNameTelEndpoint    = "WAXPREP_TELEMETRY_ENDPOINT"
	envNameTelInsecure    = "WAXPREP_TELEMETRY_INSECURE"
	envNameTelSample      = "WAXPREP_TELEMETRY_SAMPLE"
	envNameTelInterval    = "WAXPREP_TELEMETRY_EXPORT_INTERVAL"
	envNameTelTimeout     = "WAXPREP_TELEMETRY_EXPORT_TIMEOUT"
	envNameTelQueue       = "WAXPREP_TELEMETRY_QUEUE"
	envNameTelBatch       = "WAXPREP_TELEMETRY_BATCH"
	envNameHealthAddr     = "WAXPREP_HEALTH_ADDRESS"
	envNameStartupTimeout = "WAXPREP_STARTUP_TIMEOUT"
	envNameDrainTimeout   = "WAXPREP_DRAIN_TIMEOUT"
	envNameStopTimeout    = "WAXPREP_STOP_TIMEOUT"
)

// Log-level token constants: the declared level vocabulary of
// WAXPREP_LOG_LEVEL. The parse switch dispatches on these named constants,
// never on inline literals.
const (
	levelTokenDebug = "debug"
	levelTokenInfo  = "info"
	levelTokenWarn  = "warn"
	levelTokenError = "error"
)

// Endpoint scheme constants: the only schemes a telemetry endpoint may use.
const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// Fault codes emitted by Load. They extend the stable CFG- vocabulary of
// configuration faults; a failed context uses the timeout and cancelled
// categories with its own codes.
const (
	codeUnknownSetting   = "CFG-UNKNOWN-SETTING"
	codeDuplicateSetting = "CFG-DUPLICATE-SETTING"
	codeInvalidValue     = "CFG-INVALID-VALUE"
	codeUnknownEnv       = "CFG-UNKNOWN-ENV"
	codeMissingRequired  = "CFG-MISSING-REQUIRED"
	codeProdRestriction  = "CFG-PROD-RESTRICTION"
	codeMissingSource    = "CFG-MISSING-SOURCE"
	codeMalformedEntry   = "CFG-MALFORMED-ENTRY"
	codeContextCancelled = "CFG-CONTEXT-CANCELLED"
	codeContextExpired   = "CFG-CONTEXT-EXPIRED"
)

// Safe built-in defaults, applied before any override is read. They are
// deliberately conservative so an unconfigured process starts validly —
// with one deliberate exception: the environment identity has no default.
// A deployment that forgets WAXPREP_ENV must not silently run as
// development, because the production-only restrictions would then not
// apply; the missing key is a configuration fault instead.
const (
	defaultLogLevel       = slog.LevelInfo
	defaultSampleRatio    = 1.0
	defaultExportInterval = 30 * time.Second
	defaultExportTimeout  = 10 * time.Second
	defaultQueueLimit     = 2048
	defaultBatchLimit     = 512
	defaultHealthAddress  = "127.0.0.1:19190"
	defaultStartupTimeout = 30 * time.Second
	defaultDrainTimeout   = 15 * time.Second
	defaultStopTimeout    = 20 * time.Second
)

// Constraint bounds. The constraint phrases in fault details describe these
// same bounds, so the detail and the check cannot drift apart.
const (
	minSampleRatio    = 0.0
	maxSampleRatio    = 1.0
	maxExportInterval = 10 * time.Minute
	maxExportTimeout  = 5 * time.Minute
	minQueueLimit     = 1
	maxQueueLimit     = 65536
	maxStartupTimeout = 10 * time.Minute
	maxDrainTimeout   = 5 * time.Minute
	maxStopTimeout    = 10 * time.Minute

	// The valid TCP port range a health listener may bind. A port outside
	// it is refused at configuration load, not discovered later when the
	// listener fails to bind.
	minTCPPort = 1
	maxTCPPort = 65535

	// The only path a telemetry endpoint may carry: none at all, or a lone
	// trailing slash. The signal-specific paths are appended by the
	// observability system, so an endpoint that already carries one is a
	// contract violation, not a base address.
	emptyPath = ""
	slashPath = "/"
)

// Small technical separators, named so no inline literal carries meaning.
const (
	pairSeparator = "="
	lineSeparator = "\n"
)

// builder accumulates defaults, parsed overrides and the derived display
// forms while one Load call runs, then hands back an immutable Config. It
// exists only inside that single call, so the Config type itself never
// gains a mutating method.
type builder struct {
	cfg    Config
	seen   map[string]bool
	envSet bool
}

// newBuilder starts from the safe built-in defaults, with the environment
// identity deliberately unset: only an explicit WAXPREP_ENV selects it.
func newBuilder() *builder {
	return &builder{
		cfg: Config{
			logging: Logging{
				Level: defaultLogLevel,
			},
			telemetry: Telemetry{
				SampleRatio:    defaultSampleRatio,
				ExportInterval: defaultExportInterval,
				ExportTimeout:  defaultExportTimeout,
				QueueLimit:     defaultQueueLimit,
				BatchLimit:     defaultBatchLimit,
			},
			health: Health{
				Address: defaultHealthAddress,
			},
			lifecycle: Lifecycle{
				StartupTimeout: defaultStartupTimeout,
				DrainTimeout:   defaultDrainTimeout,
				StopTimeout:    defaultStopTimeout,
			},
			levelName: levelTokenInfo,
		},
		seen: make(map[string]bool),
	}
}

// apply parses one recognised setting into the builder. The default arm
// turns any prefixed key outside the setting vocabulary into a fault.
func (b *builder) apply(key, value string) error {
	switch key {
	case envNameEnv:
		return b.applyEnvironment(value)
	case envNameLogLevel:
		return b.applyLogLevel(value)
	case envNameTelEnabled:
		return b.applyBoolSetting(envNameTelEnabled, value, &b.cfg.telemetry.Enabled)
	case envNameTelInsecure:
		return b.applyBoolSetting(envNameTelInsecure, value, &b.cfg.telemetry.Insecure)
	case envNameTelEndpoint:
		return b.applyEndpoint(value)
	case envNameTelSample:
		return b.applySampleRatio(value)
	case envNameTelInterval:
		return b.applyDurationSetting(envNameTelInterval, value, maxExportInterval, &b.cfg.telemetry.ExportInterval)
	case envNameTelTimeout:
		return b.applyDurationSetting(envNameTelTimeout, value, maxExportTimeout, &b.cfg.telemetry.ExportTimeout)
	case envNameTelQueue:
		return b.applyIntSetting(envNameTelQueue, value, minQueueLimit, maxQueueLimit, &b.cfg.telemetry.QueueLimit)
	case envNameTelBatch:
		return b.applyIntSetting(envNameTelBatch, value, minQueueLimit, maxQueueLimit, &b.cfg.telemetry.BatchLimit)
	case envNameHealthAddr:
		return b.applyHealthAddress(value)
	case envNameStartupTimeout:
		return b.applyDurationSetting(envNameStartupTimeout, value, maxStartupTimeout, &b.cfg.lifecycle.StartupTimeout)
	case envNameDrainTimeout:
		return b.applyDurationSetting(envNameDrainTimeout, value, maxDrainTimeout, &b.cfg.lifecycle.DrainTimeout)
	case envNameStopTimeout:
		return b.applyDurationSetting(envNameStopTimeout, value, maxStopTimeout, &b.cfg.lifecycle.StopTimeout)
	default:
		return faults.New(faults.CategoryConfiguration, codeUnknownSetting, settingDetail(key, "is not a recognised setting in the "+Prefix+" namespace"))
	}
}

// applyEnvironment parses WAXPREP_ENV. A name outside the declared
// environments is a fault, never a silent fallback, and the key has no
// default: an explicit selection is required at validation time.
func (b *builder) applyEnvironment(value string) error {
	env := Environment(value)
	if !env.Valid() {
		return faults.New(faults.CategoryConfiguration, codeUnknownEnv, settingDetail(envNameEnv, "must name one of the declared environments"))
	}
	b.cfg.env = env
	b.envSet = true
	return nil
}

// applyLogLevel parses WAXPREP_LOG_LEVEL by dispatching on the named level
// tokens; anything else is a fault. The matched token is kept as the
// canonical level name Summary renders.
func (b *builder) applyLogLevel(value string) error {
	var level slog.Level
	switch value {
	case levelTokenDebug:
		level = slog.LevelDebug
	case levelTokenInfo:
		level = slog.LevelInfo
	case levelTokenWarn:
		level = slog.LevelWarn
	case levelTokenError:
		level = slog.LevelError
	default:
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameLogLevel, "must be one of the declared level tokens"))
	}
	b.cfg.logging.Level = level
	b.cfg.levelName = value
	return nil
}

// applyBoolSetting parses one boolean setting with strconv.ParseBool.
func (b *builder) applyBoolSetting(key, value string, target *bool) error {
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, "must be a boolean accepted by strconv.ParseBool"))
	}
	*target = parsed
	return nil
}

// applySampleRatio parses WAXPREP_TELEMETRY_SAMPLE and enforces the closed
// [0, 1] range. NaN is rejected explicitly because it compares false
// against both bounds and would otherwise slip through.
func (b *builder) applySampleRatio(value string) error {
	ratio, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelSample, "must be a number"))
	}
	if math.IsNaN(ratio) || ratio < minSampleRatio || ratio > maxSampleRatio {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelSample, fmt.Sprintf("must be a number within [%g, %g]", minSampleRatio, maxSampleRatio)))
	}
	b.cfg.telemetry.SampleRatio = ratio
	return nil
}

// applyDurationSetting parses one duration setting and enforces its
// strictly-positive, upper-bounded range.
func (b *builder) applyDurationSetting(key, value string, upper time.Duration, target *time.Duration) error {
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, "must be a duration accepted by time.ParseDuration"))
	}
	if parsed <= 0 || parsed > upper {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, "must be greater than zero and at most "+upper.String()))
	}
	*target = parsed
	return nil
}

// applyIntSetting parses one integer setting and enforces its closed range.
// The batch limit's cross-field fit within the queue limit is checked in
// validate, because source order must not decide whether it holds.
func (b *builder) applyIntSetting(key, value string, lower, upper int, target *int) error {
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, "must be an integer"))
	}
	if parsed < lower || parsed > upper {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, fmt.Sprintf("must be an integer within [%d, %d]", lower, upper)))
	}
	*target = parsed
	return nil
}

// applyHealthAddress parses WAXPREP_HEALTH_ADDRESS as a host:port listener
// address: both parts must be present, the port numeric, and the port inside
// the valid TCP range, so an unbindable address is refused at configuration
// load instead of being discovered when the listener fails to bind.
func (b *builder) applyHealthAddress(value string) error {
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameHealthAddr, "must be a host:port address"))
	}
	if host == "" || port == "" {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameHealthAddr, "must be a host:port address with a non-empty host and port"))
	}
	portNum, err := strconv.Atoi(port)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameHealthAddr, "must be a host:port address with a numeric port"))
	}
	if portNum < minTCPPort || portNum > maxTCPPort {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue,
			settingDetail(envNameHealthAddr, fmt.Sprintf("must be a host:port address with a TCP port within [%d, %d]", minTCPPort, maxTCPPort)))
	}
	b.cfg.health.Address = value
	return nil
}

// applyEndpoint parses WAXPREP_TELEMETRY_ENDPOINT as the collector's base
// address: an absolute http or https URL with a non-empty host and nothing
// else. Embedded credentials, a query string, a fragment or any
// signal-specific path are contract violations and are refused, because the
// observability system appends the standard signal paths itself and
// credentials belong to the secrets subsystem, not to a configuration
// string. The scheme://host display form Summary renders is derived here.
func (b *builder) applyEndpoint(value string) error {
	parsed, err := url.Parse(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelEndpoint, "must be an absolute http or https URL with a host"))
	}
	if !parsed.IsAbs() || parsed.Host == "" || (parsed.Scheme != schemeHTTP && parsed.Scheme != schemeHTTPS) {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelEndpoint, "must be an absolute http or https URL with a host"))
	}
	if parsed.User != nil {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelEndpoint, "must not carry credentials in the URL; authentication material belongs to the secrets subsystem"))
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelEndpoint, "must be a base address without a query string or fragment"))
	}
	if parsed.Path != emptyPath && parsed.Path != slashPath {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelEndpoint, "must be the collector base address; the signal paths are appended by the observability system"))
	}
	b.cfg.telemetry.Endpoint = value
	b.cfg.endpointScheme = parsed.Scheme
	b.cfg.endpointDisplay = parsed.Scheme + "://" + parsed.Host
	return nil
}

// validate enforces the cross-field rules once every override is parsed:
// the environment identity was selected explicitly, the batch limit fits
// the queue limit, a required endpoint exists when telemetry is enabled, an
// http endpoint needs the explicit insecure permission, and production
// keeps its stricter policy.
func (b *builder) validate() error {
	if !b.envSet {
		return faults.New(faults.CategoryConfiguration, codeMissingRequired,
			settingDetail(envNameEnv, "is required; the deployment environment must be selected explicitly and has no default"))
	}
	telemetry := b.cfg.telemetry
	if telemetry.BatchLimit > telemetry.QueueLimit {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelBatch, "must not exceed "+envNameTelQueue))
	}
	if telemetry.Enabled && telemetry.Endpoint == "" {
		return faults.New(faults.CategoryConfiguration, codeMissingRequired, settingDetail(envNameTelEndpoint, "is required when "+envNameTelEnabled+" is true"))
	}
	if telemetry.Endpoint != "" && b.cfg.endpointScheme == schemeHTTP && !telemetry.Insecure {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue,
			settingDetail(envNameTelEndpoint, "must use https unless "+envNameTelInsecure+" is true"))
	}
	if b.cfg.env != EnvironmentProduction {
		return nil
	}
	if telemetry.Insecure {
		return faults.New(faults.CategoryConfiguration, codeProdRestriction, settingDetail(envNameTelInsecure, "must be false in production"))
	}
	return nil
}

// settingDetail renders the privacy-safe form of a configuration fault
// detail: the setting key and the failed constraint, never the value the
// operator supplied.
func settingDetail(key, constraint string) string {
	return key + " " + constraint
}
