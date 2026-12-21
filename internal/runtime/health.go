package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// The health service's fixed technical vocabulary: component name, endpoint
// paths, status tokens, protocol headers and the network. The endpoint
// paths and status tokens are the wire contract the executable's supervisor
// polls; they never change at runtime.
const (
	componentNameHealth = "health"

	healthLivePath    = "/health/live"
	healthReadyPath   = "/health/ready"
	statusOK          = "ok"
	statusUnavailable = "unavailable"

	networkTCP        = "tcp"
	contentTypeJSON   = "application/json"
	headerAllow       = "Allow"
	headerContentType = "Content-Type"

	logDiscardPrefix = ""
	logNoFlags       = 0
)

// Prober answers the two health questions the endpoints report. The Runtime
// implements it, so the health endpoints and the lifecycle can never
// disagree about what ready and live mean.
type Prober interface {
	// Live reports whether the process is worth leaving alive.
	Live() bool
	// Ready reports whether the process is currently serving.
	Ready() bool
}

// HealthService is the health Component: a minimal HTTP server that answers
// liveness and readiness for a supervisor. It owns exactly two endpoints —
// /health/live and /health/ready — and nothing else: no pprof, no
// configuration surface, no request payloads. The server logs nothing
// itself, so the application's operational record stays entirely with the
// configured logger.
//
// The zero value is not usable; construct one with NewHealthService, Bind a
// Prober, and hand the service to a Runtime. A HealthService is safe for
// concurrent use.
type HealthService struct {
	// mu guards the mutable wiring below: the prober, the bound listener,
	// the server and the lifecycle flags.
	mu sync.Mutex
	// address is the validated host:port the listener binds on.
	address string
	// prober answers the health questions; nil until Bind.
	prober Prober
	// listener is the bound listener; nil until Start succeeds.
	listener net.Listener
	// server is the HTTP server; nil until Start succeeds.
	server *http.Server
	// serveDone closes when the serve goroutine has returned.
	serveDone chan struct{}
	// started flips on the first Start.
	started bool
	// stopping flips when the one-time Stop begins draining, because the
	// service must stop claiming readiness from that moment even though the
	// drain has not finished.
	stopping bool
	// stopped flips only once the serve goroutine has actually ended,
	// gracefully or by force — never before.
	stopped bool
	// stopOnce makes Stop one operation for the service's whole lifetime:
	// the first call drains, and every later call returns the same result.
	stopOnce sync.Once
	// stopErr is the first Stop's result, written inside Once.Do and read
	// only after Do returns, which establishes the ordering.
	stopErr error
}

// healthStatus is the wire form of both endpoints' responses: one JSON
// object with a single status token. The struct exists so the response
// cannot accidentally grow payload-bearing fields.
type healthStatus struct {
	Status string `json:"status"`
}

// probeKind selects which health question one request answers. It is a
// distinct type so a path string can never select a probe.
type probeKind int

// The two probe kinds, one per endpoint.
const (
	probeKindLive probeKind = iota
	probeKindReady
)

// NewHealthService validates the listener address and returns the unbound
// health service. The address must already be in host:port form
// (net.SplitHostPort accepts it); the service binds only when the runtime
// starts it. An invalid address is a validation fault.
func NewHealthService(address string) (*HealthService, error) {
	if _, _, err := net.SplitHostPort(address); err != nil {
		return nil, faults.Wrap(err, faults.CategoryValidation, codeInvalidAddress, detailInvalidAddress)
	}
	return &HealthService{address: address}, nil
}

// Bind supplies the Prober the endpoints consult. It must be called before
// the runtime starts the service; Start fails with RUNTIME-PROBER-MISSING
// otherwise, because endpoints with nothing to ask would report fiction.
func (h *HealthService) Bind(p Prober) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prober = p
}

// Name returns the health service's fixed component name.
func (h *HealthService) Name() string {
	return componentNameHealth
}

// Start binds the configured address and begins serving the two health
// endpoints. A missing prober, a second start, or a listener that cannot
// bind is a fault; on a bind failure the service owns nothing. The serve
// goroutine is owned by the service and ends when the listener closes.
func (h *HealthService) Start(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.started {
		return faults.New(faults.CategoryInternal, codeAlreadyStarted, detailAlreadyStarted)
	}
	if h.prober == nil {
		return faults.New(faults.CategoryConfiguration, codeProberMissing, detailProberMissing)
	}
	listener, err := net.Listen(networkTCP, h.address)
	if err != nil {
		return faults.Wrap(err, faults.CategoryResource, codePortBindFailed, detailPortBindFailed)
	}
	// The error log is routed to a discard writer so the server stays silent:
	// the application's operational record belongs to the configured logger,
	// and the stdlib's default would print to process stderr.
	silentErrorLog := log.New(io.Discard, logDiscardPrefix, logNoFlags)
	server := &http.Server{
		Handler:           h.newMux(),
		ReadHeaderTimeout: healthHeaderTimeout,
		ErrorLog:          silentErrorLog,
	}
	h.listener = listener
	h.server = server
	h.started = true
	h.serveDone = make(chan struct{})
	go func() {
		defer close(h.serveDone)
		// Serve returns a non-nil error exactly when the listener closes —
		// the shutdown path — so the result is intentionally ignored: the
		// error carries no information Stop has not already decided on.
		_ = server.Serve(listener)
	}()
	return nil
}

