package td

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Typed requests and objects for what the gateway uses. Anything else goes
// through Call with a map.

// Decode reads a TDLib answer or update into v.
func Decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("td: %w", err)
	}
	return v, nil
}

func (c *Client) do(ctx context.Context, req any, out any) error {
	raw, err := c.Call(ctx, req)
	if err != nil || out == nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("td: %w", err)
	}
	return nil
}

// Authorization states (updateAuthorizationState).
const (
	AuthWaitParameters   = "authorizationStateWaitTdlibParameters"
	AuthWaitPhone        = "authorizationStateWaitPhoneNumber"
	AuthWaitCode         = "authorizationStateWaitCode"
	AuthWaitPassword     = "authorizationStateWaitPassword"
	AuthWaitEmail        = "authorizationStateWaitEmailAddress"
	AuthWaitEmailCode    = "authorizationStateWaitEmailCode"
	AuthWaitRegistration = "authorizationStateWaitRegistration"
	AuthReady            = "authorizationStateReady"
	AuthLoggingOut       = "authorizationStateLoggingOut"
	AuthClosing          = "authorizationStateClosing"
	AuthClosed           = "authorizationStateClosed"
)

// AuthState is an authorization state: its type and the whole object (it
// carries, for example, the code's delivery or the password hint).
type AuthState struct {
	Type string
	Raw  json.RawMessage
}

// AuthStateOf reads updateAuthorizationState; false for other updates.
func AuthStateOf(u Update) (AuthState, bool) {
	if u.Type != "updateAuthorizationState" {
		return AuthState{}, false
	}
	var v struct {
		State json.RawMessage `json:"authorization_state"`
	}
	if json.Unmarshal(u.Raw, &v) != nil {
		return AuthState{}, false
	}
	var head struct {
		Type string `json:"@type"`
	}
	_ = json.Unmarshal(v.State, &head)
	return AuthState{Type: head.Type, Raw: v.State}, true
}

// Parameters are setTdlibParameters'. APIID and APIHash come from
// my.telegram.org; Directory holds TDLib's database (and Files its files,
// Directory/files when empty).
type Parameters struct {
	UseTestDC          bool
	Directory          string
	Files              string
	EncryptionKey      []byte
	FileDatabase       bool
	ChatInfoDatabase   bool
	MessageDatabase    bool
	SecretChats        bool
	APIID              int32
	APIHash            string
	SystemLanguageCode string
	DeviceModel        string
	SystemVersion      string
	ApplicationVersion string
}

// SetParameters answers AuthWaitParameters.
func (c *Client) SetParameters(ctx context.Context, p Parameters) error {
	files := p.Files
	if files == "" && p.Directory != "" {
		files = strings.TrimRight(p.Directory, "/") + "/files"
	}
	lang := p.SystemLanguageCode
	if lang == "" {
		lang = "en"
	}
	return c.do(ctx, map[string]any{
		"@type":                   "setTdlibParameters",
		"use_test_dc":             p.UseTestDC,
		"database_directory":      p.Directory,
		"files_directory":         files,
		"database_encryption_key": p.EncryptionKey,
		"use_file_database":       p.FileDatabase,
		"use_chat_info_database":  p.ChatInfoDatabase,
		"use_message_database":    p.MessageDatabase,
		"use_secret_chats":        p.SecretChats,
		"api_id":                  p.APIID,
		"api_hash":                p.APIHash,
		"system_language_code":    lang,
		"device_model":            p.DeviceModel,
		"system_version":          p.SystemVersion,
		"application_version":     p.ApplicationVersion,
	}, nil)
}

// SetPhone answers AuthWaitPhone.
func (c *Client) SetPhone(ctx context.Context, phone string) error {
	return c.do(ctx, map[string]any{"@type": "setAuthenticationPhoneNumber", "phone_number": phone}, nil)
}

// CheckCode answers AuthWaitCode.
func (c *Client) CheckCode(ctx context.Context, code string) error {
	return c.do(ctx, map[string]any{"@type": "checkAuthenticationCode", "code": code}, nil)
}

// CheckPassword answers AuthWaitPassword.
func (c *Client) CheckPassword(ctx context.Context, password string) error {
	return c.do(ctx, map[string]any{"@type": "checkAuthenticationPassword", "password": password}, nil)
}

// SetEmail answers AuthWaitEmail.
func (c *Client) SetEmail(ctx context.Context, address string) error {
	return c.do(ctx, map[string]any{"@type": "setAuthenticationEmailAddress", "email_address": address}, nil)
}

// CheckEmailCode answers AuthWaitEmailCode.
func (c *Client) CheckEmailCode(ctx context.Context, code string) error {
	return c.do(ctx, map[string]any{
		"@type": "checkAuthenticationEmailCode",
		"code":  map[string]any{"@type": "emailAddressAuthenticationCode", "code": code},
	}, nil)
}

// LogOut logs the account out (TDLib then closes the client).
func (c *Client) LogOut(ctx context.Context) error {
	return c.do(ctx, map[string]any{"@type": "logOut"}, nil)
}

// User is the part of a user the gateway reads.
type User struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Usernames *struct {
		Active []string `json:"active_usernames"`
	} `json:"usernames"`
	PhoneNumber string `json:"phone_number"`
}

// Me returns the logged-in user.
func (c *Client) Me(ctx context.Context) (User, error) {
	var u User
	return u, c.do(ctx, map[string]any{"@type": "getMe"}, &u)
}

// TextEntity is a span of formatted text; Type is the whole textEntityType
// object.
type TextEntity struct {
	Offset int             `json:"offset"`
	Length int             `json:"length"`
	Type   json.RawMessage `json:"type"`
}

