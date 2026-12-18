// Package geoerr provides the messages for errors originated by GeoZarr while
// preserving the shared geodesy sentinel errors for errors.Is.
package geoerr

import geodesy "github.com/solomonsealed/geodesy-go"

type localError struct {
	message string
	cause   error
}

func (e localError) Error() string { return e.message }
func (e localError) Unwrap() error { return e.cause }

var (
	Unsupported   error = localError{"geozarr: unsupported", geodesy.ErrUnsupported}
	OutsideDomain error = localError{"geozarr: coordinate outside the projection domain", geodesy.ErrOutsideDomain}
)
