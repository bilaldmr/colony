// Package errs holds the error helpers and sentinel errors shared by every module.
package errs

import "errors"

var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
)

type wrapped struct {
	msg string
	err error
}

func (w *wrapped) Error() string { return w.msg + ": " + w.err.Error() }
func (w *wrapped) Unwrap() error { return w.err }

// Wrap returns "msg: err", keeping err for errors.Is and errors.As. A nil err stays nil.
func Wrap(msg string, err error) error {
	if err == nil {
		return nil
	}
	return &wrapped{msg: msg, err: err}
}
