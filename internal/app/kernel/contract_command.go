package kernel

import (
	"context"
	"sync"

	"shelton/internal/contract"
	"shelton/internal/model"
)

type contractCommandService struct {
	provider CommandPlaneProvider
	publicID PublicSessionIDResolver

	once  sync.Once
	plane CommandPlane
	err   error
}

// NewContractCommandService builds the canonical command contract service over
// a transport-neutral command plane port.
func NewContractCommandService(provider CommandPlaneProvider,
	publicID PublicSessionIDResolver,
) contract.CommandService {
	return &contractCommandService{provider: provider, publicID: publicID}
}

func (s *contractCommandService) Execute(ctx context.Context, request contract.CommandRequest) (contract.CommandResult, error) {
	s.once.Do(func() {
		if s.provider == nil {
			s.err = model.NewError(model.CodeInternal, "kernel.contract_command", "command plane provider is nil")
			return
		}
		s.plane, s.err = s.provider.CommandPlane()
		if s.err == nil && s.plane == nil {
			s.err = model.NewError(model.CodeInternal, "kernel.contract_command", "command plane is nil")
		}
	})
	if s.err != nil {
		return contract.CommandResult{}, s.err
	}
	key := request.Session.Key
	if key == "" {
		key = request.Session.ID
	}
	response, err := s.plane.Command(ctx, key, request.Text, request.Queue)
	if err != nil {
		return contract.CommandResult{}, err
	}
	stableID := response.SessionID
	if stableID == "" && key != "" && s.publicID != nil {
		stableID, _ = s.publicID.PublicSessionID(ctx, key)
	}
	return contract.CommandResult{
		Outcome: contract.CommandOutcome(response.Outcome), Text: response.Text,
		Name: response.Name, Rejection: response.Rejection, ID: stableID,
		QueueMode: response.QueueMode, Queued: response.Queued,
		ErrorCode: response.ErrorCode, RetryAfterMS: response.RetryAfterMS,
	}, nil
}

var _ contract.CommandService = (*contractCommandService)(nil)
