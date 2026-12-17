package kernel

import (
	"errors"

	"shelton/internal/approval"
	"shelton/internal/model"
)

// MapApprovalError maps approval service errors to model error codes.
func MapApprovalError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, approval.ErrUnknownRequest):
		return model.WrapError(model.CodeNotFound, "app.runtime.approval", err)
	case errors.Is(err, approval.ErrAlreadyResolved),
		errors.Is(err, approval.ErrConfirmationPending),
		errors.Is(err, approval.ErrDuplicateRequest):
		return model.WrapError(model.CodeConflict, "app.runtime.approval", err)
	case errors.Is(err, approval.ErrSessionRequired),
		errors.Is(err, approval.ErrInvalidDecision),
		errors.Is(err, approval.ErrInvalidRequest):
		return model.WrapError(model.CodeInvalidInput, "app.runtime.approval", err)
	default:
		return model.WrapError(model.CodeInternal, "app.runtime.approval", err)
	}
}
