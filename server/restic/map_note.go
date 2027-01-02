package restic

// The note kept beside a map: what the server says about it.

import (
	json "encoding/json"
	time "time"
)

// mapNote is a map's note as JSON, in the order the fields are kept in.
func mapNote( kept *Kept ) ( note []byte , err error ) {
	note , err = json.Marshal( struct {
		Repo        string `json:"repo"`
		Fingerprint string `json:"fingerprint"`
		MadeAt      string `json:"made_at"`
		Facts
	}{ kept.Repo , kept.Fingerprint , kept.MadeAt.UTC().Format( time.RFC3339Nano ) , kept.Facts } )
	return
}
