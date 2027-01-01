package api

import (
	"net/http"
	"time"
)

// CassetteFrame is one recorded request with its response.
type CassetteFrame struct {
	Offset   time.Duration // from the start of the recording to the request
	Request  CassetteRequest
	Response CassetteResponse
}

// CassetteRequest is a recorded request.
type CassetteRequest struct {
	Method string
	URL    string // path and query, as sent by the client
	Host   string
	Header http.Header
	Body   []byte
	// BodyOmitted means that there was a body that is not in the recording.
	BodyOmitted bool
}

// CassetteResponse is a recorded response.
type CassetteResponse struct {
	Status      int
	Header      http.Header
	Body        []byte
	BodyOmitted bool
	Latency     time.Duration // until the response headers
}
