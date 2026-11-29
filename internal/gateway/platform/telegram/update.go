package telegram

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"shelton/internal/gateway"
)

// Bot API wire types. Only the fields the adapter needs are decoded; Telegram
// adds fields frequently and encoding/json ignores unknown keys.
type update struct {
	UpdateID int64    `json:"update_id"`
	Message  *message `json:"message"`
}

type message struct {
	MessageID       int64     `json:"message_id"`
	Date            int64     `json:"date"`
	Chat            chat      `json:"chat"`
	From            *user     `json:"from"`
	Text            string    `json:"text"`
	Caption         string    `json:"caption"`
	MessageThreadID int64     `json:"message_thread_id"`
	ReplyToMessage  *message  `json:"reply_to_message"`
	Photo           []photo   `json:"photo"`
	Document        *document `json:"document"`
	Audio           *audio    `json:"audio"`
	Video           *video    `json:"video"`
}

type chat struct {
	ID       int64  `json:"id"`
	Type     string `json:"type"`
	Title    string `json:"title"`
	IsForum  bool   `json:"is_forum"`
	UserName string `json:"username"`
}

type user struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

type photo struct {
	FileID   string `json:"file_id"`
	FileSize int64  `json:"file_size"`
}

type document struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MIMEType string `json:"mime_type"`
	FileSize int64  `json:"file_size"`
}

type audio struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MIMEType string `json:"mime_type"`
	FileSize int64  `json:"file_size"`
}

type video struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MIMEType string `json:"mime_type"`
	FileSize int64  `json:"file_size"`
}

type getFileResult struct {
	FileID   string `json:"file_id"`
	FileSize int64  `json:"file_size"`
	FilePath string `json:"file_path"`
}

type chatActionPayload struct {
	ChatID          string `json:"chat_id"`
	MessageThreadID *int64 `json:"message_thread_id,omitempty"`
	Action          string `json:"action"`
}

// normalize converts one Telegram message into a gateway event. It applies
// group mention rules and strips this bot's command suffix.
func normalize(update update, botUsername string, groupRequireMention bool, now time.Time) (gateway.MessageEvent, bool) {
	msg := update.Message
	if msg == nil || msg.From == nil || msg.From.IsBot {
		return gateway.MessageEvent{}, false
	}
	chatType, ok := normalizeChatType(msg.Chat.Type)
	if !ok {
		return gateway.MessageEvent{}, false
	}

	text := msg.Text
	if text == "" {
		text = msg.Caption
	}
	text, commandOK := normalizeCommandMention(text, botUsername)
	if !commandOK {
		return gateway.MessageEvent{}, false
	}
	isCommand := strings.HasPrefix(strings.TrimSpace(text), "/")
	mentioned := false
	if chatType == gateway.ChatGroup || chatType == gateway.ChatChannel {
		text, mentioned = stripMention(text, "@"+botUsername)
		if groupRequireMention && !mentioned && !isCommand {
			return gateway.MessageEvent{}, false
		}
	}

	attachments := normalizeAttachments(msg)
	if strings.TrimSpace(text) == "" && len(attachments) == 0 {
		return gateway.MessageEvent{}, false
	}

	receivedAt := now
	if msg.Date > 0 {
		receivedAt = time.Unix(msg.Date, 0).UTC()
	}
	threadID := ""
	if msg.MessageThreadID > 0 {
		threadID = strconv.FormatInt(msg.MessageThreadID, 10)
	}
	replyTo := ""
	if msg.ReplyToMessage != nil {
		replyTo = strconv.FormatInt(msg.ReplyToMessage.MessageID, 10)
	}

	return gateway.MessageEvent{
		Platform:    gateway.PlatformTelegram,
		ChatType:    chatType,
		ChatID:      strconv.FormatInt(msg.Chat.ID, 10),
		ThreadID:    threadID,
		UserID:      strconv.FormatInt(msg.From.ID, 10),
		UserName:    displayName(msg.From),
		MessageID:   strconv.FormatInt(msg.MessageID, 10),
		Text:        strings.TrimSpace(text),
		Attachments: attachments,
		ReplyTo:     replyTo,
		ReceivedAt:  receivedAt,
	}, true
}

