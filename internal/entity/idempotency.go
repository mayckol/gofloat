package entity

// IdempotencyKey names one operation of a client on POST /cargoes or POST /cargoes/{id}/tracking (Q16).
// A retry sends the same key and the same body; Path is the real request path, never the route pattern.
type IdempotencyKey struct {
	Method      string
	Path        string
	Key         string
	RequestHash []byte // SHA-256 of the raw body
}

// Answer is a successful response as it was sent: kept with its key so a retry gets the same answer.
// The service stores it and gives it back without reading it.
type Answer struct {
	Status  int
	Headers map[string]string
	Body    []byte
}
