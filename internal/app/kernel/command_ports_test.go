package kernel

import (
	"context"
	"testing"
)

type stubCommandPlane struct{}

func (stubCommandPlane) Command(context.Context, string, string, bool) (CommandPlaneResult, error) {
	return CommandPlaneResult{Key: "cli:local:test", Outcome: "handled", Text: "ok"}, nil
}

func TestCommandPlanePortShape(t *testing.T) {
	var _ CommandPlane = stubCommandPlane{}
	var provider CommandPlaneProvider = stubCommandProvider{}
	plane, err := provider.CommandPlane()
	if err != nil {
		t.Fatalf("CommandPlane: %v", err)
	}
	result, err := plane.Command(context.Background(), "cli:local:test", "/help", false)
	if err != nil || result.Outcome != "handled" {
		t.Fatalf("Command = %+v, %v", result, err)
	}
}

type stubCommandProvider struct{}

func (stubCommandProvider) CommandPlane() (CommandPlane, error) { return stubCommandPlane{}, nil }
