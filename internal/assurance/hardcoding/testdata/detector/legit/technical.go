// Negative control: legitimate technical states and protocol values.
package legit

import (
	"net/http"
	"strings"
)

// DeliveryState is a declared technical state, not natural language.
type DeliveryState string

const (
	StateDelivered DeliveryState = "delivered"
	StateFailed    DeliveryState = "failed"
	StatePending   DeliveryState = "pending"
)

func IsFinal(state DeliveryState) bool {
	return state == StateDelivered || state == StateFailed
}

func StateName(raw string) (DeliveryState, bool) {
	state := DeliveryState(raw)
	switch state {
	case StateDelivered, StateFailed, StatePending:
		return state, true
	}
	return "", false
}

func ContentTypeIsJSON(header http.Header) bool {
	return header.Get("Content-Type") == "application/json"
}

func IsRetryable(code int) bool {
	switch code {
	case 429, 502, 503:
		return true
	}
	return false
}

func HasBearer(auth string) bool {
	return strings.HasPrefix(auth, "Bearer ")
}

var configKeys = []string{
	"retry-count",
	"timeout-seconds",
	"max-frame-bytes",
	"pool/size",
}
