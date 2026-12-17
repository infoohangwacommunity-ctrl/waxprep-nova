package sample

import "errors"

func headers() map[string]string {
	return map[string]string{
		"Content-Type":  "application/json",
		"Authorization": "Bearer token",
		"Accept":        "application/json",
	}
}

func validateStatus(status string) error {
	switch status {
	case "delivered":
		return nil
	case "failed":
		return errors.New("delivery failed for a technical reason")
	default:
		return errors.New("unknown delivery state")
	}
}
