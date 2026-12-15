package qtls

import (
	"errors"
	"io"
	"net"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/http3"
)

type quicError struct {
	err   error
	isEOF bool
}

func WrapError(err error) error {
	if err == nil {
		return nil
	}
	var streamErr *quic.StreamError
	if errors.As(err, &streamErr) && streamErr.ErrorCode == 0 {
		return &quicError{err: err, isEOF: !streamErr.Remote}
	}
	var transportErr *quic.TransportError
	if errors.As(err, &transportErr) && transportErr.ErrorCode == quic.NoError {
		return &quicError{err: err}
	}
	var appErr *quic.ApplicationError
	if errors.As(err, &appErr) && appErr.Remote && appErr.ErrorCode == 0 {
		return &quicError{err: err}
	}
	var h3Err *http3.Error
	if errors.As(err, &h3Err) && (h3Err.ErrorCode == http3.ErrCodeNoError || h3Err.ErrorCode == http3.ErrCodeRequestCanceled) {
		return &quicError{err: err}
	}
	return err
}

func (e *quicError) Error() string {
	return e.err.Error()
}

func (e *quicError) Unwrap() error {
	return e.err
}

func (e *quicError) Is(target error) bool {
	switch target {
	case net.ErrClosed:
		return true
	case io.EOF:
		return e.isEOF
	}
	return false
}