func normalizeChatType(raw string) (gateway.ChatType, bool) {
	switch strings.ToLower(raw) {
	case "private":
		return gateway.ChatPrivate, true
	case "group", "supergroup":
		return gateway.ChatGroup, true
	case "channel":
		return gateway.ChatChannel, true
	default:
		return "", false
	}
}

func normalizeAttachments(msg *message) []gateway.Attachment {
	var attachments []gateway.Attachment
	if len(msg.Photo) > 0 {
		largest := msg.Photo[len(msg.Photo)-1]
		attachments = append(attachments, gateway.Attachment{
			Kind:     gateway.AttachmentImage,
			FileID:   largest.FileID,
			FileName: fmt.Sprintf("photo-%d.jpg", msg.MessageID),
			MIMEType: "image/jpeg",
			Size:     largest.FileSize,
		})
	}
	if msg.Document != nil {
		attachments = append(attachments, gateway.Attachment{
			Kind:     gateway.AttachmentDocument,
			FileID:   msg.Document.FileID,
			FileName: documentName(msg.Document.FileName, msg.MessageID, "document"),
			MIMEType: msg.Document.MIMEType,
			Size:     msg.Document.FileSize,
		})
	}
	if msg.Audio != nil {
		attachments = append(attachments, gateway.Attachment{
			Kind:     gateway.AttachmentAudio,
			FileID:   msg.Audio.FileID,
			FileName: documentName(msg.Audio.FileName, msg.MessageID, "audio"),
			MIMEType: msg.Audio.MIMEType,
			Size:     msg.Audio.FileSize,
		})
	}
	if msg.Video != nil {
		attachments = append(attachments, gateway.Attachment{
			Kind:     gateway.AttachmentVideo,
			FileID:   msg.Video.FileID,
			FileName: documentName(msg.Video.FileName, msg.MessageID, "video"),
			MIMEType: msg.Video.MIMEType,
			Size:     msg.Video.FileSize,
		})
	}
	return attachments
}

func documentName(name string, messageID int64, fallback string) string {
	name = strings.TrimSpace(name)
	if name != "" {
		return name
	}
	return fmt.Sprintf("%s-%d", fallback, messageID)
}

func displayName(u *user) string {
	if u == nil {
		return ""
	}
	if name := strings.TrimSpace(u.Username); name != "" {
		return name
	}
	name := strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName))
	if name != "" {
		return name
	}
	return strconv.FormatInt(u.ID, 10)
}

// normalizeCommandMention accepts "/status" and "/status@thisbot" and rejects
// commands addressed to a different bot.
func normalizeCommandMention(text, botUsername string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return text, true
	}
	tokenEnd := strings.IndexAny(trimmed, " \t\r\n")
	token := trimmed
	rest := ""
	if tokenEnd >= 0 {
		token = trimmed[:tokenEnd]
		rest = trimmed[tokenEnd:]
	}
	at := strings.LastIndex(token, "@")
	if at < 0 {
		return text, true
	}
	suffix := token[at+1:]
	if !strings.EqualFold(suffix, botUsername) {
		return text, false
	}
	return token[:at] + rest, true
}

// stripMention removes whole @username tokens and reports whether one was
// present. It preserves the rest of the text byte for byte.
func stripMention(text, mention string) (string, bool) {
	if text == "" || mention == "" {
		return text, false
	}
	lowerText := strings.ToLower(text)
	lowerMention := strings.ToLower(mention)
	var out strings.Builder
	found := false
	for index := 0; index < len(text); {
		relative := strings.Index(lowerText[index:], lowerMention)
		if relative < 0 {
			out.WriteString(text[index:])
			break
		}
		start := index + relative
		end := start + len(mention)
		beforeOK := start == 0 || mentionBoundary(text[start-1])
		afterOK := end == len(text) || mentionBoundary(text[end])
		if !beforeOK || !afterOK {
			out.WriteString(text[index:end])
			index = end
			continue
		}
		found = true
		out.WriteString(text[index:start])
		index = end
	}
	if !found {
		return text, false
	}
	return strings.TrimSpace(out.String()), true
}

func mentionBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '.', ',', '!', '?', ':', ';', '(', ')', '[', ']', '{', '}',
		'<', '>', '"', '\'', '/', '\\':
		return true
	default:
		return false
	}
}
