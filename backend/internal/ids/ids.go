// Package ids validates the identifiers the API accepts, so callers can reject malformed ones before they reach the database.
package ids

import "regexp"

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Valid reports whether s is a lowercase canonical UUID.
func Valid(s string) bool { return uuidRe.MatchString(s) }
