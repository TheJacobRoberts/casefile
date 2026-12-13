// Package logging builds the structured JSON logger used by every service.
package logging

import (
	"io"
	"log/slog"
)

// New returns a JSON slog logger tagged with the service name.
func New(w io.Writer, service string) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, nil)).With("service", service)
}