// FormattedText is TDLib's formattedText.
type FormattedText struct {
	Text     string       `json:"text"`
	Entities []TextEntity `json:"entities"`
}

// MarshalJSON adds "@type" and never writes null entities.
func (t FormattedText) MarshalJSON() ([]byte, error) {
	e := t.Entities
	if e == nil {
		e = []TextEntity{}
	}
	return json.Marshal(struct {
		Type     string       `json:"@type"`
		Text     string       `json:"text"`
		Entities []TextEntity `json:"entities"`
	}{"formattedText", t.Text, e})
}

// Plain is text without formatting.
func Plain(text string) FormattedText { return FormattedText{Text: text} }

// ParseMarkdown parses MarkdownV2 into formatted text (parseTextEntities,
// run synchronously). Telegram's MarkdownV2 needs _*[]()~`>#+-=|{}.! escaped
// with a backslash outside entities.
func ParseMarkdown(lib Lib, text string) (FormattedText, error) {
	raw, err := Execute(lib, map[string]any{
		"@type":      "parseTextEntities",
		"text":       text,
		"parse_mode": map[string]any{"@type": "textParseModeMarkdown", "version": 2},
	})
	if err != nil {
		return FormattedText{}, err
	}
	return Decode[FormattedText](raw)
}

// ParseMarkdown parses MarkdownV2 with the client's library.
func (c *Client) ParseMarkdown(text string) (FormattedText, error) { return ParseMarkdown(c.lib, text) }

// Message is the part of a message the gateway reads; Content is the whole
// messageContent.
type Message struct {
	ID       int64           `json:"id"`
	ChatID   int64           `json:"chat_id"`
	Outgoing bool            `json:"is_outgoing"`
	Date     int64           `json:"date"`
	Sender   json.RawMessage `json:"sender_id"`
	Content  json.RawMessage `json:"content"`
}

// OpenPrivateChat makes sure the private chat with a user exists (its id is
// the user's) so messages can be sent to it.
func (c *Client) OpenPrivateChat(ctx context.Context, userID int64) error {
	return c.do(ctx, map[string]any{"@type": "createPrivateChat", "user_id": userID, "force": false}, nil)
}

// GetMessage reads a message of a chat: TDLib's own copy, or the server's.
func (c *Client) GetMessage(ctx context.Context, chatID, messageID int64) (json.RawMessage, error) {
	return c.Call(ctx, map[string]any{"@type": "getMessage", "chat_id": chatID, "message_id": messageID})
}

// SendMessage sends a message with the given inputMessageContent. The
// answer is the message as queued: its id is temporary until
// updateMessageSendSucceeded.
func (c *Client) SendMessage(ctx context.Context, chatID int64, content any) (Message, error) {
	var m Message
	err := c.do(ctx, map[string]any{"@type": "sendMessage", "chat_id": chatID, "input_message_content": content}, &m)
	return m, err
}

// SendText sends formatted text.
func (c *Client) SendText(ctx context.Context, chatID int64, text FormattedText) (Message, error) {
	return c.SendMessage(ctx, chatID, map[string]any{"@type": "inputMessageText", "text": text})
}

// VoiceNote is a voice note to send: an OGG/Opus file, its length in
// seconds and its waveform (5-bit samples packed, as TDLib wants them).
type VoiceNote struct {
	Path     string
	Duration int
	Waveform []byte
	Caption  *FormattedText
}

// FileMessage is a file to send from disk: as a photo (Telegram shows and
// recompresses it) or as a document (sent as it is).
type FileMessage struct {
	Path    string
	Photo   bool
	Caption *FormattedText
}

// SendFile sends a photo or a document from a local file. TDLib uploads it
// after this returns: the file must stay until then.
func (c *Client) SendFile(ctx context.Context, chatID int64, f FileMessage) (Message, error) {
	input := map[string]any{"@type": "inputFileLocal", "path": f.Path}
	content := map[string]any{"@type": "inputMessageDocument", "document": input}
	if f.Photo {
		content = map[string]any{"@type": "inputMessagePhoto", "photo": input}
	}
	if f.Caption != nil {
		content["caption"] = f.Caption
	}
	return c.SendMessage(ctx, chatID, content)
}

// SendVoiceNote sends a voice note from a local file.
func (c *Client) SendVoiceNote(ctx context.Context, chatID int64, v VoiceNote) (Message, error) {
	content := map[string]any{
		"@type":      "inputMessageVoiceNote",
		"voice_note": map[string]any{"@type": "inputFileLocal", "path": v.Path},
		"duration":   v.Duration,
		"waveform":   v.Waveform,
	}
	if v.Caption != nil {
		content["caption"] = v.Caption
	}
	return c.SendMessage(ctx, chatID, content)
}

// File is TDLib's file, with what the gateway reads of it.
type File struct {
	ID       int32 `json:"id"`
	Size     int64 `json:"size"`
	Expected int64 `json:"expected_size"`
	Local    struct {
		Path       string `json:"path"`
		Downloaded bool   `json:"is_downloading_completed"`
	} `json:"local"`
}

// DownloadFile downloads a file whole and returns it once it is on disk
// (Local.Path). Cancel ctx to give up; the download is then cancelled.
func (c *Client) DownloadFile(ctx context.Context, fileID int32) (File, error) {
	var f File
	err := c.do(ctx, map[string]any{
		"@type": "downloadFile", "file_id": fileID, "priority": 32, "offset": 0, "limit": 0, "synchronous": true,
	}, &f)
	if err != nil && ctx.Err() != nil {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = c.do(stop, map[string]any{"@type": "cancelDownloadFile", "file_id": fileID, "only_if_pending": false}, nil)
	}
	return f, err
}
