package jethub

import "fmt"

// HTTPError is a non-2xx upstream response with its body preserved for error
// classification.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	body := e.Body
	if len(body) > 256 {
		body = body[:256]
	}
	return fmt.Sprintf("jethub: upstream HTTP %d: %s", e.Status, body)
}
