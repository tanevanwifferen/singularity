package beads

import "encoding/json"

// Metadata is the free-form `metadata` object of an issue. Its values can be
// any JSON type.
type Metadata map[string]any

// UnmarshalJSON tolerates metadata that is not an object: it is dropped, so
// that one odd issue cannot make a whole listing unreadable.
func (m *Metadata) UnmarshalJSON(data []byte) error {
	var object map[string]any
	if err := json.Unmarshal(data, &object); err != nil {
		object = nil
	}
	*m = object
	return nil
}

// String is the value of key when it is a string, else "".
func (m Metadata) String(key string) string {
	s, _ := m[key].(string)
	return s
}

// EdgeMetadata is the `metadata` of a dependency edge: bd writes it as a
// string that holds JSON, such as {"gate": "any-children"}.
type EdgeMetadata string

// UnmarshalJSON keeps a string and drops anything else. The embedded shape
// of `bd show` can put the other issue's metadata object here.
func (m *EdgeMetadata) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		text = ""
	}
	*m = EdgeMetadata(text)
	return nil
}

// anyChildren reports whether a waits-for edge has the gate that one closed
// child opens. Without it, bd waits for all children.
func (m EdgeMetadata) anyChildren() bool {
	var gate struct {
		Gate string `json:"gate"`
	}
	return json.Unmarshal([]byte(m), &gate) == nil && gate.Gate == "any-children"
}

// The metadata keys singularity writes on the beads of a feature run, and the
// values of MetaState that mean the run no longer holds the bead.
const (
	MetaRun    = "singl.run"
	MetaBranch = "singl.branch"
	MetaState  = "singl.state"
	// MetaCommits names, as repo@hash, the commits of a bead that is done on
	// a run's branch.
	MetaCommits = "singl.commits"

	metaStateAbandoned = "abandoned"
	metaStateLanded    = "landed"
)
