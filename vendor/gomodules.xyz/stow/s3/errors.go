package s3

import (
	"errors"

	"github.com/aws/smithy-go"
)

// isAPIErrorCode reports whether err is a service error with the given code.
func isAPIErrorCode(err error, code string) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == code
}

// isNotFound reports whether err is the bare 404 that HEAD requests produce.
func isNotFound(err error) bool {
	return isAPIErrorCode(err, "NotFound")
}
