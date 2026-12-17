package app

import (
	"context"

	"shelton/internal/app/kernel"
)

// localCommandPlaneAdapter maps the app local command plane to the kernel
// transport-neutral CommandPlane port.
type localCommandPlaneAdapter struct {
	plane *localCommandPlane
}

func (a localCommandPlaneAdapter) Command(ctx context.Context, key, text string, queue bool) (kernel.CommandPlaneResult, error) {
	if a.plane == nil {
		return kernel.CommandPlaneResult{}, nil
	}
	response, err := a.plane.Command(ctx, key, text, queue)
	if err != nil {
		return kernel.CommandPlaneResult{}, err
	}
	return kernel.CommandPlaneResult{
		Key: response.Key, SessionID: response.SessionID, Outcome: response.Outcome,
		Name: response.Name, Text: response.Text, Rejection: response.Rejection,
		ErrorCode: response.ErrorCode, QueueMode: response.QueueMode,
		Queued: response.Queued, RetryAfterMS: response.RetryAfterMS,
	}, nil
}

// runtimeCommandPlaneProvider preserves the lazy shared plane cache on Runtime.
type runtimeCommandPlaneProvider struct {
	runtime *Runtime
}

func (p runtimeCommandPlaneProvider) CommandPlane() (kernel.CommandPlane, error) {
	plane, err := p.runtime.contractCommandPlane()
	if err != nil {
		return nil, err
	}
	return localCommandPlaneAdapter{plane: plane}, nil
}

func (r *Runtime) contractCommandPlane() (*localCommandPlane, error) {
	r.contractMu.Lock()
	defer r.contractMu.Unlock()
	if r.contractPlane != nil {
		return r.contractPlane, nil
	}
	plane, err := newLocalCommandPlane(r)
	if err != nil {
		return nil, err
	}
	r.contractPlane = plane
	return plane, nil
}
