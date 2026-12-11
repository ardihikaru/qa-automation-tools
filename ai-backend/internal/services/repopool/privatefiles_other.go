//go:build !linux

package repopool

import (
	"context"
	"errors"
)

var errPrivateUnsupported = errors.New("private files are supported on Linux only")

// ListPrivate is Linux-only (fd-relative, O_NOFOLLOW file access).
func (p *Pool) ListPrivate(string) ([]PrivateFile, error) { return nil, errPrivateUnsupported }

// ReadPrivate is Linux-only.
func (p *Pool) ReadPrivate(string, string) ([]byte, PrivateFile, error) {
	return nil, PrivateFile{}, errPrivateUnsupported
}

// WritePrivate is Linux-only.
func (p *Pool) WritePrivate(context.Context, string, string, []byte) (PrivateFile, error) {
	return PrivateFile{}, errPrivateUnsupported
}

// DeletePrivate is Linux-only.
func (p *Pool) DeletePrivate(context.Context, string, string) error { return errPrivateUnsupported }