// Report describes the service's readiness contribution: ready while the
// listener is bound and the service is neither draining nor stopped. The
// readiness claim is withdrawn the moment draining begins, not when it
// happens to finish.
func (h *HealthService) Report(ctx context.Context) Report {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.started || h.stopping || h.stopped {
		return Report{Ready: false, Detail: detailHealthNotBound}
	}
	return Report{Ready: true, Detail: boundDetail(h.listener.Addr().String())}
}

// Stop stops admitting new requests immediately and drains the active ones
// within ctx, then waits, still bounded by that budget, for the serve
// goroutine to end. When the budget is not enough — Shutdown returns the
// context error, or the serve goroutine does not end in time — the service
// escalates and force-closes the listeners and every active connection
// (http.Server.Close), so an in-flight health request is actually
// terminated rather than left dangling past its deadline.
//
// Stop is one operation for the service's whole lifetime: the first call
// does the work, and every later call — concurrent or not — waits for the
// first to finish and returns the same result. A stop that failed is
// therefore never repainted as a clean success by a second call: the second
// caller observes the first's fault. A Stop of a service that never started
// returns nil: there is nothing to stop and no failure to invent.
func (h *HealthService) Stop(ctx context.Context) error {
	h.mu.Lock()
	started := h.started
	h.mu.Unlock()
	if !started {
		return nil
	}
	h.stopOnce.Do(func() { h.stopErr = h.performStop(ctx) })
	return h.stopErr
}

// performStop runs the one-time drain behind Stop. The lifecycle flags stay
// honest about what actually happened: stopping is set before the drain
// begins, so readiness is withdrawn immediately; stopped is set only after
// the serve goroutine has really ended. The first call's context governs
// the whole drain; later Stop calls observe the stored result instead of
// running a second drain of their own.
func (h *HealthService) performStop(ctx context.Context) error {
	h.mu.Lock()
	h.stopping = true
	server := h.server
	serveDone := h.serveDone
	h.mu.Unlock()

	shutdownErr := server.Shutdown(ctx)
	if shutdownErr != nil {
		// The graceful drain exceeded its budget. Close the listeners and
		// every active connection now: an in-flight request must actually
		// end, not merely be abandoned by the graceful path. Close's own
		// result is ErrServerClosed — Shutdown already closed the listener —
		// or repeats the failure Shutdown reported; the drain fault below is
		// the verdict either way.
		_ = server.Close()
	}
	// Serve returns when its listener closes — Shutdown or Close closed it —
	// so the serve goroutine ends here by construction, not by luck.
	<-serveDone
	h.mu.Lock()
	h.stopped = true
	h.mu.Unlock()
	if shutdownErr != nil {
		return faults.Wrap(shutdownErr, faults.CategoryShutdown, codeHealthDrain, detailHealthDrain)
	}
	return nil
}

// newMux builds the fixed endpoint set: the two health paths and nothing
// else. Any other path falls to the mux's own not-found handler, and the
// two handlers answer only GET.
func (h *HealthService) newMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc(healthLivePath, h.serveLive)
	mux.HandleFunc(healthReadyPath, h.serveReady)
	return mux
}

// serveLive answers the liveness endpoint.
func (h *HealthService) serveLive(w http.ResponseWriter, r *http.Request) {
	h.serveHealth(w, r, probeKindLive)
}

// serveReady answers the readiness endpoint.
func (h *HealthService) serveReady(w http.ResponseWriter, r *http.Request) {
	h.serveHealth(w, r, probeKindReady)
}

// serveHealth writes one health answer: a GET is answered with the
// selected probe's verdict as a single-token JSON object — 200 with
// {"status":"ok"} when the probe passes, 503 with
// {"status":"unavailable"} when it does not. Any other method is refused
// with 405; other paths never reach this handler.
func (h *HealthService) serveHealth(w http.ResponseWriter, r *http.Request, kind probeKind) {
	if r.Method != http.MethodGet {
		w.Header().Set(headerAllow, http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	statusToken := statusUnavailable
	responseCode := http.StatusServiceUnavailable
	if h.answer(kind) {
		statusToken = statusOK
		responseCode = http.StatusOK
	}
	payload, err := json.Marshal(healthStatus{Status: statusToken})
	if err != nil {
		// The vocabulary is two fixed tokens, so a marshal failure is a
		// programming defect surfaced as a bare 500 rather than a silent
		// answer.
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set(headerContentType, contentTypeJSON)
	w.WriteHeader(responseCode)
	_, _ = w.Write(payload)
}

// answer asks the bound prober one health question under the wiring lock.
// A missing prober answers false: an endpoint that has nothing to ask
// reports the unhealthiest truth it has, never fiction.
func (h *HealthService) answer(kind probeKind) bool {
	h.mu.Lock()
	prober := h.prober
	h.mu.Unlock()
	if prober == nil {
		return false
	}
	if kind == probeKindReady {
		return prober.Ready()
	}
	return prober.Live()
}

// boundDetail renders the ready report's operational detail with the bound
// listener address.
func boundDetail(address string) string {
	return fmt.Sprintf(detailHealthBound, address)
}
