package kernel

import "shelton/internal/model"

func SessionDeletingError() error {
	return model.NewError(model.CodeSessionDeleting, "app.runtime.delete_session",
		"session is being deleted; retry after the delete completes")
}
