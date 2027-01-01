// Package api holds the SplitLine types that other programs may use.
package api

// DiffResult is the outcome of comparing a primary and a shadow response.
type DiffResult struct {
	Match       bool         `json:"match"`
	Differences []Difference `json:"differences"`
	// Truncated means that there are more differences than were recorded.
	Truncated bool `json:"truncated,omitempty"`
}

// Part is the piece of a response that differs.
type Part string

const (
	PartStatus  Part = "status"
	PartHeader  Part = "header"
	PartBody    Part = "body"
	PartLatency Part = "latency" // values are milliseconds
)

// Kind is the way in which two values differ.
type Kind string

const (
	KindMissing Kind = "missing" // only the primary has it
	KindExtra   Kind = "extra"   // only the shadow has it
	KindType    Kind = "type"    // the JSON types differ
	KindChanged Kind = "changed"
)

// Difference is one deviation of the shadow response.
type Difference struct {
	Part Part `json:"part"`
	// Path locates a body value, such as $.items.0.id. Keys that are not plain
	// words are quoted: $["a.b"]. For a header it is the name, and for latency
	// the limit that was exceeded.
	Path    string `json:"path,omitempty"`
	Kind    Kind   `json:"kind"`
	Primary any    `json:"primary,omitempty"`
	Shadow  any    `json:"shadow,omitempty"`
}
