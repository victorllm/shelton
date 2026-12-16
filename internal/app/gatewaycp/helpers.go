package gatewaycp

import (
	"encoding/json"
	"strings"
	"time"

	"shelton/internal/command"
	"shelton/internal/contract"
	"shelton/internal/gateway"
	"shelton/internal/model"
)

// outboundOrigin derives a valid outbound origin from the inbound route. The
// platform message id is synthetic: the outbound event is a new fact on the
// same route, not a replay of the inbound message.
func OutboundOrigin(origin gateway.Origin, eventID string) gateway.Origin {
	outbound := origin
	outbound.PlatformMessageID = eventID
	outbound.ReceivedAt = time.Now().UTC().Truncate(time.Second)
	return outbound
}

// partialSendError prevents a row-level retry after part of a message was
// delivered. The outbox records Unknown and leaves the row for reconciliation.
func PartialSendError(err error, sent int) error {
	if sent == 0 {
		return err
	}
	return gateway.NewChannelError(gateway.ChannelErrorUnknown,
		"message was partially delivered; a retry could duplicate it", err)
}

func ChatTypeFromContent(content gateway.Content) (gateway.ChatType, error) {
	if len(content.Metadata) == 0 {
		return "", model.NewError(model.CodeInvalidInput, "app.gateway_control_plane",
			"inbound content has no chat type")
	}
	var metadata struct {
		ChatType gateway.ChatType `json:"chat_type"`
	}
	if err := json.Unmarshal(content.Metadata, &metadata); err != nil {
		return "", model.WrapError(model.CodeInvalidInput, "app.gateway_control_plane", err)
	}
	if !metadata.ChatType.Valid() {
		return "", model.NewError(model.CodeInvalidInput, "app.gateway_control_plane",
			"inbound chat type is invalid")
	}
	return metadata.ChatType, nil
}

func MessageEventFromInbound(inbound gateway.Inbound, chatType gateway.ChatType) gateway.MessageEvent {
	attachments := make([]gateway.Attachment, 0, len(inbound.Content.Attachments))
	for _, attachment := range inbound.Content.Attachments {
		kind := gateway.AttachmentDocument
		switch attachment.Kind {
		case gateway.ContentAttachmentImage:
			kind = gateway.AttachmentImage
		case gateway.ContentAttachmentAudio:
			kind = gateway.AttachmentAudio
		case gateway.ContentAttachmentVideo:
			kind = gateway.AttachmentVideo
		}
		attachments = append(attachments, gateway.Attachment{
			Kind:     kind,
			FileID:   attachment.Ref,
			FileName: attachment.FileName,
			MIMEType: attachment.MIMEType,
			Size:     attachment.Size,
		})
	}
	event := gateway.MessageEvent{
		Platform:    gateway.Platform(inbound.Origin.Channel),
		ChatType:    chatType,
		ChatID:      inbound.Origin.Peer,
		ThreadID:    inbound.Origin.Thread,
		UserID:      inbound.Claims.ExternalID,
		UserName:    inbound.Claims.DisplayName,
		MessageID:   inbound.Origin.PlatformMessageID,
		Text:        inbound.Content.Text,
		Attachments: attachments,
		ReplyTo:     inbound.Content.ReplyTo,
		ReceivedAt:  inbound.Origin.ReceivedAt,
	}
	return event
}

func MessageEventFromEnvelope(envelope gateway.Envelope,
	principal gateway.Principal,
) (gateway.MessageEvent, error) {
	chatType, err := ChatTypeFromContent(envelope.Content)
	if err != nil {
		return gateway.MessageEvent{}, err
	}
	attachments := make([]gateway.Attachment, 0, len(envelope.Content.Attachments))
	for _, attachment := range envelope.Content.Attachments {
		kind := gateway.AttachmentDocument
		switch attachment.Kind {
		case gateway.ContentAttachmentImage:
			kind = gateway.AttachmentImage
		case gateway.ContentAttachmentAudio:
			kind = gateway.AttachmentAudio
		case gateway.ContentAttachmentVideo:
			kind = gateway.AttachmentVideo
		}
		attachments = append(attachments, gateway.Attachment{
			Kind:     kind,
			FileID:   attachment.Ref,
			FileName: attachment.FileName,
			MIMEType: attachment.MIMEType,
			Size:     attachment.Size,
		})
	}
	return gateway.MessageEvent{
		Platform:    gateway.Platform(envelope.Origin.Channel),
		ChatType:    chatType,
		ChatID:      envelope.Origin.Peer,
		ThreadID:    envelope.Origin.Thread,
		UserID:      principal.ExternalID,
		UserName:    principal.DisplayName,
		MessageID:   envelope.Origin.PlatformMessageID,
		Text:        envelope.Content.Text,
		Attachments: attachments,
		ReplyTo:     envelope.Content.ReplyTo,
		ReceivedAt:  envelope.Origin.ReceivedAt,
	}, nil
}

// inboundKindAndPriority classifies slash lines as commands even when the
// command registry does not know them: the CommandService rejects an unknown
// slash command, and treating it as plain text would change the queue order.
func InboundKindAndPriority(text string) (gateway.EnvelopeKind, int) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return gateway.KindMessage, gateway.InboxPriorityMessage
	}
	invocation, err := command.Default().Parse(trimmed)
	if err != nil {
		return gateway.KindCommand, gateway.InboxPriorityCommand
	}
	return gateway.KindCommand, gateway.CommandInboxPriority(invocation.Name)
}

func ShortGatewayError(err error) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	if len(message) > 300 {
		message = message[:300] + "..."
	}
	return message
}

func TruncateGatewayRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "..."
}

func EventErrorText(event model.Event) string {
	if event.Error == nil {
		return ""
	}
	if message := strings.TrimSpace(event.Error.Message); message != "" {
		return "Error: " + message
	}
	return "Error: " + event.Error.Error()
}

func ContractMessagesToGateway(page contract.Messages, err error) (gateway.Messages, error) {
	if err != nil {
		return gateway.Messages{}, err
	}
	out := gateway.Messages{SessionID: page.ID, Messages: make([]gateway.Message, 0, len(page.Messages))}
	for _, item := range page.Messages {
		out.Messages = append(out.Messages, gateway.Message{ID: item.ID, Role: item.Role,
			Text: item.Text, HasToolCalls: item.HasToolCalls})
	}
	return out, nil
}
