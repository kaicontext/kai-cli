// Package envflag reads on/off switches from the environment.
package envflag

import (
	"os"
	"strings"
)

// On reports whether the environment variable name is set to a value that
// means on: 1, true, on or yes, in any case, ignoring surrounding space.
// Unset, empty and every other value mean off.
func On(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}
