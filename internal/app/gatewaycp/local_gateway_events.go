package gatewaycp

import (
	"context"

	"shelton/internal/gateway"
	"shelton/internal/localapi"
	"shelton/internal/model"
)

// localGatewayEventReader adapts gateway.EventCursor to the Local API's
// consumer-side cursor interface. It projects only the safe observation fields
// (design.md §27.5) and maps gateway error codes to model errors the transport
// already maps to HTTP statuses. No payload, principal or queue id can cross
// this boundary.
type EventReader struct {
	Cursor *gateway.EventCursor
}

var _ localapi.GatewayEventReader = EventReader{}

func NewEventReader(cursor *gateway.EventCursor) EventReader { return EventReader{Cursor: cursor} }

func (r EventReader) Read(ctx context.Context, cursor, sessionKey string, limit int) (localapi.GatewayEventPage, error) {
	page, err := r.Cursor.Read(ctx, cursor, sessionKey, limit)
	if err != nil {
		return localapi.GatewayEventPage{}, mapLocalGatewayEventError(err)
	}
	events := make([]localapi.GatewayEvent, 0, len(page.Events))
	for _, event := range page.Events {
		events = append(events, localapi.GatewayEvent{
			Seq:        event.Seq,
			EventID:    event.EventID,
			Type:       event.Type,
			Channel:    event.Channel,
			SessionKey: event.SessionKey,
			Summary:    event.Summary,
			CreatedAt:  event.CreatedAt.UTC(),
		})
	}
	return localapi.GatewayEventPage{
		Events:    events,
		Cursor:    page.Cursor,
		HasMore:   page.HasMore,
		Reset:     page.Reset,
		OldestSeq: page.OldestSeq,
		LatestSeq: page.LatestSeq,
	}, nil
}

// mapLocalGatewayEventError converts gateway control-plane errors into model
// errors. An invalid cursor is a client error; everything else (including a
// failed store read) is reported as internal without exposing the cause text.
func mapLocalGatewayEventError(err error) error {
	if err == nil {
		return nil
	}
	switch gateway.CodeOf(err) {
	case gateway.ErrorCodeInvalidEnvelope:
		return model.WrapError(model.CodeInvalidInput, "app.gateway_events", err)
	case gateway.ErrorCodeNotFound:
		return model.WrapError(model.CodeNotFound, "app.gateway_events", err)
	default:
		return model.NewError(model.CodeInternal, "app.gateway_events",
			"gateway event cursor read failed")
	}
}
